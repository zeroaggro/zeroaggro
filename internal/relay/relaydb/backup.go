package relaydb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Backup file names in a backup directory (BackupOptions.Dir):
// relay-<UTC time>.db. Pruning (BackupOptions.Keep) only ever touches
// names of exactly this form.
const backupTimeLayout = "20060102T150405Z"

var backupNameRE = regexp.MustCompile(`^relay-[0-9]{8}T[0-9]{6}Z\.db$`)

// BackupName is the file name of a backup made at t in a backup directory.
func BackupName(t time.Time) string { return "relay-" + t.UTC().Format(backupTimeLayout) + ".db" }

// MaxKeep bounds BackupOptions.Keep.
const MaxKeep = 1000

// BackupOptions says where a backup goes: exactly one of To and Dir.
type BackupOptions struct {
	// To is the backup file; it must not exist.
	To string
	// Dir is a backup directory: the file is Dir/BackupName(Now), and
	// with Keep > 0 only the Keep newest relay-<time>.db files stay.
	Dir  string
	Keep int
	// Now is the time the name is made of; time.Now if zero.
	Now time.Time
}

// BackupResult is what a backup wrote.
type BackupResult struct {
	Path   string
	Bytes  int64
	Pruned []string
}

// Backup writes a consistent copy of the live database while the relay
// may keep running (VACUUM INTO reads one snapshot of it); it refuses while
// a swap is pending (ErrSwapPending). The copy goes to a hidden partial
// file next to the target first (mode 0600 from its creation), is checked
// (integrity_check), fsynced and then linked to the
// target name, which must not exist (a backup never replaces a file);
// then the directory is fsynced. With BackupOptions.Dir and Keep, older
// backups beyond Keep are removed afterwards, never the new one.
func (d DB) Backup(ctx context.Context, opts BackupOptions) (BackupResult, error) {
	target, err := opts.target()
	if err != nil {
		return BackupResult{}, err
	}
	// A half-done swap leaves the live name missing or on the wrong file.
	if err := d.checkNoJournal(); err != nil {
		return BackupResult{}, err
	}
	if _, err := d.checkLive(); err != nil {
		return BackupResult{}, err
	}
	dir := filepath.Dir(target)
	if opts.Dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return BackupResult{}, err
		}
	}
	if err := refuseExisting(append([]string{target}, sidePaths(target)...)...); err != nil {
		return BackupResult{}, err
	}
	partial := filepath.Join(dir, "."+filepath.Base(target)+".partial")
	removeWithSides(partial)
	defer removeWithSides(partial)

	// The relay may hold a write lock for a moment; wait like it does.
	// The connection only reads (VACUUM INTO writes the other file).
	src, err := open(d.Path, false, 5000)
	if err != nil {
		return BackupResult{}, err
	}
	defer src.Close()
	if err := vacuumInto(ctx, src, partial); err != nil {
		return BackupResult{}, err
	}
	if err := os.Chmod(partial, 0o600); err != nil {
		return BackupResult{}, err
	}
	if err := fsyncFile(partial); err != nil {
		return BackupResult{}, err
	}
	if err := os.Link(partial, target); err != nil {
		if errors.Is(err, os.ErrExist) {
			return BackupResult{}, fmt.Errorf("%s: %w", target, ErrExists)
		}
		return BackupResult{}, fmt.Errorf("publish the backup: %w", err)
	}
	removeWithSides(partial)
	if err := syncDir(dir); err != nil {
		return BackupResult{}, err
	}
	fi, err := os.Stat(target)
	if err != nil {
		return BackupResult{}, err
	}
	res := BackupResult{Path: target, Bytes: fi.Size()}
	if opts.Dir != "" && opts.Keep > 0 {
		res.Pruned, err = prune(opts.Dir, filepath.Base(target), opts.Keep)
		if err != nil {
			return res, fmt.Errorf("the backup is written, but pruning older ones failed: %w", err)
		}
	}
	return res, nil
}

func (o BackupOptions) target() (string, error) {
	switch {
	case (o.To == "") == (o.Dir == ""):
		return "", fmt.Errorf("%w: give exactly one of -to (a file) and -dir (a backup directory)", ErrUsage)
	case o.Keep < 0 || o.Keep > MaxKeep:
		return "", fmt.Errorf("%w: -keep must be between 0 and %d", ErrUsage, MaxKeep)
	case o.To != "" && o.Keep != 0:
		return "", fmt.Errorf("%w: -keep needs -dir", ErrUsage)
	}
	p := o.To + o.Dir
	if !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return "", fmt.Errorf("%w: %q must be a clean absolute path", ErrUsage, p)
	}
	if o.To != "" {
		return o.To, nil
	}
	now := o.Now
	if now.IsZero() {
		now = time.Now()
	}
	return filepath.Join(o.Dir, BackupName(now)), nil
}

// prune removes the oldest backups in dir beyond keep, never current.
func prune(dir, current string, keep int) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.Type().IsRegular() && backupNameRE.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names) // the time in the name sorts
	var pruned []string
	for len(names) > keep {
		n := names[0]
		names = names[1:]
		if n == current {
			continue
		}
		if err := os.Remove(filepath.Join(dir, n)); err != nil {
			return pruned, err
		}
		pruned = append(pruned, n)
	}
	if len(pruned) > 0 {
		return pruned, syncDir(dir)
	}
	return pruned, nil
}

// Summary is the one-line report of a backup.
func (r BackupResult) Summary() string {
	s := fmt.Sprintf("backup ok: %s (%d bytes, integrity ok)", r.Path, r.Bytes)
	if len(r.Pruned) > 0 {
		s += ", removed older: " + strings.Join(r.Pruned, " ")
	}
	return s
}
