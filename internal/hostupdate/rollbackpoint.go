package hostupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"

	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// RollbackPoint is the seam between the updater's rollback-unsafe path
// and the database the service migrates (ADR 0010, "The rollback-unsafe
// path"): a full copy of the live database taken while the service is
// stopped, and the swap that puts the copy back in its place. Postgres
// (NewPostgres) is the cloud's implementation, a template copy inside the
// Compose project's Postgres service; SQLite (NewSQLite) is the relay's,
// file operations by the relay binary of the service's own image on its
// data volume. The tests use a fake.
//
// The updater core owns the order and the crash safety: it records every
// step in pending.json before it takes it and decides by Exists what a
// step interrupted by a crash left behind. An implementation only has to
// make each method do exactly what it says or nothing, never half of it
// (Swap in particular).
//
// Every method is bounded by ctx and by its own timeout. Names are never
// chosen by an implementation: the core passes them, derived from the
// configured database and the release version (SnapshotName, FailedName,
// UnverifiedName).
// DBImage is the image a rollback point's operations run in (WithImage).
// The zero value is the image the service's container runs, as its user.
type DBImage struct {
	// ID is the local image ID; "" for the service container's image.
	ID string
	// Ref is where ID came from. An image gone since (an image prune after
	// the switch removes the previous version's) is pulled again by this
	// digest, and must be ID: the swap back needs the previous version's
	// binary. Zero: never pulled (the image runs, so it is here).
	Ref ImageRef
	// User is the container user the operations run as when ID is set: that
	// of the container that ran ID, never a later release's (which may be
	// the broken one). "" is the image's default user.
	User string
}

type RollbackPoint interface {
	// WithImage returns the rollback point whose operations run in img
	// (DBImage{}: the image the service's container runs). The relay's
	// SQLite runs its file operations with the relay binary of that image,
	// and the core names the previous version's image for everything an
	// unsafe install and its swap back do: the version whose schema the
	// snapshot holds. Postgres runs them in its own service and ignores it.
	WithImage(img DBImage) RollbackPoint
	// Space describes the live database before a snapshot: its size, the
	// free space on the filesystem a snapshot is written to, and whether
	// it can be snapshotted and swapped here at all. A database that
	// cannot (a read-only replica, settings a copy would not carry over)
	// is an error.
	Space(ctx context.Context) (Space, error)
	// Exists reports which of names exist as databases.
	Exists(ctx context.Context, names ...DBName) (map[DBName]bool, error)
	// Derived lists the databases whose names start with the live
	// database's name and "_pre_", "_failed_" or "_unverified_"
	// (SnapshotName, FailedName, UnverifiedName), sorted: the updater's
	// snapshots and kept databases,
	// also those this host's state does not know (replicated from another
	// primary, or a record that could not be saved). It works on a
	// read-only replica.
	Derived(ctx context.Context) ([]DBName, error)
	// Snapshot creates snap as a complete copy of the live database. It
	// fails, and creates nothing, while any other session uses the live
	// database. On an error the implementation stops a copy still
	// running in the database server before it returns, as far as it can;
	// snap may still appear (a copy that finished meanwhile), and the core
	// never takes such a snap for its own.
	Snapshot(ctx context.Context, snap DBName) error
	// StopCopy ends a copy Snapshot started that may still run in the
	// database server (a run killed during the copy), and returns once
	// none runs. nil when none did.
	StopCopy(ctx context.Context) error
	// Swap renames the live database to failed and snap to the live name,
	// both or neither. Sessions still using either database are ended
	// first: the service is stopped, so they are an operator's or a
	// backup's leftovers.
	Swap(ctx context.Context, failed, snap DBName) error
	// Drop removes the snapshot snap if it exists. It refuses any name
	// that is not a snapshot of the live database (SnapshotName): never
	// the live database, never a failed one.
	Drop(ctx context.Context, snap DBName) error
}

// Space is what RollbackPoint.Space reports, in bytes.
type Space struct {
	// Database is the size of the live database; a snapshot takes as
	// much.
	Database int64
	// Free is what is free for unprivileged use on the filesystem the
	// snapshot is written to.
	Free int64
	// Backup is what the backup, which runs after this check and before
	// the snapshot, writes to the same filesystem: a copy of the database
	// for the relay (its backup_command writes into the data volume), 0
	// for Postgres (its dump goes to BACKUP_DIR, docs/ops.md,
	// "no_disk_space").
	Backup int64
}

// Disk margin of a snapshot: besides the copy itself, the new release's
// migrations and the WAL need room. A snapshot needs the database's size,
// a quarter of it, the backup and a fixed margin free.
const snapshotMarginBytes = 1 << 30

// required is the free space a snapshot of s.Database needs.
func (s Space) required() int64 {
	return s.Database + s.Database/4 + s.Backup + snapshotMarginBytes
}

// DBName is a database name the updater uses: lower-case letters, digits
// and underscores, starting with a letter or underscore, at most 63 bytes
// (Postgres' identifier limit), so it never needs quoting. Quote it anyway
// (quoteIdent, quoteLiteral) wherever it goes into SQL.
type DBName string

// maxDBName is Postgres' identifier limit (NAMEDATALEN - 1).
const maxDBName = 63

// maxLiveDBName bounds the configured database name, so that its
// snapshot and failed names keep room for a version.
const maxLiveDBName = 31

var dbNameRE = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

// Valid reports whether n is a name the updater may use.
func (n DBName) Valid() bool { return len(n) <= maxDBName && dbNameRE.MatchString(string(n)) }

// String implements fmt.Stringer.
func (n DBName) String() string { return string(n) }

