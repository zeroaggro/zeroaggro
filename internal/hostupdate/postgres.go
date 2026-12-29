package hostupdate

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// Limits of the Postgres rollback point.
const (
	// dbTimeout bounds one psql call other than the snapshot: catalog
	// queries, renames and a drop, each a moment's work.
	dbTimeout = time.Minute
	// The template copy is bounded by database.snapshot_timeout
	// (Database.SnapshotTimeout). A copy that fails or runs out of time is
	// stopped in the server (stopCopy), within stopCopyTimeout: the stop
	// bound counts both (docs/host-updater.md, "Stopping a run").
	stopCopyTimeout = 2 * time.Minute
	// stopCopyWait is how long stopCopy waits for the copy's session to
	// end after a cancel, and again after a terminate.
	stopCopyWait = 30 * time.Second
	// swapTimeout bounds the whole swap, its retries included.
	swapTimeout = 2 * time.Minute
	// swapAttempts is how often Swap tries the renames while another
	// session still holds a database.
	swapAttempts = 3
)

// Postgres is the cloud's RollbackPoint: the database in the Compose
// project's Postgres service, reached with "docker compose exec -T
// <service> psql" (fixed argv, no shell, the Docker adapter's checks and
// environment) as the configured superuser over the container's local
// socket. The SQL holds only validated names, quoted.
//
// The snapshot is a template copy (CREATE DATABASE ... TEMPLATE, strategy
// FILE_COPY: a file copy with two checkpoints, and one WAL record that a
// streaming standby replays by copying the same files, instead of the whole
// database as WAL). The template copy and the renames refuse while another
// session uses the database, so a snapshot can never copy a database in
// the middle of a write.
type Postgres struct {
	d  *Docker
	db Database
	// sleep pauses between swap attempts.
	sleep func(context.Context, time.Duration) error
}

// NewPostgres returns the rollback point of db through d's Compose project.
func NewPostgres(d *Docker, db Database) *Postgres {
	return &Postgres{d: d, db: db, sleep: sleepCtx}
}

// NewRollbackPoint returns the rollback point cfg configures, or nil when
// it configures none (Config.Database is nil): Postgres for the cloud,
// SQLite for the relay.
func NewRollbackPoint(cfg Config, d *Docker) RollbackPoint {
	switch {
	case cfg.Database == nil:
		return nil
	case cfg.Component == update.ComponentRelay:
		return NewSQLite(d, cfg)
	}
	return NewPostgres(d, *cfg.Database)
}

// WithImage implements RollbackPoint: psql runs in the Postgres service,
// whatever image the cloud's service runs.
func (p *Postgres) WithImage(DBImage) RollbackPoint { return p }

// snapshotApp is the application_name of the session that takes the
// template copy, so another session can find it and stop it (StopCopy).
const snapshotApp = "zeroaggro-updater-snapshot"

// psql runs each of sqls with -c, in order, stopping at the first error.
// Each -c is its own transaction; several statements in one -c are one.
func (p *Postgres) psql(ctx context.Context, timeout time.Duration, sqls ...string) ([]byte, error) {
	return p.psqlAs(ctx, timeout, "", sqls...)
}

// psqlAs is psql with the session's application_name set to app (if not
// empty). The conninfo is one argv entry, no shell.
func (p *Postgres) psqlAs(ctx context.Context, timeout time.Duration, app string, sqls ...string) ([]byte, error) {
	conn := "postgres"
	if app != "" {
		conn = "dbname=postgres application_name=" + app
	}
	args := []string{"exec", "-T", p.db.Service, "psql", "-X", "-q", "-A", "-t", "-w",
		"-v", "ON_ERROR_STOP=1", "-U", p.db.User, "-d", conn}
	for _, s := range sqls {
		args = append(args, "-c", s)
	}
	return p.d.composeTimeout(ctx, timeout, nil, args...)
}

// dataDirRE is a data directory path that may go into df's argv.
var dataDirRE = regexp.MustCompile(`^/[A-Za-z0-9/_.-]{0,255}$`)

