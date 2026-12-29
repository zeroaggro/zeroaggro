// Package relaydb holds the file operations on the relay's SQLite database
// that run outside the relay server: the online backup (zeroaggro-relay
// backup) and the rollback point the host updater drives for releases with
// a rollback floor (zeroaggro-relay db; ADR 0010, docs/relay-operations.md,
// "Docker").
//
// The rollback point keeps files next to the live database, in its
// directory, named "<db>.<kind>_<version>" (Name):
//
//   - <db>.pre_<v>: the snapshot of the live database taken before
//     installing v, with the relay stopped (Snapshot);
//   - <db>.failed_<v>: the database v migrated before it failed, kept
//     after the snapshot was swapped back in (Swap);
//   - <db>.unverified_<v>: the same, when nothing showed that v failed or
//     that it never ran (the updater's restored_unverified).
//
// The updater (internal/hostupdate) chooses the names and the order and
// records each step first; this package only does each step completely or
// not at all. Swap is several renames, so it writes a journal (<db>.swap)
// before the first one: from then on the swap counts as done, and
// Recover finishes one a crash cut off. Every other operation refuses while
// a journal exists (ErrSwapPending), so nothing reads a half-swapped
// directory as a state.
//
// SQLite keeps uncheckpointed transactions in <file>-wal next to a database
// file, and replays a -wal into whichever file has its name prefix. A swap
// therefore moves the live database's -wal with it (to <db>.failed_<v>-wal)
// and drops its -shm (an index SQLite rebuilds from the -wal), and refuses
// to put a snapshot in place while any -wal, -shm or -journal file has the
// live name: no stale log is ever replayed into the wrong database.
package relaydb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

// ErrSwapPending: a swap was cut off and must be finished (Recover) before
// anything else touches the files.
var ErrSwapPending = errors.New("an interrupted swap is pending: run \"zeroaggro-relay db exists -recover\" with the relay stopped")

// CheckStart refuses to start the relay server on the database at path
// while a swap journal (<path>.swap) exists: the host updater's swap back
// to the snapshot was cut off, the live name may be missing (after the
// swap's step 3) and the relay would create an empty database under it,
// or it would run on the half-swapped files. The updater's next run
// finishes the swap. path need not be absolute (it is the config's
// db_path).
func CheckStart(path string) error {
	j := DB{Path: path}.journal()
	ok, err := exists(j)
	switch {
	case err != nil:
		return fmt.Errorf("the swap journal: %w", err)
	case ok:
		return fmt.Errorf("not starting: %s exists, so the host updater's swap of the database back to its snapshot is not finished, "+
			"and a relay started now could create an empty database or run on the migrated one. Leave the relay stopped: the updater's "+
			"next run finishes the swap (docs/relay-operations.md, \"swap_failed\")", j)
	}
	return nil
}

// ErrExists: a file an operation would create exists already.
var ErrExists = errors.New("exists already")

// ErrUsage wraps an argument the operation never takes: a name of the
// wrong kind, or backup options that do not fit together.
var ErrUsage = errors.New("invalid argument")

// Kinds of the kept files.
const (
	KindPre        = "pre"
	KindFailed     = "failed"
	KindUnverified = "unverified"
)

// Name names the live database (Live) or one of the files the rollback
// point keeps next to it: "<kind>_<id>", kind pre, failed or unverified, id
// of [a-z0-9_] (the updater's sanitized version, e.g. pre_v1_2_0). The
// file is "<db>.<name>".
type Name string

// Live is the live database itself.
const Live Name = "live"

// maxNameID bounds the id: the updater's names are at most 63 bytes with
// the live name "relay_" in front.
const maxNameID = 57

var nameRE = regexp.MustCompile(`^(pre|failed|unverified)_[a-z0-9_]{1,57}$`)

// ParseName parses a name given on the command line.
func ParseName(s string) (Name, error) {
	if s == string(Live) || nameRE.MatchString(s) {
		return Name(s), nil
	}
	return "", fmt.Errorf("%q is not a database name of the rollback point (live, or pre_, failed_ or unverified_ and [a-z0-9_])", s)
}

// Kind is the kind of a kept name ("" for Live).
func (n Name) Kind() string {
	if n == Live {
		return ""
	}
	k, _, _ := strings.Cut(string(n), "_")
	return k
}

// Side files SQLite keeps next to a database file.
var sideSuffixes = []string{"-wal", "-shm", "-journal"}

// DB is the live database file and the files kept next to it.
type DB struct {
	// Path is the live database: a clean absolute path.
	Path string
}

