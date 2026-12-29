package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/reconciler"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

const project = protocol.ProjectID("home")

var (
	ctx   = context.Background()
	t0    = time.Date(2026, 12, 11, 10, 0, 0, 123456000, time.UTC)
	scope = reconciler.Scope{Project: project, Source: "nas-01/disk"}
)

// routeByTag sends tag "ops" to sink "telegram:1", tag "home" to
// "telegram:2", and untagged issues to "telegram:1", every severity.
var routeByTag = tagRoutes(func(tags []string) []string {
	var out []string
	for _, t := range tags {
		switch t {
		case "ops":
			out = append(out, "telegram:1")
		case "home":
			out = append(out, "telegram:2")
		}
	}
	if len(tags) == 0 {
		out = append(out, "telegram:1")
	}
	return out
})

// tagRoutes adapts a tag → sink IDs mapping to a RouteResolver whose sinks
// receive every severity.
func tagRoutes(f func(tags []string) []string) RouteResolver {
	return func(is protocol.Issue) []RoutedSink {
		var out []RoutedSink
		for _, id := range f(is.RouteTags) {
			out = append(out, RoutedSink{ID: id})
		}
		return out
	}
}

func openStore(t *testing.T, path string, opts Options) *Store {
	t.Helper()
	if path == "" {
		path = filepath.Join(t.TempDir(), "relay.db")
	}
	s, err := Open(ctx, path, project, opts)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func newStore(t *testing.T) *Store { return openStore(t, "", Options{Routes: routeByTag}) }

func obs(key string, sev protocol.Severity, title string, tags ...string) protocol.Observation {
	return protocol.Observation{StableKey: protocol.StableKey(key), Severity: sev, Title: title, RouteTags: tags}
}

func process(t *testing.T, s *Store, sc reconciler.Scope, now time.Time, o ...protocol.Observation) reconciler.Result {
	t.Helper()
	if o == nil {
		o = []protocol.Observation{}
	}
	res, err := reconciler.Process(ctx, s, sc, o, now)
	if err != nil {
		t.Fatalf("Process: %v", err)
	}
	return res
}

// allOccurrences returns every issue row of the project.
func allOccurrences(t *testing.T, s *Store) []protocol.Issue {
	t.Helper()
	is, err := queryIssues(ctx, s.db, `SELECT `+issueCols+` FROM issues ORDER BY id, first_seen_at`)
	if err != nil {
		t.Fatal(err)
	}
	return is
}

type msgRow struct {
	Sink, Issue, First, Msg string
	Action                  PendingAction
	Notify                  bool
	Attempts                int
	NextAttempt             sql.NullString
}

func sinkRows(t *testing.T, s *Store) []msgRow {
	t.Helper()
	rows, err := s.db.Query(`SELECT sink_id, issue_id, first_seen_at, external_msg_id, pending_action, pending_notify, attempts, next_attempt_at
		FROM sink_messages ORDER BY issue_id, first_seen_at, sink_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []msgRow
	for rows.Next() {
		var r msgRow
		if err := rows.Scan(&r.Sink, &r.Issue, &r.First, &r.Msg, &r.Action, &r.Notify, &r.Attempts, &r.NextAttempt); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func rowFor(t *testing.T, s *Store, sinkID string) msgRow {
	t.Helper()
	var found []msgRow
	for _, r := range sinkRows(t, s) {
		if r.Sink == sinkID {
			found = append(found, r)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want exactly one row for %s, got %+v", sinkID, found)
	}
	return found[0]
}

func TestOpenSetsPragmasAndIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relay.db")
	s := openStore(t, path, Options{})
	mode, err := s.JournalMode(ctx)
	if err != nil || mode != "wal" {
		t.Fatalf("journal_mode = %q, %v", mode, err)
	}
	var busy, fk, syncMode int
	s.db.QueryRow("PRAGMA busy_timeout").Scan(&busy)
	s.db.QueryRow("PRAGMA foreign_keys").Scan(&fk)
	s.db.QueryRow("PRAGMA synchronous").Scan(&syncMode)
	if busy != 5000 || fk != 1 || syncMode != 1 { // 1 = NORMAL
		t.Fatalf("busy_timeout %d foreign_keys %d synchronous %d", busy, fk, syncMode)
	}
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A"))
	s.Close()

	s2 := openStore(t, path, Options{})
	var migrations int
	s2.db.QueryRow("SELECT COUNT(*) FROM schema_migrations").Scan(&migrations)
	embedded, _ := fs.Glob(migrationsFS, "migrations/*.sql")
	if migrations != len(embedded) || len(embedded) < 2 {
		t.Fatalf("schema_migrations rows = %d after reopen, want one per embedded migration (%d)", migrations, len(embedded))
	}
	got, err := s2.Standing(ctx, scope)
	if err != nil || len(got) != 1 || !got[0].FirstSeenAt.Equal(t0) {
		t.Fatalf("reopen lost data: %+v %v", got, err)
	}
}

func TestOpenRejectsBadInput(t *testing.T) {
	for _, p := range []string{"", ":memory:", "file:x.db", "x.db?mode=ro"} {
		if _, err := Open(ctx, p, project, Options{}); err == nil {
			t.Errorf("Open(%q) succeeded", p)
		}
	}
	if _, err := Open(ctx, filepath.Join(t.TempDir(), "x.db"), "bad:project", Options{}); err == nil {
		t.Error("Open with an invalid project succeeded")
	}
}

func TestLifecycleKeepsHistoryAndRoundTripsExactly(t *testing.T) {
	s := newStore(t)
	// Open.
	res := process(t, s, scope, t0, obs("disk", protocol.SeverityWarn, "Disk 85%", "ops"))
	if len(res.Events) != 1 || res.Events[0].Kind != reconciler.EventOpen {
		t.Fatalf("open events: %+v", res.Events)
	}
	// Unchanged round: last_seen_at moves, no event.
	t1 := t0.Add(time.Minute + 7*time.Microsecond)
	if res := process(t, s, scope, t1, obs("disk", protocol.SeverityWarn, "Disk 85%", "ops")); len(res.Events) != 0 {
		t.Fatalf("unchanged round produced events: %+v", res.Events)
	}
	// Update.
	t2 := t1.Add(time.Minute)
	res = process(t, s, scope, t2, obs("disk", protocol.SeverityCritical, "Disk 97%", "ops"))
	if len(res.Events) != 1 || res.Events[0].Kind != reconciler.EventUpdate || !res.Events[0].Notify {
		t.Fatalf("update events: %+v", res.Events)
	}
	standing, _ := s.Standing(ctx, scope)
	if len(standing) != 1 || standing[0].Title != "Disk 97%" || !standing[0].LastSeenAt.Equal(t2) || !standing[0].FirstSeenAt.Equal(t0) {
		t.Fatalf("after update: %+v", standing)
	}
	// Resolve.
	t3 := t2.Add(time.Minute)
	res = process(t, s, scope, t3)
	if len(res.Events) != 1 || res.Events[0].Kind != reconciler.EventResolve {
		t.Fatalf("resolve events: %+v", res.Events)
	}
	if st, _ := s.Standing(ctx, scope); len(st) != 0 {
		t.Fatalf("standing after resolve: %+v", st)
	}
	// Reopen: a new occurrence, history kept.
	t4 := t3.Add(time.Minute + 999*time.Microsecond)
	res = process(t, s, scope, t4, obs("disk", protocol.SeverityInfo, "Disk 80%"))
	if len(res.Events) != 1 || res.Events[0].Kind != reconciler.EventOpen {
		t.Fatalf("reopen events: %+v", res.Events)
	}
	occ := allOccurrences(t, s)
	if len(occ) != 2 {
		t.Fatalf("want 2 occurrences, got %+v", occ)
	}
	old, cur := occ[0], occ[1]
	if old.ID != cur.ID || old.ID != "home:nas-01/disk:disk" {
		t.Fatalf("ids: %q %q", old.ID, cur.ID)
	}
	if old.Status != protocol.StatusResolved || old.ResolvedAt == nil || !old.ResolvedAt.Equal(t3) ||
		!old.FirstSeenAt.Equal(t0) || !old.LastSeenAt.Equal(t2) || old.Title != "Disk 97%" || !slices.Equal(old.RouteTags, []string{"ops"}) {
		t.Fatalf("history row changed: %+v", old)
	}
	if cur.Status != protocol.StatusOpen || cur.ResolvedAt != nil || !cur.FirstSeenAt.Equal(t4) || cur.RouteTags == nil {
		t.Fatalf("new occurrence: %+v", cur)
	}
	// Exact (ID, FirstSeenAt) round trip at microseconds, including the
	// time zone.
	if old.FirstSeenAt != t0 || cur.FirstSeenAt != t4 || cur.FirstSeenAt.Location() != time.UTC {
		t.Fatalf("time round trip not exact: %v / %v", old.FirstSeenAt, cur.FirstSeenAt)
	}
	for _, is := range occ {
		if err := is.Validate(); err != nil {
			t.Fatalf("stored issue invalid: %v", err)
		}
	}
}

func TestStandingIsScoped(t *testing.T) {
	s := newStore(t)
	other := reconciler.Scope{Project: project, Source: "pi/cpu"}
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A"))
	process(t, s, other, t0, obs("a", protocol.SeverityWarn, "A"))
	process(t, s, other, t0.Add(time.Second))
	st, _ := s.Standing(ctx, scope)
	if len(st) != 1 || st[0].SourceID != scope.Source {
		t.Fatalf("standing leaked across scopes: %+v", st)
	}
	if st, _ := s.Standing(ctx, other); len(st) != 0 {
		t.Fatalf("resolved issue in standing: %+v", st)
	}
	if _, err := s.Standing(ctx, reconciler.Scope{Project: "other", Source: "x"}); err == nil {
		t.Fatal("foreign project scope accepted")
	}
}

func TestCommitNeverTouchesResolvedRows(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A"))
	process(t, s, scope, t0.Add(time.Minute))
	before := allOccurrences(t, s)

	resolved := before[0]
	// Upserting the resolved occurrence as standing must fail and roll back.
	forged := resolved
	forged.Status, forged.ResolvedAt, forged.Title = protocol.StatusOpen, nil, "rewritten"
	err := s.Commit(ctx, scope, reconciler.Result{Standing: []protocol.Issue{forged}})
	if err == nil {
		t.Fatal("Commit overwrote a resolved occurrence")
	}
	// Resolving it again must fail too.
	again := resolved
	later := t0.Add(time.Hour)
	again.ResolvedAt = &later
	err = s.Commit(ctx, scope, reconciler.Result{Events: []reconciler.Event{{Kind: reconciler.EventResolve, Issue: again}}})
	if err == nil {
		t.Fatal("Commit re-resolved a resolved occurrence")
	}
	if after := allOccurrences(t, s); !slices.EqualFunc(before, after, issuesEqual) {
		t.Fatalf("resolved row changed:\n%+v\n%+v", before, after)
	}
}

func TestCommitIsAtomic(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A"))
	st, _ := s.Standing(ctx, scope)
	good := st[0]
	good.Title = "changed"
	good.LastSeenAt = t0.Add(time.Minute)
	// A second open occurrence of the same id violates the partial unique
	// index; the whole round must roll back, including the first upsert.
	dup := st[0]
	dup.FirstSeenAt = t0.Add(time.Second)
	dup.LastSeenAt = dup.FirstSeenAt
	if err := s.Commit(ctx, scope, reconciler.Result{Standing: []protocol.Issue{good, dup}}); err == nil {
		t.Fatal("two open occurrences of one id accepted")
	}
	if got, _ := s.Standing(ctx, scope); len(got) != 1 || got[0].Title != "A" {
		t.Fatalf("partial commit: %+v", got)
	}
	// Out-of-scope issues are rejected before touching the database.
	alien := st[0]
	alien.SourceID = "pi/cpu"
	if err := s.Commit(ctx, scope, reconciler.Result{Standing: []protocol.Issue{alien}}); err == nil {
		t.Fatal("out-of-scope issue accepted")
	}
}

func issuesEqual(a, b protocol.Issue) bool {
	return fmt.Sprintf("%+v", a) == fmt.Sprintf("%+v", b) && a.ResolvedAt.Equal(*b.ResolvedAt)
}

func TestSinkMessagesOpenAndUpdateCoalescing(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityCritical, "A", "ops"))
	r := rowFor(t, s, "telegram:1")
	if r.Action != ActionOpen || !r.Notify || r.Msg != "" {
		t.Fatalf("open row: %+v", r)
	}
	// Update before the open was delivered: stays open, and the pending
	// loud Open stays loud although the issue is no longer critical.
	process(t, s, scope, t0.Add(time.Minute), obs("a", protocol.SeverityWarn, "A2", "ops"))
	if r := rowFor(t, s, "telegram:1"); r.Action != ActionOpen || !r.Notify {
		t.Fatalf("update before delivery: %+v", r)
	}
	// Deliver the open.
	deliverAll(t, s, t0.Add(2*time.Minute), "m1")
	if r := rowFor(t, s, "telegram:1"); r.Action != ActionNone || r.Msg != "m1" {
		t.Fatalf("after delivery: %+v", r)
	}
	// Escalation: update with notify.
	process(t, s, scope, t0.Add(3*time.Minute), obs("a", protocol.SeverityCritical, "A3", "ops"))
	if r := rowFor(t, s, "telegram:1"); r.Action != ActionUpdate || !r.Notify {
		t.Fatalf("escalation: %+v", r)
	}
	// A further non-notifying update keeps notify (sticky).
	process(t, s, scope, t0.Add(4*time.Minute), obs("a", protocol.SeverityCritical, "A4", "ops"))
	if r := rowFor(t, s, "telegram:1"); r.Action != ActionUpdate || !r.Notify {
		t.Fatalf("sticky notify lost: %+v", r)
	}
	deliverAll(t, s, t0.Add(5*time.Minute), "m1")
	// A plain update after delivery does not notify.
	process(t, s, scope, t0.Add(6*time.Minute), obs("a", protocol.SeverityCritical, "A5", "ops"))
	if r := rowFor(t, s, "telegram:1"); r.Action != ActionUpdate || r.Notify {
		t.Fatalf("plain update: %+v", r)
	}
}

func TestSinkMessagesOpenThenResolveBeforeDeliveryDeletesRow(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops", "home"))
	if n := len(sinkRows(t, s)); n != 2 {
		t.Fatalf("want 2 rows, got %d", n)
	}
	process(t, s, scope, t0.Add(time.Minute))
	if rows := sinkRows(t, s); len(rows) != 0 {
		t.Fatalf("undelivered rows survived the resolve: %+v", rows)
	}
}

func TestSinkMessagesResolveWithMessage(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"))
	deliverAll(t, s, t0.Add(time.Second), "m1")
	process(t, s, scope, t0.Add(time.Minute))
	r := rowFor(t, s, "telegram:1")
	if r.Action != ActionResolve || r.Notify || r.Msg != "m1" {
		t.Fatalf("resolve row: %+v", r)
	}
	ds, _ := s.PendingDeliveries(ctx, scope, t0.Add(2*time.Minute))
	if len(ds) != 1 || ds[0].Event().Kind != reconciler.EventResolve || ds[0].Issue.Status != protocol.StatusResolved || ds[0].MessageID != "m1" {
		t.Fatalf("pending resolve: %+v", ds)
	}
	commitAt(t, s, ds[0].Key, "", t0.Add(2*time.Minute))
	if rows := sinkRows(t, s); len(rows) != 0 {
		t.Fatalf("resolve success must delete the row: %+v", rows)
	}
}

func TestSinkMessagesRouteChange(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"))
	deliverAll(t, s, t0.Add(time.Second), "m1")
	// Route moves from ops (telegram:1) to home (telegram:2).
	process(t, s, scope, t0.Add(time.Minute), obs("a", protocol.SeverityWarn, "A", "home"))
	if r := rowFor(t, s, "telegram:1"); r.Action != ActionResolve || r.Msg != "m1" {
		t.Fatalf("old sink: %+v", r)
	}
	if r := rowFor(t, s, "telegram:2"); r.Action != ActionOpen || r.Notify || r.Msg != "" {
		t.Fatalf("new sink: %+v", r)
	}
	// Moving back before anything is delivered: telegram:1 has a live
	// message, so it becomes an update; telegram:2 never posted, so its row
	// is deleted.
	process(t, s, scope, t0.Add(2*time.Minute), obs("a", protocol.SeverityWarn, "A", "ops"))
	rows := sinkRows(t, s)
	if len(rows) != 1 || rows[0].Sink != "telegram:1" || rows[0].Action != ActionUpdate {
		t.Fatalf("after moving back: %+v", rows)
	}
	// A critical issue newly routed to a sink opens loudly there.
	process(t, s, scope, t0.Add(3*time.Minute), obs("a", protocol.SeverityCritical, "A", "ops", "home"))
	if r := rowFor(t, s, "telegram:2"); r.Action != ActionOpen || !r.Notify {
		t.Fatalf("newly routed critical: %+v", r)
	}
}

func TestSinkMessagesBackoffPreserved(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"))
	ds, _ := s.PendingDeliveries(ctx, scope, t0)
	retry := t0.Add(10 * time.Minute)
	failAt(t, s, ds[0].Key, t0, retry, "telegram: 429 "+strings.Repeat("x", 2000))
	r := rowFor(t, s, "telegram:1")
	if r.Attempts != 1 || r.NextAttempt.String != fmtTime(retry) || r.Action != ActionOpen {
		t.Fatalf("after failure: %+v", r)
	}
	var lastErr string
	s.db.QueryRow(`SELECT last_error FROM sink_messages`).Scan(&lastErr)
	if len(lastErr) != maxErrorLen {
		t.Fatalf("last_error not truncated: %d", len(lastErr))
	}
	// A new event for the row keeps the backoff.
	process(t, s, scope, t0.Add(time.Minute), obs("a", protocol.SeverityWarn, "A2", "ops"))
	if r := rowFor(t, s, "telegram:1"); r.NextAttempt.String != fmtTime(retry) || r.Attempts != 1 {
		t.Fatalf("backoff lost: %+v", r)
	}
	// Not due before retry.
	if scopes, _ := s.DueScopes(ctx, t0.Add(5*time.Minute)); len(scopes) != 0 {
		t.Fatalf("due during backoff: %+v", scopes)
	}
	if ds, _ := s.PendingDeliveries(ctx, scope, t0.Add(5*time.Minute)); len(ds) != 0 {
		t.Fatalf("pending during backoff: %+v", ds)
	}
	scopes, _ := s.DueScopes(ctx, retry)
	if len(scopes) != 1 || scopes[0] != scope {
		t.Fatalf("due scopes at retry: %+v", scopes)
	}
	// Success clears the retry state.
	deliverAll(t, s, retry, "m1")
	if r := rowFor(t, s, "telegram:1"); r.Attempts != 0 || r.NextAttempt.Valid || r.Action != ActionNone {
		t.Fatalf("after success: %+v", r)
	}
	if _, ok, err := s.ClaimDelivery(ctx, DeliveryKey{SinkID: "nope", IssueID: "x", FirstSeenAt: t0}, retry); ok || err != nil {
		t.Fatalf("claim of an unknown row: %v %v", ok, err)
	}
}

func TestPendingDeliveriesOrderAcrossOccurrences(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"))
	deliverAll(t, s, t0.Add(time.Second), "m1")
	process(t, s, scope, t0.Add(time.Minute))                                                // resolve pending
	process(t, s, scope, t0.Add(2*time.Minute), obs("a", protocol.SeverityWarn, "A", "ops")) // reopen
	ds, err := s.PendingDeliveries(ctx, scope, t0.Add(3*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != 2 || ds[0].Action != ActionResolve || ds[1].Action != ActionOpen ||
		!ds[0].Key.FirstSeenAt.Equal(t0) || ds[0].MessageID != "m1" || ds[1].MessageID != "" {
		t.Fatalf("order: %+v", ds)
	}
	if ds[1].Event().Kind != reconciler.EventOpen || ds[1].Event().Issue.Status != protocol.StatusOpen {
		t.Fatalf("event: %+v", ds[1].Event())
	}
}

func TestCommitDeliveryPostedAt(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"))
	deliverAll(t, s, t0.Add(time.Second), "m1")
	posted := func() string {
		var p string
		s.db.QueryRow(`SELECT posted_at FROM sink_messages`).Scan(&p)
		return p
	}
	if posted() != fmtTime(t0.Add(time.Second)) {
		t.Fatalf("posted_at %s", posted())
	}
	// Same ID: posted_at unchanged.
	process(t, s, scope, t0.Add(time.Minute), obs("a", protocol.SeverityWarn, "A2", "ops"))
	deliverAll(t, s, t0.Add(2*time.Minute), "m1")
	if posted() != fmtTime(t0.Add(time.Second)) {
		t.Fatalf("posted_at moved on an in-place edit: %s", posted())
	}
	// New ID (escalation re-post): posted_at = now.
	process(t, s, scope, t0.Add(3*time.Minute), obs("a", protocol.SeverityCritical, "A3", "ops"))
	deliverAll(t, s, t0.Add(4*time.Minute), "m2")
	if posted() != fmtTime(t0.Add(4*time.Minute)) || rowFor(t, s, "telegram:1").Msg != "m2" {
		t.Fatalf("posted_at after re-post: %s", posted())
	}
}

// deliverAll marks every pending delivery of scope as delivered with msg.
func deliverAll(t *testing.T, s *Store, now time.Time, msg sink.MessageID) {
	t.Helper()
	ds, err := s.PendingDeliveries(ctx, scope, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range ds {
		commitAt(t, s, d.Key, msg, now)
	}
}

func TestRefreshCandidatesAndSwap(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"), obs("b", protocol.SeverityWarn, "B", "ops"))
	if c, _ := s.RefreshCandidates(ctx, nil); len(c) != 0 {
		t.Fatalf("undelivered rows are not refresh candidates: %+v", c)
	}
	deliverAll(t, s, t0.Add(time.Second), "m1")
	// b gets a pending update: not a candidate.
	process(t, s, scope, t0.Add(time.Minute), obs("a", protocol.SeverityWarn, "A", "ops"), obs("b", protocol.SeverityWarn, "B2", "ops"))
	cands, err := s.RefreshCandidates(ctx, &scope)
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 1 || cands[0].Issue.StableKey != "a" || cands[0].MessageID != "m1" || !cands[0].PostedAt.Equal(t0.Add(time.Second)) || cands[0].Scope != scope {
		t.Fatalf("candidates: %+v", cands)
	}
	key := cands[0].Key
	if res := refreshTo(t, s, key, "m9", t0.Add(44*time.Hour)); !res.Swapped || res.Pending {
		t.Fatalf("swap: %+v", res)
	}
	// The same ID (no rotation) and "" store nothing.
	for _, id := range []sink.MessageID{"m9", ""} {
		if res := refreshTo(t, s, key, id, t0.Add(45*time.Hour)); res.Swapped {
			t.Fatalf("refresh to %q swapped", id)
		}
	}
	c2, _ := s.RefreshCandidates(ctx, nil)
	if len(c2) != 1 || c2[0].MessageID != "m9" || !c2[0].PostedAt.Equal(t0.Add(44*time.Hour)) {
		t.Fatalf("after swap: %+v", c2)
	}
	// Resolved occurrences are never refresh candidates.
	process(t, s, scope, t0.Add(2*time.Minute))
	if c, _ := s.RefreshCandidates(ctx, nil); len(c) != 0 {
		t.Fatalf("resolved occurrence offered for refresh: %+v", c)
	}
}

func TestRotationCandidatesArePendingUpdatesWithAMessage(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"), obs("b", protocol.SeverityWarn, "B", "ops"))
	if c, _ := s.RotationCandidates(ctx, nil); len(c) != 0 {
		t.Fatalf("pending opens without a message are not rotation candidates: %+v", c)
	}
	deliverAll(t, s, t0.Add(time.Second), "m1")
	// b gets a pending update whose delivery fails: a rotation candidate,
	// still pending afterwards; a stays a refresh candidate only.
	process(t, s, scope, t0.Add(time.Minute), obs("a", protocol.SeverityWarn, "A", "ops"), obs("b", protocol.SeverityWarn, "B2", "ops"))
	ds, _ := s.PendingDeliveries(ctx, scope, t0.Add(time.Minute))
	if len(ds) != 1 {
		t.Fatalf("pending: %+v", ds)
	}
	failAt(t, s, ds[0].Key, t0.Add(time.Minute), t0.Add(time.Hour), "boom")
	cands, err := s.RotationCandidates(ctx, &scope)
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 1 || cands[0].Issue.StableKey != "b" || cands[0].Issue.Title != "B2" || cands[0].MessageID != "m1" ||
		!cands[0].PostedAt.Equal(t0.Add(time.Second)) {
		t.Fatalf("rotation candidates: %+v", cands)
	}
	if res := refreshTo(t, s, cands[0].Key, "m2", t0.Add(44*time.Hour)); !res.Swapped || !res.Pending {
		t.Fatalf("swap: %+v (the update's backoff has ended: Pending)", res)
	}
	ds, _ = s.PendingDeliveries(ctx, scope, t0.Add(2*time.Hour))
	if len(ds) != 1 || ds[0].Action != ActionUpdate || ds[0].MessageID != "m2" {
		t.Fatalf("the update stays pending on the new message: %+v", ds)
	}
	// Resolved: neither a refresh nor a rotation candidate.
	process(t, s, scope, t0.Add(3*time.Hour))
	if c, _ := s.RotationCandidates(ctx, nil); len(c) != 0 {
		t.Fatalf("resolved occurrence offered for rotation: %+v", c)
	}
}

func TestSourcesWithOpenIssues(t *testing.T) {
	s := newStore(t)
	if got, err := s.SourcesWithOpenIssues(ctx); err != nil || len(got) != 0 {
		t.Fatalf("empty store: %v %v", got, err)
	}
	other := reconciler.Scope{Project: project, Source: "a/first"}
	s.ClaimSources(ctx, "nas-01", []protocol.SourceID{"a/first"}, t0)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A"), obs("b", protocol.SeverityWarn, "B"))
	process(t, s, other, t0, obs("x", protocol.SeverityWarn, "X"))
	got, err := s.SourcesWithOpenIssues(ctx)
	if err != nil || !slices.Equal(got, []protocol.SourceID{"a/first", scope.Source}) {
		t.Fatalf("got %v %v, want each source once, sorted", got, err)
	}
	process(t, s, other, t0.Add(time.Minute)) // resolved
	if got, _ := s.SourcesWithOpenIssues(ctx); !slices.Equal(got, []protocol.SourceID{scope.Source}) {
		t.Fatalf("a source with only resolved issues is listed: %v", got)
	}
}

func TestAgentSourcesWithOpenIssues(t *testing.T) {
	s := newStore(t)
	at := func(src protocol.SourceID) reconciler.Scope { return reconciler.Scope{Project: project, Source: src} }
	dms := protocol.DeadMansSwitchSourceID("nas-01")
	if _, err := s.ClaimSources(ctx, "nas-01", []protocol.SourceID{"nas-01/smart", "nas-01/cpu", "nas-01/quiet"}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimSources(ctx, "pi-02", []protocol.SourceID{"pi-02/cpu"}, t0); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureReceiverSource(ctx, dms, "nas-01", t0); err != nil {
		t.Fatal(err)
	}
	for _, src := range []protocol.SourceID{"nas-01/smart", "nas-01/cpu", "pi-02/cpu", dms} {
		process(t, s, at(src), t0, obs("k", protocol.SeverityCritical, "K"))
	}
	process(t, s, at("nas-01/quiet"), t0) // claimed, nothing open

	got, err := s.AgentSourcesWithOpenIssues(ctx, "nas-01")
	if err != nil || !slices.Equal(got, []protocol.SourceID{"nas-01/cpu", "nas-01/smart"}) {
		t.Fatalf("got %v %v: want only nas-01's own sources with open issues, sorted, without its DMS", got, err)
	}
	process(t, s, at("nas-01/cpu"), t0.Add(time.Minute)) // resolved
	if got, _ := s.AgentSourcesWithOpenIssues(ctx, "nas-01"); !slices.Equal(got, []protocol.SourceID{"nas-01/smart"}) {
		t.Fatalf("after a resolve: %v", got)
	}
	if got, err := s.AgentSourcesWithOpenIssues(ctx, "unknown"); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("unknown agent: %#v %v", got, err)
	}
}

func TestRetainSinks(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops", "home"))
	res, err := s.RetainSinks(ctx, []SinkTarget{{ID: "telegram:2", Fingerprint: "fp2"}})
	if err != nil || res.Removed != 1 || len(res.Retargeted) != 0 {
		t.Fatalf("RetainSinks: %+v %v", res, err)
	}
	rows := sinkRows(t, s)
	if len(rows) != 1 || rows[0].Sink != "telegram:2" {
		t.Fatalf("rows: %+v", rows)
	}
}

// A sink that keeps its ID but changes its target (fingerprint) loses its
// delivery state, so the old target's message IDs are never used on the
// new one; the same fingerprint, or none stored yet (the first start after
// the upgrade), keeps it; a removed sink's rows and fingerprint go (review
// 1 P2-1, PR #165).
func TestRetainSinksForgetsRetargetedSinks(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops", "home"), obs("b", protocol.SeverityWarn, "B", "ops"))
	deliverAll(t, s, t0.Add(time.Second), "m")
	retain := func(targets ...SinkTarget) RetainResult {
		t.Helper()
		res, err := s.RetainSinks(ctx, targets)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	count := func(sinkID string) int {
		n := 0
		for _, r := range sinkRows(t, s) {
			if r.Sink == sinkID {
				n++
			}
		}
		return n
	}

	// First start: no fingerprints stored yet, everything is kept.
	if res := retain(SinkTarget{"telegram:1", "chat-a"}, SinkTarget{"telegram:2", "home"}); res.Removed != 0 || len(res.Retargeted) != 0 {
		t.Fatalf("first start: %+v", res)
	}
	if count("telegram:1") != 2 || count("telegram:2") != 1 {
		t.Fatalf("first start dropped rows: %+v", sinkRows(t, s))
	}
	// Same fingerprints: kept.
	if res := retain(SinkTarget{"telegram:1", "chat-a"}, SinkTarget{"telegram:2", "home"}); res.Removed != 0 || len(res.Retargeted) != 0 {
		t.Fatalf("same targets: %+v", res)
	}
	if count("telegram:1") != 2 {
		t.Fatalf("same target dropped rows: %+v", sinkRows(t, s))
	}
	// New target under the same ID: its rows go, the other sink's stay.
	res := retain(SinkTarget{"telegram:1", "chat-b"}, SinkTarget{"telegram:2", "home"})
	if res.Removed != 0 || len(res.Retargeted) != 1 || res.Retargeted[0] != (RetargetedSink{ID: "telegram:1", Rows: 2}) {
		t.Fatalf("retargeted: %+v", res)
	}
	if count("telegram:1") != 0 || count("telegram:2") != 1 {
		t.Fatalf("after retarget: %+v", sinkRows(t, s))
	}
	// Reroute opens the open occurrences on the new target afresh.
	if rr, err := s.Reroute(ctx); err != nil || rr.Opened != 2 {
		t.Fatalf("reroute: %+v %v", rr, err)
	}
	for _, r := range sinkRows(t, s) {
		if r.Sink == "telegram:1" && (r.Action != ActionOpen || r.Msg != "") {
			t.Fatalf("not opened afresh: %+v", r)
		}
	}
	// Removed sink: rows and fingerprint go; re-adding it later with
	// another target is a first start for it again.
	if res := retain(SinkTarget{"telegram:1", "chat-b"}); res.Removed != 1 || len(res.Retargeted) != 0 {
		t.Fatalf("removed: %+v", res)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sink_targets WHERE sink_id = 'telegram:2'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("fingerprint of the removed sink: %d %v", n, err)
	}
	if _, err := s.RetainSinks(ctx, []SinkTarget{{ID: "telegram:1"}}); err == nil {
		t.Fatal("an empty fingerprint was accepted")
	}
}

func TestNoRoutesMeansNoSinkRows(t *testing.T) {
	s := openStore(t, "", Options{})
	process(t, s, scope, t0, obs("a", protocol.SeverityCritical, "A", "ops"))
	if rows := sinkRows(t, s); len(rows) != 0 {
		t.Fatalf("rows without a resolver: %+v", rows)
	}
}

func TestClaimSources(t *testing.T) {
	s := openStore(t, "", Options{DisabledSources: []protocol.SourceID{"nas-01/smart"}})
	c, err := s.ClaimSources(ctx, "nas-01", []protocol.SourceID{"nas-01/disk", "nas-01/smart", "nas-01/disk"}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.Claimed, []protocol.SourceID{"nas-01/disk", "nas-01/smart"}) || !slices.Equal(c.Disabled, []protocol.SourceID{"nas-01/smart"}) {
		t.Fatalf("claim: %+v", c)
	}
	if !c.IsDisabled("nas-01/smart") || c.IsDisabled("nas-01/disk") {
		t.Fatal("IsDisabled")
	}
	// Re-claim: nothing new, disabled still reported.
	c, err = s.ClaimSources(ctx, "nas-01", []protocol.SourceID{"nas-01/smart"}, t0)
	if err != nil || len(c.Claimed) != 0 || !c.IsDisabled("nas-01/smart") {
		t.Fatalf("reclaim: %+v %v", c, err)
	}
	// Foreign: whole batch rejected, nothing inserted.
	_, err = s.ClaimSources(ctx, "pi", []protocol.SourceID{"pi/new", "nas-01/disk"}, t0)
	var ce *ClaimError
	if !errors.As(err, &ce) || !errors.Is(err, ErrForeignSource) || ce.Source != "nas-01/disk" || ce.Code() != api.CodeForbiddenSource {
		t.Fatalf("foreign: %v", err)
	}
	// Reserved, also mixed case.
	for _, id := range []protocol.SourceID{"zeroaggro/dms/pi", "ZeroAggro/x"} {
		_, err = s.ClaimSources(ctx, "pi", []protocol.SourceID{"pi/new", id}, t0)
		if !errors.Is(err, ErrReservedSource) || !errors.As(err, &ce) || ce.Code() != api.CodeReservedSource || ce.Source != id {
			t.Fatalf("reserved %q: %v", id, err)
		}
	}
	srcs, _ := s.ListSources(ctx)
	if len(srcs) != 2 {
		t.Fatalf("rejected batches inserted sources: %+v", srcs)
	}
	if srcs[0].ID != "nas-01/disk" || !srcs[0].Enabled || srcs[0].AgentID != "nas-01" || !srcs[0].CreatedAt.Equal(t0) ||
		srcs[1].Enabled || srcs[1].ReceiverOwned {
		t.Fatalf("sources: %+v", srcs)
	}
}

func TestClaimSourcesCap(t *testing.T) {
	s := newStore(t)
	// The DMS source does not count against the cap.
	if err := s.EnsureReceiverSource(ctx, protocol.DeadMansSwitchSourceID("pi"), "pi", t0); err != nil {
		t.Fatal(err)
	}
	var ids []protocol.SourceID
	for i := range protocol.MaxAutoSourcesPerAgent - 1 {
		ids = append(ids, protocol.SourceID(fmt.Sprintf("pi/s%03d", i)))
	}
	if _, err := s.ClaimSources(ctx, "pi", ids, t0); err != nil {
		t.Fatal(err)
	}
	// Disabling one does not free a slot.
	if _, err := s.SetSourceEnabled(ctx, "pi/s000", false); err != nil {
		t.Fatal(err)
	}
	_, err := s.ClaimSources(ctx, "pi", []protocol.SourceID{"pi/x1", "pi/x2"}, t0)
	var ce *ClaimError
	if !errors.Is(err, ErrSourceCap) || !errors.As(err, &ce) || ce.Code() != api.CodeSourceCapExceeded || ce.Bound != 255 || ce.New != 2 {
		t.Fatalf("cap: %v", err)
	}
	srcs, _ := s.ListSources(ctx)
	if len(srcs) != protocol.MaxAutoSourcesPerAgent { // 255 claimed + DMS
		t.Fatalf("cap rejection inserted rows: %d", len(srcs))
	}
	// Exactly at the cap is fine; known IDs never count as new.
	if _, err := s.ClaimSources(ctx, "pi", append(ids[:3:3], "pi/x1"), t0); err != nil {
		t.Fatalf("claim up to the cap: %v", err)
	}
	if _, err := s.ClaimSources(ctx, "pi", []protocol.SourceID{"pi/x2"}, t0); !errors.Is(err, ErrSourceCap) {
		t.Fatalf("over the cap: %v", err)
	}
}

func TestClaimSourcesConcurrentSameID(t *testing.T) {
	s := newStore(t)
	agents := []protocol.AgentID{"nas-01", "pi"}
	errs := make([]error, len(agents))
	var wg sync.WaitGroup
	for round := range 20 {
		id := protocol.SourceID(fmt.Sprintf("shared/%d", round))
		for i, a := range agents {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, errs[i] = s.ClaimSources(ctx, a, []protocol.SourceID{id}, t0)
			}()
		}
		wg.Wait()
		wins := 0
		for _, err := range errs {
			switch {
			case err == nil:
				wins++
			case !errors.Is(err, ErrForeignSource):
				t.Fatalf("unexpected error: %v", err)
			}
		}
		if wins != 1 {
			t.Fatalf("round %d: %d winners", round, wins)
		}
	}
}

func TestReceiverSourceAndEnable(t *testing.T) {
	s := newStore(t)
	dms := protocol.DeadMansSwitchSourceID("nas-01")
	for range 2 { // idempotent
		if err := s.EnsureReceiverSource(ctx, dms, "nas-01", t0); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.EnsureReceiverSource(ctx, dms, "pi", t0); err == nil {
		t.Fatal("receiver source of another agent accepted")
	}
	if err := s.EnsureReceiverSource(ctx, "nas-01/disk", "nas-01", t0); err == nil {
		t.Fatal("non-reserved receiver source accepted")
	}
	srcs, _ := s.ListSources(ctx)
	if len(srcs) != 1 || !srcs[0].ReceiverOwned || !srcs[0].Enabled {
		t.Fatalf("sources: %+v", srcs)
	}
	changed, err := s.SetSourceEnabled(ctx, dms, false)
	if err != nil || !changed {
		t.Fatalf("disable: %v %v", changed, err)
	}
	if changed, _ := s.SetSourceEnabled(ctx, dms, false); changed {
		t.Fatal("no-op disable reported a change")
	}
	if _, err := s.SetSourceEnabled(ctx, "nope", true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown source: %v", err)
	}
}

// fallback_since marks the start of the current run of "fallback"
// heartbeats (issue #127).
func TestHeartbeatFallbackRun(t *testing.T) {
	s := newStore(t)
	hb := protocol.Heartbeat{AgentVersion: "0.1.0", Hostname: "nas", IntervalSec: 60}
	const fb, pri = protocol.ActiveEndpointFallback, protocol.ActiveEndpointPrimary
	m := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Minute) }
	for i, step := range []struct {
		at              time.Time
		ep              protocol.ActiveEndpoint
		kind            BatchKind
		since, lastData time.Time
	}{
		{m(1), fb, HeartbeatOnly, time.Time{}, time.Time{}}, // a mirror stamp starts no run
		{m(2), fb, WithData, m(2), m(2)},                    // data on fallback starts it
		{m(3), fb, HeartbeatOnly, m(2), m(2)},               // a heartbeat keeps it, adds no data
		{m(4), fb, WithData, m(2), m(4)},                    // data extends it
		{m(5), pri, WithData, time.Time{}, time.Time{}},     // primary ends it
		{m(6), fb, WithData, m(6), m(6)},                    // new run
		{m(7), "", HeartbeatOnly, time.Time{}, time.Time{}}, // unstamped ends it
		{m(8), fb, WithData, m(8), m(8)},                    // new run
		{m(20), fb, WithData, m(8), m(20)},                  // silence alone ends nothing
		{m(21), fb, HeartbeatOnly, m(8), m(20)},             // nor does a heartbeat after it
	} {
		hb.ActiveEndpoint = step.ep
		if _, err := s.RecordHeartbeat(ctx, "nas-01", protocol.Version, hb, step.kind, step.at); err != nil {
			t.Fatal(err)
		}
		one, _, _ := s.AgentState(ctx, "nas-01")
		if !one.FallbackSince.Equal(step.since) || !one.FallbackDataAt.Equal(step.lastData) {
			t.Fatalf("step %d (%q, kind %d): run = %s..%s, want %s..%s", i, step.ep, step.kind,
				one.FallbackSince, one.FallbackDataAt, step.since, step.lastData)
		}
	}
	// EndFallbackRun ends the run only if the agent was not seen since.
	if ended, err := s.EndFallbackRun(ctx, "nas-01", m(20)); err != nil || ended {
		t.Fatalf("EndFallbackRun after a newer heartbeat: ended=%v err=%v", ended, err)
	}
	if ended, err := s.EndFallbackRun(ctx, "nas-01", m(21)); err != nil || !ended {
		t.Fatalf("EndFallbackRun: ended=%v err=%v", ended, err)
	}
	if one, _, _ := s.AgentState(ctx, "nas-01"); !one.FallbackSince.IsZero() || !one.FallbackDataAt.IsZero() || !one.LastSeenAt.Equal(m(21)) {
		t.Fatalf("after EndFallbackRun: %+v", one)
	}
	if ended, err := s.EndFallbackRun(ctx, "nas-01", m(21)); err != nil || ended {
		t.Fatalf("EndFallbackRun without a run: ended=%v err=%v", ended, err)
	}
	hb.ActiveEndpoint = fb
	if _, err := s.RecordHeartbeat(ctx, "nas-01", protocol.Version, hb, WithData, m(22)); err != nil {
		t.Fatal(err)
	}
	if one, _, _ := s.AgentState(ctx, "nas-01"); !one.FallbackSince.Equal(m(22)) {
		t.Fatalf("the next failover after EndFallbackRun: run = %s, want a new one at %s", one.FallbackSince, m(22))
	}
	// A first batch with data on "fallback" starts the run too.
	if _, err := s.RecordHeartbeat(ctx, "pi-02", protocol.Version, protocol.Heartbeat{AgentVersion: "0.1.0", Hostname: "pi", IntervalSec: 60,
		ActiveEndpoint: fb}, WithData, t0); err != nil {
		t.Fatal(err)
	}
	if one, _, _ := s.AgentState(ctx, "pi-02"); !one.FallbackSince.Equal(t0) || !one.FallbackDataAt.Equal(t0) {
		t.Fatalf("first fallback batch: run = %s..%s, want %s", one.FallbackSince, one.FallbackDataAt, t0)
	}
}

// A fallback run has one failover_reason (issue #115): a changed reason
// ends the run, and a batch WithData starts the next one, so the cloud check
// measures each reason's grace on its own. The reason is stored as sent,
// also one this release does not know.
func TestHeartbeatFailoverReason(t *testing.T) {
	s := newStore(t)
	hb := protocol.Heartbeat{AgentVersion: "0.1.0", Hostname: "nas", IntervalSec: 60}
	const fb, pri = protocol.ActiveEndpointFallback, protocol.ActiveEndpointPrimary
	const up = protocol.FailoverReasonUpgradeRequired
	m := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Minute) }
	for i, step := range []struct {
		at              time.Time
		ep              protocol.ActiveEndpoint
		reason          protocol.FailoverReason
		kind            BatchKind
		since, lastData time.Time
	}{
		{m(1), fb, "", WithData, m(1), m(1)},                    // an outage run
		{m(2), fb, up, WithData, m(2), m(2)},                    // refused instead: a new run
		{m(3), fb, up, HeartbeatOnly, m(2), m(2)},               // same reason keeps it
		{m(4), fb, up, WithData, m(2), m(4)},                    // and data extends it
		{m(5), fb, "", HeartbeatOnly, time.Time{}, time.Time{}}, // a changed reason ends it
		{m(6), fb, "", WithData, m(6), m(6)},                    // the outage run starts afresh
		{m(7), fb, "maintenance_2027", WithData, m(7), m(7)},    // an unknown reason is a reason
		{m(8), pri, "", HeartbeatOnly, time.Time{}, time.Time{}},
	} {
		hb.ActiveEndpoint, hb.FailoverReason = step.ep, step.reason
		if _, err := s.RecordHeartbeat(ctx, "nas-01", protocol.Version, hb, step.kind, step.at); err != nil {
			t.Fatal(err)
		}
		one, _, _ := s.AgentState(ctx, "nas-01")
		if one.FailoverReason != step.reason {
			t.Fatalf("step %d: reason = %q, want %q", i, one.FailoverReason, step.reason)
		}
		if !one.FallbackSince.Equal(step.since) || !one.FallbackDataAt.Equal(step.lastData) {
			t.Fatalf("step %d (%q/%q, kind %d): run = %s..%s, want %s..%s", i, step.ep, step.reason, step.kind,
				one.FallbackSince, one.FallbackDataAt, step.since, step.lastData)
		}
	}
}

func TestHeartbeatsAndNodes(t *testing.T) {
	s := newStore(t)
	hb := protocol.Heartbeat{AgentVersion: "0.1.0", Hostname: "nas", OS: "linux", Arch: "amd64", IntervalSec: 60}
	if _, err := s.RecordHeartbeat(ctx, "nas-01", protocol.Version, hb, HeartbeatOnly, t0); err != nil {
		t.Fatal(err)
	}
	hb.AgentVersion = "0.2.0"
	if _, err := s.RecordHeartbeat(ctx, "nas-01", protocol.Version, hb, HeartbeatOnly, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordHeartbeat(ctx, "nas-01", protocol.Version, protocol.Heartbeat{}, HeartbeatOnly, t0); err == nil {
		t.Fatal("invalid heartbeat accepted")
	}
	states, _ := s.ListAgentStates(ctx)
	if len(states) != 1 || states[0].AgentVersion != "0.2.0" || !states[0].FirstSeenAt.Equal(t0) || !states[0].LastSeenAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("states: %+v", states)
	}
	if one, ok, err := s.AgentState(ctx, "nas-01"); err != nil || !ok || one != states[0] {
		t.Fatalf("AgentState = %+v %v %v, want %+v", one, ok, err, states[0])
	}
	if _, ok, err := s.AgentState(ctx, "pi-02"); err != nil || ok {
		t.Fatalf("AgentState of an unseen agent: ok=%v err=%v", ok, err)
	}
	// The failover fields follow the latest heartbeat, including back to
	// unset (issue #62).
	hb.ActiveEndpoint, hb.RecoveryProbeSec = protocol.ActiveEndpointFallback, 90
	if _, err := s.RecordHeartbeat(ctx, "nas-01", protocol.Version, hb, HeartbeatOnly, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if one, _, _ := s.AgentState(ctx, "nas-01"); one.ActiveEndpoint != protocol.ActiveEndpointFallback || one.RecoveryProbeSec != 90 {
		t.Fatalf("failover fields not stored: %+v", one)
	}
	hb.ActiveEndpoint, hb.RecoveryProbeSec = "", 0
	if _, err := s.RecordHeartbeat(ctx, "nas-01", protocol.Version, hb, HeartbeatOnly, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if one, _, _ := s.AgentState(ctx, "nas-01"); one.ActiveEndpoint != "" || one.RecoveryProbeSec != 0 || one != states[0] {
		t.Fatalf("failover fields not cleared: %+v, want %+v", one, states[0])
	}

	s.EnsureReceiverSource(ctx, protocol.DeadMansSwitchSourceID("nas-01"), "nas-01", t0)
	s.ClaimSources(ctx, "nas-01", []protocol.SourceID{"nas-01/disk", "nas-01/host"}, t0)
	process(t, s, reconciler.Scope{Project: project, Source: "nas-01/disk"}, t0, obs("a", protocol.SeverityWarn, "A"), obs("b", protocol.SeverityInfo, "B"))
	process(t, s, reconciler.Scope{Project: project, Source: protocol.DeadMansSwitchSourceID("nas-01")}, t0, obs("heartbeat", protocol.SeverityCritical, "missed"))
	insertMetrics(t, s, []protocol.MetricSample{
		{Time: t0, SourceID: "nas-01/host", MetricName: "cpu_usage_percent", Value: 10},
		{Time: t0.Add(time.Minute), SourceID: "nas-01/host", MetricName: "cpu_usage_percent", Value: 20},
		{Time: t0, SourceID: "nas-01/disk", MetricName: "disk_used_percent", Value: 70},
	})

	now := t0.Add(2 * time.Minute) // 60s since the last heartbeat
	nodes, err := s.Nodes(ctx, []NodeAgent{{ID: "pi", Name: "Pi"}, {ID: "nas-01", Name: "NAS"}}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 2 || nodes[0].ID != "nas-01" || nodes[1].ID != "pi" {
		t.Fatalf("nodes order: %+v", nodes)
	}
	nas, pi := nodes[0], nodes[1]
	if nas.Status != api.NodeOK || nas.Name != "NAS" || nas.AgentVersion != "0.2.0" || *nas.IntervalSec != 60 ||
		!nas.NextDueAt.Equal(t0.Add(2*time.Minute)) || nas.OpenIssues != 3 || *nas.WorstSeverity != protocol.SeverityCritical || nas.ProjectID != project {
		t.Fatalf("nas: %+v", nas)
	}
	if !slices.Equal(nas.Sources, []protocol.SourceID{"nas-01/disk", "nas-01/host", "zeroaggro/dms/nas-01"}) {
		t.Fatalf("nas sources: %v", nas.Sources)
	}
	if len(nas.Latest) != 2 || nas.Latest[1].Value != 20 || !nas.Latest[1].Time.Equal(t0.Add(time.Minute)) || nas.Latest[0].MetricName != "disk_used_percent" {
		t.Fatalf("nas latest: %+v", nas.Latest)
	}
	if pi.Status != api.NodeNeverSeen || pi.LastSeenAt != nil || pi.IntervalSec != nil || pi.WorstSeverity != nil || pi.Sources == nil || pi.Latest == nil {
		t.Fatalf("pi: %+v", pi)
	}
	// Status follows the clock.
	nodes, _ = s.Nodes(ctx, []NodeAgent{{ID: "nas-01"}}, t0.Add(5*time.Minute))
	if nodes[0].Status != api.NodeMissing {
		t.Fatalf("status at +4m: %q", nodes[0].Status)
	}
	if nodes, _ := s.Nodes(ctx, nil, now); nodes == nil || len(nodes) != 0 {
		t.Fatal("no agents must give an empty, non-nil slice")
	}
}

func TestMetricsDedupTimezoneAndBucketing(t *testing.T) {
	s := newStore(t)
	cet := time.FixedZone("CET", 3600)
	base := time.Date(2026, 12, 11, 13, 0, 30, 0, time.UTC)
	samples := []protocol.MetricSample{
		{Time: base, SourceID: "a", MetricName: "cpu_usage_percent", Value: 10},
		{Time: base.Add(10 * time.Second), SourceID: "a", MetricName: "cpu_usage_percent", Value: 20},
		// Same instant in another zone: a duplicate, ignored.
		{Time: base.In(cet), SourceID: "a", MetricName: "cpu_usage_percent", Value: 999},
		// Bucket 2 (bucket 1 has a gap).
		{Time: base.Add(65 * time.Second), SourceID: "a", MetricName: "cpu_usage_percent", Value: 40},
		{Time: base.Add(5 * time.Second), SourceID: "a", MetricName: "load1", Value: 1},
		{Time: base, SourceID: "b", MetricName: "mem_used_bytes", Value: 5},
		// Outside the window.
		{Time: base.Add(-time.Second), SourceID: "a", MetricName: "cpu_usage_percent", Value: 1000},
		{Time: base.Add(3 * 30 * time.Second), SourceID: "a", MetricName: "cpu_usage_percent", Value: 1000},
	}
	insertMetrics(t, s, samples)
	insertMetrics(t, s, samples) // replay
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM metrics`).Scan(&n)
	if n != len(samples)-1 {
		t.Fatalf("stored %d samples, want %d", n, len(samples)-1)
	}
	series, err := s.MetricSeries(ctx, []protocol.SourceID{"a"}, base, 30*time.Second, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(series) != 2 || series[0].MetricName != "cpu_usage_percent" || series[0].Unit != "percent" || series[1].MetricName != "load1" || series[1].Unit != "" {
		t.Fatalf("series: %+v", series)
	}
	v := series[0].Values
	if len(v) != 3 || v[0] == nil || *v[0] != 15 || v[1] != nil || v[2] == nil || *v[2] != 40 {
		t.Fatalf("cpu buckets: %v", fmtVals(v))
	}
	if all, _ := s.MetricSeries(ctx, nil, base, 30*time.Second, 3); len(all) != 3 {
		t.Fatalf("nil sources must cover all: %+v", all)
	}
	if none, _ := s.MetricSeries(ctx, []protocol.SourceID{}, base, 30*time.Second, 3); none == nil || len(none) != 0 {
		t.Fatalf("empty sources must give an empty slice: %+v", none)
	}
	if _, err := s.MetricSeries(ctx, nil, base, 0, 3); err == nil {
		t.Fatal("zero step accepted")
	}
	latest, _ := s.LatestMetrics(ctx, []protocol.SourceID{"a"})
	if len(latest) != 2 || latest[0].Value != 1000 || latest[0].Time.Location() != time.UTC {
		t.Fatalf("latest: %+v", latest)
	}
}

func TestNodeMetrics(t *testing.T) {
	s := newStore(t)
	s.ClaimSources(ctx, "nas-01", []protocol.SourceID{"nas-01/host"}, t0)
	s.ClaimSources(ctx, "pi", []protocol.SourceID{"pi/host"}, t0)
	now := time.Date(2026, 12, 11, 14, 0, 47, 0, time.UTC)
	insertMetrics(t, s, []protocol.MetricSample{
		{Time: now.Add(-time.Second), SourceID: "nas-01/host", MetricName: "cpu_usage_percent", Value: 50},
		{Time: now.Add(-time.Second), SourceID: "pi/host", MetricName: "cpu_usage_percent", Value: 7},
	})
	resp, err := s.NodeMetrics(ctx, "nas-01", api.WindowQuery{Range: api.Range1h}, now)
	if err != nil {
		t.Fatal(err)
	}
	if resp.NodeID != "nas-01" || resp.StepSec != 30 || resp.Range != api.Range1h || len(resp.Series) != 1 || len(resp.Series[0].Values) != 120 {
		t.Fatalf("resp: %+v", resp)
	}
	if last := resp.Series[0].Values[119]; last == nil || *last != 50 {
		t.Fatalf("last bucket: %v", fmtVals(resp.Series[0].Values[118:]))
	}
	empty, _ := s.NodeMetrics(ctx, "ghost", api.WindowQuery{Range: api.Range6h}, now)
	if empty.Series == nil || len(empty.Series) != 0 || empty.StepSec != 180 {
		t.Fatalf("unknown agent: %+v", empty)
	}

	// An explicit window: raw samples, its own bucket width, To exclusive.
	from := now.Truncate(time.Hour).Add(-time.Hour)
	win, err := s.NodeMetrics(ctx, "nas-01", api.WindowQuery{From: from, To: now}, now)
	if err != nil {
		t.Fatal(err)
	}
	if win.Range != "" || win.Resolution != api.ResolutionRaw || win.StepSec != 30 || win.BucketSec != 30 || !win.StartAt.Equal(from) ||
		len(win.Series) != 1 || len(win.Series[0].Values) != 122 || win.Series[0].Values[121] == nil || *win.Series[0].Values[121] != 50 {
		t.Fatalf("window: %+v", win)
	}
	if past, err := s.NodeMetrics(ctx, "nas-01", api.WindowQuery{From: from, To: from.Add(30 * time.Minute)}, now); err != nil || len(past.Series) != 0 {
		t.Fatalf("window before the samples: %+v, %v", past, err)
	}
	if coarse, err := s.NodeMetrics(ctx, "nas-01", api.WindowQuery{From: from, To: now, MinTier: api.Resolution1h}, now); err != nil ||
		coarse.StepSec != 3600 || coarse.Resolution != api.ResolutionRaw || len(coarse.Series) != 1 || len(coarse.Series[0].Values) != 2 {
		t.Fatalf("window in 1h buckets: %+v, %v", coarse, err)
	}
}

func fmtVals(v []*float64) string {
	var parts []string
	for _, p := range v {
		if p == nil {
			parts = append(parts, "null")
		} else {
			parts = append(parts, fmt.Sprint(*p))
		}
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func TestListIssuesAndHomepage(t *testing.T) {
	s := newStore(t)
	other := reconciler.Scope{Project: project, Source: "pi/cpu"}
	process(t, s, scope, t0, obs("w", protocol.SeverityWarn, "W"), obs("c", protocol.SeverityCritical, "C"))
	process(t, s, other, t0.Add(time.Second), obs("c2", protocol.SeverityCritical, "C2"), obs("gone1", protocol.SeverityInfo, "G1"), obs("gone2", protocol.SeverityInfo, "G2"))
	process(t, s, other, t0.Add(time.Minute), obs("c2", protocol.SeverityCritical, "C2"), obs("gone2", protocol.SeverityInfo, "G2"))
	process(t, s, other, t0.Add(2*time.Minute), obs("c2", protocol.SeverityCritical, "C2"))

	ids := func(is []protocol.Issue) []string {
		var out []string
		for _, i := range is {
			out = append(out, string(i.StableKey))
		}
		return out
	}
	all, err := s.ListIssues(ctx, api.IssueQuery{ResolvedLimit: 100}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(all); !slices.Equal(got, []string{"c", "c2", "w", "gone2", "gone1"}) {
		t.Fatalf("order: %v", got)
	}
	if got := ids(must(s.ListIssues(ctx, api.IssueQuery{Status: protocol.StatusOpen, ResolvedLimit: 100}, time.Time{}))); !slices.Equal(got, []string{"c", "c2", "w"}) {
		t.Fatalf("open: %v", got)
	}
	if got := ids(must(s.ListIssues(ctx, api.IssueQuery{Status: protocol.StatusResolved, ResolvedLimit: 1}, time.Time{}))); !slices.Equal(got, []string{"gone2"}) {
		t.Fatalf("resolved limit: %v", got)
	}
	// Retention window: only resolutions at or after the cutoff.
	if got := ids(must(s.ListIssues(ctx, api.IssueQuery{Status: protocol.StatusResolved, ResolvedLimit: 100}, t0.Add(90*time.Second)))); !slices.Equal(got, []string{"gone2"}) {
		t.Fatalf("resolved since: %v", got)
	}
	if got := must(s.ListIssues(ctx, api.IssueQuery{Status: protocol.StatusResolved, ResolvedLimit: 0}, time.Time{})); got == nil || len(got) != 0 {
		t.Fatalf("limit 0 must give an empty slice: %v", got)
	}

	h, err := s.Homepage(ctx, 2, t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if h.Status != api.HomepageAggro || h.Open != 3 || h.Critical != 2 || h.Warn != 1 || h.Info != 0 || len(h.Top) != 2 || h.Top[0].ID != "home:nas-01/disk:c" {
		t.Fatalf("homepage: %+v", h)
	}
	empty := newStore(t)
	h, _ = empty.Homepage(ctx, 5, t0)
	if h.Status != api.HomepageZeroAggro || h.Top == nil {
		t.Fatalf("empty homepage: %+v", h)
	}
	if got, _ := empty.ListIssues(ctx, api.IssueQuery{ResolvedLimit: 5}, time.Time{}); got == nil {
		t.Fatal("nil issues slice")
	}
	if srcs, _ := empty.ListSources(ctx); srcs == nil {
		t.Fatal("nil sources slice")
	}
	if st, _ := empty.ListAgentStates(ctx); st == nil {
		t.Fatal("nil agents slice")
	}
}

// insertMetrics stores samples with no lower time bound, at a now no
// earlier than the newest sample, and fails on any drop.
func insertMetrics(t *testing.T, s *Store, samples []protocol.MetricSample) {
	t.Helper()
	var now time.Time
	for _, m := range samples {
		if m.Time.After(now) {
			now = m.Time
		}
	}
	res, err := s.InsertMetrics(ctx, samples, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.Dropped != 0 || res.Accepted != len(samples) {
		t.Fatalf("insert metrics: %+v", res)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestPruneKeepsRowsWithSinkState(t *testing.T) {
	s := newStore(t)
	// "a" was delivered and its resolve is still pending; "b" was never
	// delivered (row deleted on resolve); "c" is still open.
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"), obs("b", protocol.SeverityWarn, "B", "ops"), obs("c", protocol.SeverityWarn, "C", "ops"))
	ds, _ := s.PendingDeliveries(ctx, scope, t0)
	for _, d := range ds {
		if d.Issue.StableKey == "a" {
			commitAt(t, s, d.Key, "m-a", t0)
		}
	}
	process(t, s, scope, t0.Add(time.Minute), obs("c", protocol.SeverityWarn, "C", "ops"))

	var samples []protocol.MetricSample
	for i := range 12001 {
		samples = append(samples, protocol.MetricSample{Time: t0.Add(time.Duration(i) * time.Second), SourceID: "x", MetricName: "m", Value: 1})
	}
	insertMetrics(t, s, samples)
	res, err := s.Prune(ctx, fixedClock(t0.Add(12000*time.Second)), t0.Add(time.Hour), t0.Add(12000*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if res.Issues != 1 || res.Metrics != 12000 {
		t.Fatalf("prune: %+v", res)
	}
	var keys []string
	for _, is := range allOccurrences(t, s) {
		keys = append(keys, string(is.StableKey))
	}
	if !slices.Equal(keys, []string{"a", "c"}) {
		t.Fatalf("remaining: %v", keys)
	}
	// Once a's resolve is delivered, it can be pruned.
	ds, _ = s.PendingDeliveries(ctx, scope, t0.Add(time.Hour))
	for _, d := range ds {
		if d.Issue.StableKey == "a" {
			commitAt(t, s, d.Key, "", t0.Add(time.Hour))
		}
	}
	if res, _ := s.Prune(ctx, fixedClock(t0.Add(12000*time.Second)), t0.Add(time.Hour), t0); res.Issues != 1 {
		t.Fatalf("second prune: %+v", res)
	}
	// Deleting an issue cascades to its sink rows (FK enforced).
	if _, err := s.db.Exec(`DELETE FROM issues`); err != nil {
		t.Fatal(err)
	}
	if rows := sinkRows(t, s); len(rows) != 0 {
		t.Fatalf("cascade: %+v", rows)
	}
}

func TestReadyNeedsEveryEmbeddedMigration(t *testing.T) {
	s := newStore(t)
	if err := s.Ready(ctx); err != nil {
		t.Fatalf("Ready on a migrated store: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, "INSERT INTO schema_migrations (version, applied_at) VALUES ('9999_newer_release', 'x')"); err != nil {
		t.Fatal(err)
	}
	if err := s.Ready(ctx); err != nil {
		t.Errorf("a migration of a newer release made the store unready: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, "DELETE FROM schema_migrations WHERE version = '0001_init'"); err != nil {
		t.Fatal(err)
	}
	if err := s.Ready(ctx); err == nil {
		t.Error("Ready with a missing migration succeeded")
	}
}