// Space implements RollbackPoint. It refuses a database a template copy
// would not reproduce: one with its own GRANTs (datacl), a connection
// limit, or ALTER DATABASE ... SET settings, which CREATE DATABASE does not
// copy; and a read-only replica, which cannot create databases at all.
func (p *Postgres) Space(ctx context.Context) (Space, error) {
	live := p.db.Name
	out, err := p.psql(ctx, dbTimeout, "SELECT pg_is_in_recovery(), pg_database_size(d.oid), current_setting('data_directory'), "+
		"d.datacl IS NULL, d.datconnlimit, (SELECT count(*) FROM pg_db_role_setting s WHERE s.setdatabase = d.oid), "+
		"d.datistemplate, d.datallowconn FROM pg_database d WHERE d.datname = "+quoteLiteral(live))
	if err != nil {
		return Space{}, fmt.Errorf("database %s: %w", live, err)
	}
	line := strings.TrimSpace(string(out))
	if line == "" {
		return Space{}, fmt.Errorf("database %s does not exist in service %s", live, p.db.Service)
	}
	f := strings.Split(line, "|")
	if len(f) != 8 {
		return Space{}, fmt.Errorf("database %s: unexpected answer %q", live, line)
	}
	size, err := strconv.ParseInt(f[1], 10, 64)
	if err != nil || size < 0 {
		return Space{}, fmt.Errorf("database %s: size %q", live, f[1])
	}
	switch {
	case f[0] != "f":
		return Space{}, fmt.Errorf("database %s is in recovery (a read-only replica): it cannot be snapshotted here", live)
	case f[3] != "t" || f[4] != "-1" || f[5] != "0":
		return Space{}, fmt.Errorf("database %s has its own GRANTs, connection limit or ALTER DATABASE settings, which a template copy does not carry over; "+
			"the rollback-unsafe path supports only a database without them", live)
	case f[6] != "f" || f[7] != "t":
		return Space{}, fmt.Errorf("database %s is a template or does not allow connections", live)
	case !dataDirRE.MatchString(f[2]):
		return Space{}, fmt.Errorf("database %s: unexpected data directory %q", live, f[2])
	}
	free, err := p.free(ctx, f[2])
	if err != nil {
		return Space{}, err
	}
	return Space{Database: size, Free: free}, nil
}

