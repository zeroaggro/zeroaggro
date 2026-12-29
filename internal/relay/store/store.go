// Package store is the relay's SQLite persistence: the reconciler.Store
// adapter, the per-sink delivery state (sink_messages), source claims, agent
// heartbeats, metrics, the read-API queries and retention.
//
// It uses modernc.org/sqlite (pure Go, no CGO) in WAL mode with a single
// connection, so every statement and transaction is serialized inside the
// process. Write transactions start with BEGIN IMMEDIATE.
//
// Times: issues, sources, agents and sink_messages store fixed-width UTC
// text (timeLayout, microsecond precision), which is lossless for the
// reconciler's microsecond timestamps and sorts lexicographically. Metrics
// store Unix microseconds (time_us) for bucketing.
//
// The store belongs to one project (the relay's); every method works in it.
// No method reads the clock: callers pass now.
package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

// timeLayout is the stored text form of a time: fixed width, UTC, µs.
const timeLayout = "2006-01-02T15:04:05.000000Z"

// ErrNotFound is returned when a keyed row does not exist.
var ErrNotFound = errors.New("store: not found")

// RoutedSink is a sink that admits an issue, with its routing rule.
type RoutedSink struct {
	// ID is the sink ID (e.g. "telegram:<chat_id>", "webhook:<id>").
	ID string
	// Route is the sink's rule; the store uses its severity part
	// (sink.Route.Receives, Keeps) to decide where an occurrence opens and
	// whether it stays (sticky occurrences, #144).
	Route sink.Route
}

// RouteResolver returns the sinks that admit issue (their route tags
// match; see sink.Route.Admits), whatever its severity. nil, or an empty
// result, means no sinks. An ID listed twice counts once (the first entry
// wins).
type RouteResolver func(issue protocol.Issue) []RoutedSink

// Options configures a Store.
type Options struct {
	// Routes decides which sinks receive each issue. Commit writes the
	// delivery state of those sinks in the same transaction. nil means no
	// sinks.
	Routes RouteResolver
	// DisabledSources are created disabled when an agent first claims them
	// (see ClaimSources). Apply them to existing sources with
	// SyncDisabledSources.
	DisabledSources []protocol.SourceID
}

// Store is the relay's SQLite store. It is safe for concurrent use; the
// reconcile methods additionally require the caller's per-scope
// serialization (see reconciler.Store). Sink calls are serialized per row
// by delivery and refresh leases instead (lease.go).
type Store struct {
	db      *sql.DB
	project protocol.ProjectID
	routes  RouteResolver

	mu       sync.Mutex // guards disabled
	disabled map[protocol.SourceID]bool

	// leaseMu guards leases, the in-flight delivery and refresh leases
	// (lease.go). It is never held across a database call.
	leaseMu sync.Mutex
	leases  map[leaseKey]*activeLease
}

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Open opens (creating if needed) the database at path for project and
// applies pending migrations. path ":memory:" is not supported (WAL needs a
// file).
func Open(ctx context.Context, path string, project protocol.ProjectID, opts Options) (*Store, error) {
	if err := project.Validate(); err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	if path == "" || strings.ContainsAny(path, "?#") || path == ":memory:" || strings.HasPrefix(path, "file:") {
		return nil, fmt.Errorf("store: invalid database path %q", path)
	}
	dsn := path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open: %w", err)
	}
	// One connection: SQLite has a single writer anyway, and it makes
	// BEGIN IMMEDIATE transactions and plain reads queue in-process instead
	// of failing with SQLITE_BUSY.
	db.SetMaxOpenConns(1)
	db.SetConnMaxIdleTime(0)
	db.SetConnMaxLifetime(0)

	s := &Store{db: db, project: project, routes: opts.Routes, disabled: map[protocol.SourceID]bool{},
		leases: map[leaseKey]*activeLease{}}
	for _, id := range opts.DisabledSources {
		s.disabled[id] = true
	}
	if err := s.checkPragmas(ctx); err != nil {
		db.Close()
		return nil, err
	}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// JournalMode returns the database's journal mode ("wal" when open).
func (s *Store) JournalMode(ctx context.Context) (string, error) {
	var mode string
	err := s.db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode)
	return strings.ToLower(mode), err
}

func (s *Store) checkPragmas(ctx context.Context) error {
	mode, err := s.JournalMode(ctx)
	if err != nil {
		return fmt.Errorf("store: journal_mode: %w", err)
	}
	if mode != "wal" {
		return fmt.Errorf("store: journal_mode is %q, want wal", mode)
	}
	var fk int
	if err := s.db.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		return fmt.Errorf("store: foreign_keys not enabled (%d, %v)", fk, err)
	}
	return nil
}

// Ready is the relay's readiness check (GET /readyz): the database answers,
// and every migration this binary embeds is recorded as applied. Later
// ones (a newer release ran here) do not count against it: a release's
// migrations leave the previous release working (ADR 0010).
func (s *Store) Ready(ctx context.Context) error {
	names, err := migrationVersions()
	if err != nil {
		return err
	}
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations WHERE version IN (SELECT value FROM json_each(?))",
		jsonStrings(names)).Scan(&n); err != nil {
		return fmt.Errorf("store: ready: %w", err)
	}
	if n != len(names) {
		return fmt.Errorf("store: ready: %d of %d migrations applied", n, len(names))
	}
	return nil
}

// migrationVersions are the embedded migrations' versions, sorted.
func migrationVersions() ([]string, error) {
	names, err := fs.Glob(migrationsFS, "migrations/*.sql")
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	for i, name := range names {
		names[i] = strings.TrimSuffix(strings.TrimPrefix(name, "migrations/"), ".sql")
	}
	return names, nil
}

// jsonStrings encodes ss as a JSON array for json_each.
func jsonStrings(ss []string) string {
	b, _ := json.Marshal(ss)
	return string(b)
}

// migrate applies every embedded migration not yet recorded in
// schema_migrations, each in its own transaction.
func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version TEXT PRIMARY KEY,
		applied_at TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("store: create schema_migrations: %w", err)
	}
	versions, err := migrationVersions()
	if err != nil {
		return err
	}
	for _, version := range versions {
		body, err := migrationsFS.ReadFile("migrations/" + version + ".sql")
		if err != nil {
			return err
		}
		err = s.inTx(ctx, func(tx *sql.Tx) error {
			var n int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations WHERE version = ?", version).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				return nil
			}
			if _, err := tx.ExecContext(ctx, string(body)); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)",
				version, fmtTime(time.Now()))
			return err
		})
		if err != nil {
			return fmt.Errorf("store: migration %s: %w", version, err)
		}
	}
	return nil
}

// inTx runs fn in a write transaction (BEGIN IMMEDIATE) and commits it if fn
// returns nil.
func (s *Store) inTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// fmtTime formats t as stored text (UTC, microseconds).
func fmtTime(t time.Time) string { return t.UTC().Truncate(time.Microsecond).Format(timeLayout) }

// parseTime parses stored text.
func parseTime(s string) (time.Time, error) {
	t, err := time.Parse(timeLayout, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("store: bad stored time %q: %w", s, err)
	}
	return t.UTC(), nil
}

// parseNullTime parses a nullable stored time.
func parseNullTime(ns sql.NullString) (*time.Time, error) {
	if !ns.Valid {
		return nil, nil
	}
	t, err := parseTime(ns.String)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func nullTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return fmtTime(*t)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// expectOne checks that a statement changed exactly one row.
func expectOne(res sql.Result, what string) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("store: %s: %d rows affected, want 1", what, n)
	}
	return nil
}