// New returns the DB at path, which must be clean and absolute and must
// not contain the characters a SQLite DSN would read ('?', '#').
func New(path string) (DB, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ContainsAny(path, "?#") {
		return DB{}, fmt.Errorf("database path %q must be clean and absolute, without '?' or '#'", path)
	}
	return DB{Path: path}, nil
}

func (d DB) dir() string { return filepath.Dir(d.Path) }

// File is the path of n: the live database, or "<db>.<n>".
func (d DB) File(n Name) string {
	if n == Live {
		return d.Path
	}
	return d.Path + "." + string(n)
}

func (d DB) journal() string { return d.Path + ".swap" }

// partial is where a snapshot is written before it is complete.
func (d DB) partial(n Name) string { return d.File(n) + ".partial" }

// checkNoJournal refuses to work while a swap is pending.
func (d DB) checkNoJournal() error {
	ok, err := exists(d.journal())
	switch {
	case err != nil:
		return err
	case ok:
		return ErrSwapPending
	}
	return nil
}

// checkLive checks that the live database is a regular file (not a
// symlink, which a rename would replace instead of what it points to).
func (d DB) checkLive() (os.FileInfo, error) {
	fi, err := os.Lstat(d.Path)
	switch {
	case err != nil:
		return nil, fmt.Errorf("the live database: %w", err)
	case !fi.Mode().IsRegular():
		return nil, fmt.Errorf("the live database %s is not a regular file", d.Path)
	}
	return fi, nil
}

// Space is the live database's size (with its -wal) and the free space in
// its directory, in bytes.
type Space struct {
	Database int64 `json:"database"`
	Free     int64 `json:"free"`
}

// Space reports the live database's size and the free space next to it.
func (d DB) Space() (Space, error) {
	if err := d.checkNoJournal(); err != nil {
		return Space{}, err
	}
	fi, err := d.checkLive()
	if err != nil {
		return Space{}, err
	}
	size := fi.Size()
	if wal, err := os.Lstat(d.Path + "-wal"); err == nil && wal.Mode().IsRegular() {
		size += wal.Size()
	}
	free, err := freeBytes(d.dir())
	if err != nil {
		return Space{}, fmt.Errorf("free space in %s: %w", d.dir(), err)
	}
	return Space{Database: size, Free: free}, nil
}

// Exists reports which of names exist. With recover it first finishes a
// swap a crash cut off (Recover): only with the relay stopped. Without, a
// pending swap is an error.
func (d DB) Exists(recover bool, names ...Name) (map[Name]bool, error) {
	if recover {
		if _, err := d.Recover(); err != nil {
			return nil, err
		}
	} else if err := d.checkNoJournal(); err != nil {
		return nil, err
	}
	out := make(map[Name]bool, len(names))
	for _, n := range names {
		ok, err := exists(d.File(n))
		if err != nil {
			return nil, err
		}
		out[n] = ok
	}
	return out, nil
}