// free is the space available on dir's filesystem in the Postgres
// container ("df -P -k": POSIX output, 1024-byte blocks).
func (p *Postgres) free(ctx context.Context, dir string) (int64, error) {
	out, err := p.d.composeTimeout(ctx, dbTimeout, nil, "exec", "-T", p.db.Service, "df", "-P", "-k", dir)
	if err != nil {
		return 0, fmt.Errorf("free space of %s: %w", dir, err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 {
		return 0, fmt.Errorf("free space of %s: unexpected df output %q", dir, out)
	}
	f := strings.Fields(lines[1])
	if len(f) != 6 {
		return 0, fmt.Errorf("free space of %s: unexpected df line %q", dir, lines[1])
	}
	kb, err := strconv.ParseInt(f[3], 10, 64)
	if err != nil || kb < 0 || kb > 1<<53 {
		return 0, fmt.Errorf("free space of %s: available %q", dir, f[3])
	}
	return kb * 1024, nil
}

// Exists implements RollbackPoint.
func (p *Postgres) Exists(ctx context.Context, names ...DBName) (map[DBName]bool, error) {
	if err := checkNames(names...); err != nil {
		return nil, err
	}
	lits := make([]string, len(names))
	for i, n := range names {
		lits[i] = quoteLiteral(n)
	}
	out, err := p.psql(ctx, dbTimeout, "SELECT datname FROM pg_database WHERE datname IN ("+strings.Join(lits, ", ")+") ORDER BY 1")
	if err != nil {
		return nil, fmt.Errorf("list databases: %w", err)
	}
	found := map[DBName]bool{}
	for _, n := range names {
		found[n] = false
	}
	for _, l := range strings.Fields(string(out)) {
		if _, ok := found[DBName(l)]; !ok {
			return nil, fmt.Errorf("list databases: unexpected answer %q", l)
		}
		found[DBName(l)] = true
	}
	return found, nil
}

// Derived implements RollbackPoint. starts_with, not LIKE: the live name
// may hold "_", which LIKE reads as a wildcard.
func (p *Postgres) Derived(ctx context.Context) ([]DBName, error) {
	live := p.db.Name
	if err := checkNames(live); err != nil {
		return nil, err
	}
	out, err := p.psql(ctx, dbTimeout, "SELECT datname FROM pg_database WHERE starts_with(datname, "+
		quoteLiteral(live+snapshotInfix)+") OR starts_with(datname, "+quoteLiteral(live+failedInfix)+
		") OR starts_with(datname, "+quoteLiteral(live+unverifiedInfix)+") ORDER BY 1")
	if err != nil {
		return nil, fmt.Errorf("list databases: %w", err)
	}
	var names []DBName
	for _, l := range strings.Fields(string(out)) {
		n := DBName(l)
		if !n.Valid() {
			return nil, fmt.Errorf("list databases: unexpected answer %q", l)
		}
		names = append(names, n)
	}
	return names, nil
}

// Snapshot implements RollbackPoint: CREATE DATABASE <snap> TEMPLATE
// <live>, owned by live's owner (a template copy belongs to whoever creates
// it otherwise), bounded by Database.SnapshotTimeout. When it fails or runs
// out of time, the copy may still run in the server, holding the live
// database (no session can connect to it meanwhile) and writing to the
// disk: StopCopy ends it before Snapshot returns.
func (p *Postgres) Snapshot(ctx context.Context, snap DBName) error {
	live := p.db.Name
	if err := checkNames(live, snap); err != nil {
		return err
	}
	if !IsSnapshotOf(snap, live) {
		return fmt.Errorf("%s is not a snapshot name of %s", snap, live)
	}
	out, err := p.psql(ctx, dbTimeout, "SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = "+quoteLiteral(live))
	if err != nil {
		return fmt.Errorf("owner of %s: %w", live, err)
	}
	owner := strings.TrimSpace(string(out))
	if owner == "" || len(owner) > maxDBName || strings.ContainsFunc(owner, unicode.IsControl) {
		return fmt.Errorf("owner of %s: unexpected answer %q", live, owner)
	}
	_, err = p.psqlAs(ctx, p.snapshotTimeout(), snapshotApp, "CREATE DATABASE "+quoteIdent(snap)+" WITH TEMPLATE "+quoteIdent(live)+
		" OWNER "+quoteIdentString(owner)+" STRATEGY FILE_COPY")
	if err != nil {
		if serr := p.StopCopy(context.WithoutCancel(ctx)); serr != nil {
			return fmt.Errorf("snapshot %s of %s: %w; the copy may still run in the server: %v", snap, live, err, serr)
		}
		return fmt.Errorf("snapshot %s of %s: %w", snap, live, err)
	}
	return nil
}

// snapshotTimeout is Database.SnapshotTimeout, or its default.
func (p *Postgres) snapshotTimeout() time.Duration {
	if p.db.SnapshotTimeout > 0 {
		return p.db.SnapshotTimeout
	}
	return DefaultSnapshotTimeout
}

// StopCopy implements RollbackPoint: it ends a template copy that
// outlived its psql (a timeout kills the docker CLI, not the session in the
// server; or the updater was killed): pg_cancel_backend, then
// pg_terminate_backend, each followed by a wait until no session of
// snapshotApp is left. Postgres removes a copy it did not finish, files and
// catalog row, on both; only a server crash leaves its files behind
// (docs/ops.md, "no_disk_space"). It returns nil once the session is gone,
// or when there was none.
func (p *Postgres) StopCopy(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, stopCopyTimeout)
	defer cancel()
	from := " FROM pg_stat_activity WHERE application_name = " + quoteLiteral(snapshotApp) + " AND pid <> pg_backend_pid()"
	for _, end := range []string{"pg_cancel_backend(pid)", "pg_terminate_backend(pid)"} {
		if _, err := p.psql(ctx, dbTimeout, "SELECT count("+end+")"+from); err != nil {
			return fmt.Errorf("end the copy's session: %w", err)
		}
		for waited := time.Duration(0); ; waited += time.Second {
			out, err := p.psql(ctx, dbTimeout, "SELECT count(*)"+from)
			if err != nil {
				return fmt.Errorf("look for the copy's session: %w", err)
			}
			if strings.TrimSpace(string(out)) == "0" {
				return nil
			}
			if waited >= stopCopyWait {
				break
			}
			if err := p.sleep(ctx, time.Second); err != nil {
				return fmt.Errorf("wait for the copy's session to end: %w", err)
			}
		}
	}
	return errors.New("the copy's session did not end")
}

// Swap implements RollbackPoint: it ends other sessions of the live
// database and the snapshot, then renames both in one transaction, so a
// crash or a failed rename leaves both names as they were. A session that
// connects between the two steps makes the renames fail; Swap tries again
// (swapAttempts, within swapTimeout).
func (p *Postgres) Swap(ctx context.Context, failed, snap DBName) error {
	live := p.db.Name
	if err := checkNames(live, failed, snap); err != nil {
		return err
	}
	if !IsSnapshotOf(snap, live) {
		return fmt.Errorf("%s is not a snapshot name of %s", snap, live)
	}
	if !isKeptOf(failed, live) {
		return fmt.Errorf("%s is not a failed or unverified name of %s", failed, live)
	}
	ctx, cancel := context.WithTimeout(ctx, swapTimeout)
	defer cancel()
	var err error
	for attempt := 1; attempt <= swapAttempts; attempt++ {
		_, err = p.psql(ctx, dbTimeout,
			"SELECT count(pg_terminate_backend(pid, 5000)) FROM pg_stat_activity WHERE datname IN ("+
				quoteLiteral(live)+", "+quoteLiteral(snap)+") AND pid <> pg_backend_pid()",
			"ALTER DATABASE "+quoteIdent(live)+" RENAME TO "+quoteIdent(failed)+"; "+
				"ALTER DATABASE "+quoteIdent(snap)+" RENAME TO "+quoteIdent(live))
		if err == nil || !strings.Contains(err.Error(), "is being accessed by other users") || attempt == swapAttempts {
			break
		}
		if serr := p.sleep(ctx, time.Second); serr != nil {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("swap %s and %s: %w", live, snap, err)
	}
	return nil
}

// Drop implements RollbackPoint. It drops only a snapshot name of the live
// database, and only while nobody uses it (no FORCE).
func (p *Postgres) Drop(ctx context.Context, snap DBName) error {
	if !IsSnapshotOf(snap, p.db.Name) {
		return fmt.Errorf("refusing to drop %s: not a snapshot of %s", snap, p.db.Name)
	}
	if _, err := p.psql(ctx, dbTimeout, "DROP DATABASE IF EXISTS "+quoteIdent(snap)); err != nil {
		return fmt.Errorf("drop %s: %w", snap, err)
	}
	return nil
}

// errNoRollbackPoint is returned when an update needs a rollback point the
// config does not configure.
var errNoRollbackPoint = errors.New("the config has no database section")