// Name suffixes of the databases the updater creates next to live.
const (
	snapshotInfix   = "_pre_"
	failedInfix     = "_failed_"
	unverifiedInfix = "_unverified_"
)

// SnapshotName is the snapshot taken of live before installing version:
// "<live>_pre_<version>", e.g. zeroaggro_pre_v1_2_0.
func SnapshotName(live DBName, version string) DBName {
	return derivedName(live, snapshotInfix, version)
}

// FailedName is the name live gets when version failed after migrating
// it: "<live>_failed_<version>", e.g. zeroaggro_failed_v1_2_0.
func FailedName(live DBName, version string) DBName {
	return derivedName(live, failedInfix, version)
}

// UnverifiedName is the name live gets when a swap back had no evidence
// that version failed, or that it never ran (restored_unverified):
// "<live>_unverified_<version>". It is not FailedName, so a standby does
// not take it for the primary's blame (standby.go).
func UnverifiedName(live DBName, version string) DBName {
	return derivedName(live, unverifiedInfix, version)
}

// keptName is the name the migrated database of p's version gets in a swap
// back: UnverifiedName for an unverified one, else FailedName.
func keptName(live DBName, version string, unverified bool) DBName {
	if unverified {
		return UnverifiedName(live, version)
	}
	return FailedName(live, version)
}

// versionOf reads back the version whose name n is (SnapshotName with
// snapshotInfix, FailedName with failedInfix): the suffix after the infix
// as v<major>_<minor>_<patch>[_<pre-release identifiers>], checked by
// deriving the name from it again. The names of the channels' versions
// (stable vX.Y.Z, edge vX.Y.Z-edge.<height>.g<sha7>) read back; a name not
// of this form does not (ok false), and neither does one of 63 bytes: it
// may be cut (derivedName), and a cut name reads back as another version.
func versionOf(n, live DBName, infix string) (v update.Version, version string, ok bool) {
	if len(n) >= maxDBName {
		return update.Version{}, "", false
	}
	rest, found := strings.CutPrefix(string(n), string(live)+infix)
	if !found {
		return update.Version{}, "", false
	}
	rest, found = strings.CutPrefix(rest, "v")
	if !found {
		return update.Version{}, "", false
	}
	ids := strings.Split(rest, "_")
	if len(ids) < 3 {
		return update.Version{}, "", false
	}
	version = "v" + strings.Join(ids[:3], ".")
	if len(ids) > 3 {
		version += "-" + strings.Join(ids[3:], ".")
	}
	v, err := update.ParseVersion(version)
	if err != nil || derivedName(live, infix, version) != n {
		return update.Version{}, "", false
	}
	return v, version, true
}

// isFailedOf reports whether n is a failed-database name of live.
func isFailedOf(n, live DBName) bool { return hasInfix(n, live, failedInfix) }

// isUnverifiedOf reports whether n is an unverified kept database of live.
func isUnverifiedOf(n, live DBName) bool { return hasInfix(n, live, unverifiedInfix) }

// isKeptOf reports whether n is a database the updater kept for the
// operator after a swap back (FailedName or UnverifiedName).
func isKeptOf(n, live DBName) bool { return isFailedOf(n, live) || isUnverifiedOf(n, live) }

func hasInfix(n, live DBName, infix string) bool {
	prefix := string(live) + infix
	return n.Valid() && len(n) > len(prefix) && strings.HasPrefix(string(n), prefix)
}

// IsSnapshotOf reports whether n is a snapshot name of live.
func IsSnapshotOf(n, live DBName) bool {
	prefix := string(live) + snapshotInfix
	return n.Valid() && len(n) > len(prefix) && strings.HasPrefix(string(n), prefix)
}

// derivedName is live+infix+version with every character of version
// outside [a-z0-9] lowered or replaced by "_". A name over 63 bytes is cut
// and ends in "_" and 8 hex digits of the version's SHA-256.
//
// The mapping is lossy: v1.2.0-rc.1 and v1.2.0-rc-1 share a name, and case
// is folded (v1.2.0-RC.1 too). That fails closed: on the primary the second
// version's install refuses with snapshot_exists, and a standby takes a
// _failed_ name for both versions (it holds back). versionOf reads such a
// name back as the lower-case, dotted form; the releases' own versions
// (vX.Y.Z, vX.Y.Z-edge.N.gSHA) are of that form and read back exactly.
func derivedName(live DBName, infix, version string) DBName {
	var b strings.Builder
	for _, r := range strings.ToLower(version) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	name := string(live) + infix + b.String()
	if len(name) > maxDBName {
		sum := sha256.Sum256([]byte(version))
		suffix := "_" + hex.EncodeToString(sum[:4])
		name = name[:maxDBName-len(suffix)] + suffix
	}
	return DBName(name)
}

// quoteIdent quotes n as an SQL identifier.
func quoteIdent(n DBName) string { return quoteIdentString(string(n)) }

// quoteIdentString quotes s as an SQL identifier.
func quoteIdentString(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// quoteLiteral quotes n as an SQL string literal.
func quoteLiteral(n DBName) string { return `'` + strings.ReplaceAll(string(n), `'`, `''`) + `'` }

// checkNames refuses names that are not valid, or not distinct.
func checkNames(names ...DBName) error {
	seen := map[DBName]bool{}
	for _, n := range names {
		if !n.Valid() {
			return fmt.Errorf("%q is not a database name the updater uses", n)
		}
		if seen[n] {
			return fmt.Errorf("database name %s twice", n)
		}
		seen[n] = true
	}
	return nil
}