// List lists the kept files (snapshots, failed and unverified databases),
// sorted. It only reads the directory, so it works while the relay runs.
func (d DB) List() ([]Name, error) {
	if err := d.checkNoJournal(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(d.dir())
	if err != nil {
		return nil, err
	}
	prefix := filepath.Base(d.Path) + "."
	var out []Name
	for _, e := range entries {
		rest, ok := strings.CutPrefix(e.Name(), prefix)
		if !ok || !e.Type().IsRegular() {
			continue
		}
		if n, err := ParseName(rest); err == nil && n != Live {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out, nil
}

// Drop removes the snapshot n and its side files, if they exist. It
// refuses every name that is not a snapshot (pre_).
func (d DB) Drop(n Name) error {
	if n.Kind() != KindPre {
		return fmt.Errorf("%w: %s is not a snapshot; only pre_ files are dropped", ErrUsage, n)
	}
	if err := d.checkNoJournal(); err != nil {
		return err
	}
	for _, p := range append([]string{d.File(n)}, sidePaths(d.File(n))...) {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return syncDir(d.dir())
}

func sidePaths(p string) []string {
	out := make([]string, len(sideSuffixes))
	for i, s := range sideSuffixes {
		out[i] = p + s
	}
	return out
}

// exists reports whether p exists (as anything, a dangling symlink too).
func exists(p string) (bool, error) {
	_, err := os.Lstat(p)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	}
	return false, err
}

// anyExists returns the first of paths that exists.
func anyExists(paths ...string) (string, error) {
	for _, p := range paths {
		ok, err := exists(p)
		if err != nil {
			return "", err
		}
		if ok {
			return p, nil
		}
	}
	return "", nil
}

// refuseExisting fails with ErrExists if any of paths exists.
func refuseExisting(paths ...string) error {
	p, err := anyExists(paths...)
	switch {
	case err != nil:
		return err
	case p != "":
		return fmt.Errorf("%s: %w", p, ErrExists)
	}
	return nil
}

// open opens the database file p with one connection. readOnly sets
// query_only, so nothing is written through it; busyMS is the busy
// timeout.
func open(p string, readOnly bool, busyMS int) (*sql.DB, error) {
	dsn := fmt.Sprintf("%s?_pragma=busy_timeout(%d)", p, busyMS)
	if readOnly {
		dsn += "&_pragma=query_only(1)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// openExclusive opens the database file p with one connection that holds
// SQLite's exclusive lock on it until closed: locking_mode=EXCLUSIVE
// before the first access, then BEGIN EXCLUSIVE and COMMIT, which in that
// mode keeps the lock (in WAL mode the lock is taken when the log is
// opened, and the log index lives in the connection's memory). It fails at
// once while any other connection, of this process or another, has the
// database open, even an idle one that a checkpoint would not notice.
func openExclusive(ctx context.Context, p string) (*sql.Conn, func(), error) {
	db, err := sql.Open("sqlite", p+"?_pragma=busy_timeout(0)&_pragma=locking_mode(EXCLUSIVE)")
	if err != nil {
		return nil, nil, err
	}
	db.SetMaxOpenConns(1)
	c, err := db.Conn(ctx)
	if err != nil {
		db.Close()
		return nil, nil, err
	}
	release := func() {
		c.Close()
		db.Close()
	}
	for _, stmt := range []string{"BEGIN EXCLUSIVE", "COMMIT"} {
		if _, err := c.ExecContext(ctx, stmt); err != nil {
			release()
			return nil, nil, fmt.Errorf("lock the live database (is the relay still running, or has anything else it open?): %w", err)
		}
	}
	return c, release, nil
}

// execer runs a statement: a *sql.DB or a *sql.Conn.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// check runs PRAGMA integrity_check (full) or quick_check on db and fails
// unless it answers exactly "ok".
func check(ctx context.Context, db *sql.DB, full bool) error {
	pragma := "PRAGMA quick_check"
	if full {
		pragma = "PRAGMA integrity_check"
	}
	rows, err := db.QueryContext(ctx, pragma)
	if err != nil {
		return fmt.Errorf("%s: %w", pragma, err)
	}
	defer rows.Close()
	var res []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return fmt.Errorf("%s: %w", pragma, err)
		}
		if len(res) < 5 {
			res = append(res, s)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("%s: %w", pragma, err)
	}
	if len(res) != 1 || res[0] != "ok" {
		return fmt.Errorf("%s failed: %s", pragma, strings.Join(res, "; "))
	}
	return nil
}

// checkFile opens p read-only and checks it (check).
func checkFile(ctx context.Context, p string, full bool) error {
	db, err := open(p, true, 0)
	if err != nil {
		return err
	}
	defer db.Close()
	return check(ctx, db, full)
}

// fsyncFile fsyncs the file p.
func fsyncFile(p string) error {
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// vacuumInto writes a compact, consistent copy of the database src (open)
// to the new file dst, checks it completely (integrity_check) and turns it
// into a rollback-journal database, so it never has a -wal of its own until
// a relay opens it. dst is created empty with mode 0600 first (VACUUM INTO
// accepts an empty file), so the copy is never readable by others while it
// is written; VACUUM INTO alone would create it 0644 less the umask. On
// error dst is removed.
func vacuumInto(ctx context.Context, src execer, dst string) (err error) {
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(dst)
		return err
	}
	defer func() {
		if err != nil {
			removeWithSides(dst)
		}
	}()
	if _, err := src.ExecContext(ctx, "VACUUM INTO ?", dst); err != nil {
		return fmt.Errorf("VACUUM INTO: %w", err)
	}
	db, err := open(dst, false, 0)
	if err != nil {
		return err
	}
	defer db.Close()
	var mode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode=DELETE").Scan(&mode); err != nil || mode != "delete" {
		return fmt.Errorf("set the copy's journal mode: %q, %v", mode, err)
	}
	if err := check(ctx, db, true); err != nil {
		return fmt.Errorf("the copy: %w", err)
	}
	return nil
}

// removeWithSides removes p and its side files, ignoring errors.
func removeWithSides(p string) {
	for _, q := range append([]string{p}, sidePaths(p)...) {
		_ = os.Remove(q)
	}
}

// clampInt64 converts a byte count, saturating.
func clampInt64(n uint64) int64 {
	if n > 1<<63-1 {
		return 1<<63 - 1
	}
	return int64(n)
}
