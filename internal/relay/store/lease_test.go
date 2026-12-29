package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

// claim leases the delivery of key at now and fails if there is none.
func claim(t *testing.T, s *Store, key DeliveryKey, now time.Time) DeliveryLease {
	t.Helper()
	l, ok, err := s.ClaimDelivery(ctx, key, now)
	if err != nil || !ok {
		t.Fatalf("claim %+v at %v: ok %v, err %v", key, now.Sub(t0), ok, err)
	}
	return l
}

// commitAt claims key at now and commits msg.
func commitAt(t *testing.T, s *Store, key DeliveryKey, msg sink.MessageID, now time.Time) CommitResult {
	t.Helper()
	res, err := s.CommitDelivery(ctx, claim(t, s, key, now), msg, now)
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	return res
}

// failAt claims key at now and records a failure that retries at next.
func failAt(t *testing.T, s *Store, key DeliveryKey, now, next time.Time, errMsg string) {
	t.Helper()
	if err := s.FailDelivery(ctx, claim(t, s, key, now), "", t0, next, errMsg); err != nil {
		t.Fatalf("fail: %v", err)
	}
}

// refreshTo claims a refresh of key and commits newID at now.
func refreshTo(t *testing.T, s *Store, key DeliveryKey, newID sink.MessageID, now time.Time) RefreshResult {
	t.Helper()
	l, ok, err := s.ClaimRefresh(ctx, key)
	if err != nil || !ok {
		t.Fatalf("claim refresh %+v: ok %v, err %v", key, ok, err)
	}
	res, err := s.CommitRefresh(ctx, l, newID, now)
	if err != nil {
		t.Fatalf("commit refresh: %v", err)
	}
	return res
}

// onlyPending returns the single pending delivery of scope at now.
func onlyPending(t *testing.T, s *Store, now time.Time) Delivery {
	t.Helper()
	ds, err := s.PendingDeliveries(ctx, scope, now)
	if err != nil || len(ds) != 1 {
		t.Fatalf("want one pending delivery: %+v %v", ds, err)
	}
	return ds[0]
}

func postedAt(t *testing.T, s *Store, key DeliveryKey) *string {
	t.Helper()
	var p *string
	if err := s.db.QueryRow(`SELECT posted_at FROM sink_messages WHERE sink_id = ? AND issue_id = ? AND first_seen_at = ?`,
		key.SinkID, key.IssueID, fmtTime(key.FirstSeenAt)).Scan(&p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCommitWithUnchangedRevisionClearsThePendingAction(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"))
	d := onlyPending(t, s, t0)
	l := claim(t, s, d.Key, t0)
	if l.Action != ActionOpen || l.MessageID != "" || l.Scope != scope || l.Issue.Title != "A" {
		t.Fatalf("lease: %+v", l)
	}
	res, err := s.CommitDelivery(ctx, l, "m1", t0.Add(time.Second))
	if err != nil || res.Pending {
		t.Fatalf("commit: %+v %v", res, err)
	}
	if r := rowFor(t, s, "telegram:1"); r.Msg != "m1" || r.Action != ActionNone || r.Attempts != 0 {
		t.Fatalf("row: %+v", r)
	}
	if p := postedAt(t, s, d.Key); p == nil || *p != fmtTime(t0.Add(time.Second)) {
		t.Fatalf("posted_at %v", p)
	}
	// A resolve with an unchanged row deletes it.
	process(t, s, scope, t0.Add(time.Minute))
	if res := commitAt(t, s, d.Key, "", t0.Add(2*time.Minute)); res.Pending {
		t.Fatalf("resolve commit: %+v", res)
	}
	if rows := sinkRows(t, s); len(rows) != 0 {
		t.Fatalf("rows after the resolve: %+v", rows)
	}
}

// Merge row 1: an Open was in flight while the issue changed. The posted
// message is kept and the newer content is owed as an update, loud only
// if the escalation was not already announced by the leased Open.
func TestCommitMergesNewerContentIntoAnUpdate(t *testing.T) {
	for _, tc := range []struct {
		name       string
		first, now protocol.Severity
		wantNotify bool
	}{
		{"edit", protocol.SeverityWarn, protocol.SeverityWarn, false},
		{"escalation", protocol.SeverityWarn, protocol.SeverityCritical, true},
		{"critical edit", protocol.SeverityCritical, protocol.SeverityCritical, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(t)
			process(t, s, scope, t0, obs("a", tc.first, "A", "ops"))
			l := claim(t, s, onlyPending(t, s, t0).Key, t0)
			process(t, s, scope, t0.Add(time.Second), obs("a", tc.now, "A2", "ops"))
			res, err := s.CommitDelivery(ctx, l, "m1", t0.Add(2*time.Second))
			if err != nil || !res.Pending {
				t.Fatalf("commit: %+v %v", res, err)
			}
			r := rowFor(t, s, "telegram:1")
			if r.Msg != "m1" || r.Action != ActionUpdate || r.Notify != tc.wantNotify || r.Attempts != 0 || r.NextAttempt.Valid {
				t.Fatalf("row: %+v, want update of m1 notify %v", r, tc.wantNotify)
			}
			if d := onlyPending(t, s, t0.Add(2*time.Second)); d.Issue.Title != "A2" || d.MessageID != "m1" {
				t.Fatalf("the update does not carry the newer content: %+v", d)
			}
		})
	}
}

// Merge row 2 and the retire rule: an Open was in flight when the issue
// resolved. The row is kept as a pending resolve, and the message that
// landed is stored so that it gets deleted.
func TestCommitKeepsResolveForAMessageThatLandsLate(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"))
	l := claim(t, s, onlyPending(t, s, t0).Key, t0)
	process(t, s, scope, t0.Add(time.Second))
	if r := rowFor(t, s, "telegram:1"); r.Action != ActionResolve || r.Msg != "" {
		t.Fatalf("a retire while leased must keep the row as a resolve: %+v", r)
	}
	if ds, _ := s.PendingDeliveries(ctx, scope, t0.Add(time.Second)); len(ds) != 1 {
		t.Fatalf("pending: %+v", ds)
	}
	if _, ok, _ := s.ClaimDelivery(ctx, l.Key, t0.Add(time.Second)); ok {
		t.Fatal("a leased row was claimed twice")
	}
	res, err := s.CommitDelivery(ctx, l, "m1", t0.Add(2*time.Second))
	if err != nil || !res.Pending {
		t.Fatalf("commit: %+v %v", res, err)
	}
	if r := rowFor(t, s, "telegram:1"); r.Action != ActionResolve || r.Msg != "m1" || r.Notify {
		t.Fatalf("row: %+v, want a pending resolve of m1", r)
	}
	d := onlyPending(t, s, t0.Add(2*time.Second))
	if d.Action != ActionResolve || d.MessageID != "m1" {
		t.Fatalf("pending: %+v", d)
	}
	commitAt(t, s, d.Key, "", t0.Add(3*time.Second))
	if rows := sinkRows(t, s); len(rows) != 0 {
		t.Fatalf("rows: %+v", rows)
	}

	// Without a message (nothing landed) the row is deleted at commit.
	process(t, s, scope, t0.Add(time.Minute), obs("b", protocol.SeverityWarn, "B", "ops"))
	l = claim(t, s, onlyPending(t, s, t0.Add(time.Minute)).Key, t0.Add(time.Minute))
	process(t, s, scope, t0.Add(2*time.Minute))
	if res, err := s.CommitDelivery(ctx, l, "", t0.Add(2*time.Minute)); err != nil || res.Pending {
		t.Fatalf("commit: %+v %v", res, err)
	}
	if rows := sinkRows(t, s); len(rows) != 0 {
		t.Fatalf("rows: %+v", rows)
	}
}

// unroute delivers "a" on ops as m1, then moves it to home: the ops row
// owes a resolve. It returns that row's key.
func unroute(t *testing.T, s *Store, sev protocol.Severity) DeliveryKey {
	t.Helper()
	process(t, s, scope, t0, obs("a", sev, "A", "ops"))
	deliverAll(t, s, t0.Add(time.Second), "m1")
	process(t, s, scope, t0.Add(time.Minute), obs("a", sev, "A", "home"))
	for _, d := range mustPending(t, s, t0.Add(time.Minute)) {
		if d.Key.SinkID == "telegram:1" {
			if d.Action != ActionResolve || d.MessageID != "m1" {
				t.Fatalf("setup: %+v", d)
			}
			return d.Key
		}
	}
	t.Fatal("setup: no resolve on telegram:1")
	return DeliveryKey{}
}

func mustPending(t *testing.T, s *Store, now time.Time) []Delivery {
	t.Helper()
	ds, err := s.PendingDeliveries(ctx, scope, now)
	if err != nil {
		t.Fatal(err)
	}
	return ds
}

// Merge row 3: a resolve was in flight and the row was asked to resolve
// again: the message is gone, so the row is deleted.
func TestCommitOfResolveDeletesARowResolvedAgain(t *testing.T) {
	s := newStore(t)
	key := unroute(t, s, protocol.SeverityWarn)
	l := claim(t, s, key, t0.Add(time.Minute))
	process(t, s, scope, t0.Add(2*time.Minute)) // the issue resolves: retire bumps the resolve
	if res, err := s.CommitDelivery(ctx, l, "", t0.Add(3*time.Minute)); err != nil || res.Pending {
		t.Fatalf("commit: %+v %v", res, err)
	}
	if rows := sinkRows(t, s); len(rows) != 0 {
		t.Fatalf("rows: %+v", rows)
	}
}

// Merge row 4: a resolve was in flight when the sink was routed again. The
// message is gone, so the issue is posted anew (loud iff critical).
func TestCommitOfResolveReopensAReroutedRow(t *testing.T) {
	for _, sev := range []protocol.Severity{protocol.SeverityWarn, protocol.SeverityCritical} {
		t.Run(string(sev), func(t *testing.T) {
			s := newStore(t)
			key := unroute(t, s, sev)
			l := claim(t, s, key, t0.Add(time.Minute))
			process(t, s, scope, t0.Add(2*time.Minute), obs("a", sev, "A", "ops")) // routed back
			res, err := s.CommitDelivery(ctx, l, "", t0.Add(3*time.Minute))
			if err != nil || !res.Pending {
				t.Fatalf("commit: %+v %v", res, err)
			}
			r := rowFor(t, s, "telegram:1")
			if r.Action != ActionOpen || r.Msg != "" || r.Notify != (sev == protocol.SeverityCritical) {
				t.Fatalf("row: %+v", r)
			}
			if p := postedAt(t, s, key); p != nil {
				t.Fatalf("posted_at kept without a message: %s", *p)
			}
		})
	}
}

// Merge row 5: an Open failed while the issue resolved; with no message
// to remove the row is deleted. A release (shutdown) does the same.
func TestFailOrReleaseDeletesAResolveWithoutMessage(t *testing.T) {
	for _, end := range []string{"fail", "release"} {
		t.Run(end, func(t *testing.T) {
			s := newStore(t)
			process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"))
			l := claim(t, s, onlyPending(t, s, t0).Key, t0)
			process(t, s, scope, t0.Add(time.Second))
			var err error
			if end == "fail" {
				err = s.FailDelivery(ctx, l, "", t0, t0.Add(time.Hour), "telegram down")
			} else {
				err = s.ReleaseDelivery(ctx, l, "", t0)
			}
			if err != nil {
				t.Fatal(err)
			}
			if rows := sinkRows(t, s); len(rows) != 0 {
				t.Fatalf("rows: %+v", rows)
			}
		})
	}
}

func TestReleaseLeavesTheRowPendingWithoutAnAttempt(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"))
	d := onlyPending(t, s, t0)
	if err := s.ReleaseDelivery(ctx, claim(t, s, d.Key, t0), "", t0); err != nil {
		t.Fatal(err)
	}
	if r := rowFor(t, s, "telegram:1"); r.Action != ActionOpen || r.Attempts != 0 || r.NextAttempt.Valid {
		t.Fatalf("row: %+v", r)
	}
	claim(t, s, d.Key, t0) // claimable again at once
}

func TestFailWhileChangedKeepsTheNewerPendingAction(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"))
	l := claim(t, s, onlyPending(t, s, t0).Key, t0)
	process(t, s, scope, t0.Add(time.Second), obs("a", protocol.SeverityCritical, "A2", "ops"))
	if err := s.FailDelivery(ctx, l, "", t0, t0.Add(time.Hour), "telegram down"); err != nil {
		t.Fatal(err)
	}
	r := rowFor(t, s, "telegram:1")
	if r.Action != ActionOpen || !r.Notify || r.Attempts != 1 || r.NextAttempt.String != fmtTime(t0.Add(time.Hour)) {
		t.Fatalf("row: %+v", r)
	}
}

func TestInvalidAndStaleLeases(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"))
	d := onlyPending(t, s, t0)
	for name, err := range map[string]error{
		"commit":          func() error { _, err := s.CommitDelivery(ctx, DeliveryLease{Delivery: d}, "m1", t0); return err }(),
		"fail":            s.FailDelivery(ctx, DeliveryLease{Delivery: d}, "", t0, t0, "x"),
		"release":         s.ReleaseDelivery(ctx, DeliveryLease{Delivery: d}, "", t0),
		"refresh":         func() error { _, err := s.CommitRefresh(ctx, RefreshLease{}, "m1", t0); return err }(),
		"release refresh": s.ReleaseRefresh(RefreshLease{}),
	} {
		if !errors.Is(err, ErrInvalidLease) {
			t.Errorf("%s with a lease never granted: %v", name, err)
		}
	}

	l := claim(t, s, d.Key, t0)
	// A lease of another store on the same row is not this store's lease.
	other := openStore(t, filepath.Join(t.TempDir(), "other.db"), Options{Routes: routeByTag})
	process(t, other, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"))
	foreign := claim(t, other, d.Key, t0)
	if _, err := s.CommitDelivery(ctx, foreign, "m9", t0); !errors.Is(err, ErrInvalidLease) {
		t.Fatalf("foreign lease: %v", err)
	}
	if _, err := s.CommitDelivery(ctx, l, "m1", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CommitDelivery(ctx, l, "m2", t0); !errors.Is(err, ErrInvalidLease) {
		t.Fatalf("second commit of one lease: %v", err)
	}
	if err := s.FailDelivery(ctx, l, "", t0, t0, "x"); !errors.Is(err, ErrInvalidLease) {
		t.Fatalf("fail after commit: %v", err)
	}
	if r := rowFor(t, s, "telegram:1"); r.Msg != "m1" || r.Action != ActionNone {
		t.Fatalf("a stale lease changed the row: %+v", r)
	}
	// A delivery lease is not a refresh lease of the same row.
	process(t, s, scope, t0.Add(time.Minute), obs("a", protocol.SeverityWarn, "A2", "ops"))
	l = claim(t, s, d.Key, t0.Add(time.Minute))
	if err := s.ReleaseRefresh(RefreshLease{RefreshCandidate: RefreshCandidate{Key: d.Key}, lease: l.lease}); !errors.Is(err, ErrInvalidLease) {
		t.Fatalf("delivery lease used as a refresh lease: %v", err)
	}
}

func TestDeliveryAndRefreshLeasesExcludeEachOther(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"))
	deliverAll(t, s, t0.Add(time.Second), "m1")
	// A pending update with a live message: both a delivery and a
	// rotation candidate.
	process(t, s, scope, t0.Add(time.Minute), obs("a", protocol.SeverityWarn, "A2", "ops"))
	key := onlyPending(t, s, t0.Add(time.Minute)).Key

	dl := claim(t, s, key, t0.Add(time.Minute))
	if _, ok, err := s.ClaimRefresh(ctx, key); ok || err != nil {
		t.Fatalf("refresh claimed a row under delivery: %v %v", ok, err)
	}
	if err := s.ReleaseDelivery(ctx, dl, "", t0); err != nil {
		t.Fatal(err)
	}
	rl, ok, err := s.ClaimRefresh(ctx, key)
	if err != nil || !ok || rl.MessageID != "m1" || rl.Issue.Title != "A2" || rl.Scope != scope {
		t.Fatalf("refresh claim: %+v %v %v", rl, ok, err)
	}
	if _, ok, err := s.ClaimDelivery(ctx, key, t0.Add(time.Minute)); ok || err != nil {
		t.Fatalf("delivery claimed a row under refresh: %v %v", ok, err)
	}
	res, err := s.CommitRefresh(ctx, rl, "m2", t0.Add(44*time.Hour))
	if err != nil || !res.Swapped || !res.Pending {
		t.Fatalf("commit refresh: %+v %v (the update is due, so Pending)", res, err)
	}
	if dl := claim(t, s, key, t0.Add(44*time.Hour)); dl.Action != ActionUpdate || dl.MessageID != "m2" {
		t.Fatalf("the update after the rotation: %+v", dl)
	}
}

// A lease covers the whole (sink, issue): a newer occurrence's open is not
// claimed while the older occurrence's resolve is in flight.
func TestLeaseHoldsBackNewerOccurrence(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"))
	deliverAll(t, s, t0.Add(time.Second), "m1")
	process(t, s, scope, t0.Add(time.Minute))                                                // resolve pending
	process(t, s, scope, t0.Add(2*time.Minute), obs("a", protocol.SeverityWarn, "A", "ops")) // reopen
	ds := mustPending(t, s, t0.Add(2*time.Minute))
	if len(ds) != 2 || ds[0].Action != ActionResolve || ds[1].Action != ActionOpen {
		t.Fatalf("setup: %+v", ds)
	}
	old := claim(t, s, ds[0].Key, t0.Add(2*time.Minute))
	if _, ok, _ := s.ClaimDelivery(ctx, ds[1].Key, t0.Add(2*time.Minute)); ok {
		t.Fatal("the newer occurrence was claimed while the older one's resolve is in flight")
	}
	if _, err := s.CommitDelivery(ctx, old, "", t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	claim(t, s, ds[1].Key, t0.Add(2*time.Minute))
}

func TestClaimDeliveryRechecksTheRow(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"))
	d := onlyPending(t, s, t0)
	// Changed after the listing: the claim carries the current content.
	process(t, s, scope, t0.Add(time.Second), obs("a", protocol.SeverityWarn, "A2", "ops"))
	l := claim(t, s, d.Key, t0.Add(time.Second))
	if l.Issue.Title != "A2" {
		t.Fatalf("claimed stale content: %+v", l.Issue)
	}
	if err := s.FailDelivery(ctx, l, "", t0, t0.Add(time.Hour), "down"); err != nil {
		t.Fatal(err)
	}
	// In backoff: not due, nothing to claim.
	if _, ok, err := s.ClaimDelivery(ctx, d.Key, t0.Add(time.Minute)); ok || err != nil {
		t.Fatalf("claimed a row in backoff: %v %v", ok, err)
	}
	// Nothing pending: nothing to claim.
	commitAt(t, s, d.Key, "m1", t0.Add(time.Hour))
	if _, ok, err := s.ClaimDelivery(ctx, d.Key, t0.Add(2*time.Hour)); ok || err != nil {
		t.Fatalf("claimed a delivered row: %v %v", ok, err)
	}
	// A resolve without a message has nothing to remove: the claim deletes it.
	if _, err := s.db.Exec(`UPDATE sink_messages SET pending_action = 'resolve', external_msg_id = '', posted_at = NULL`); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.ClaimDelivery(ctx, d.Key, t0.Add(2*time.Hour)); ok || err != nil {
		t.Fatalf("claimed a resolve without a message: %v %v", ok, err)
	}
	if rows := sinkRows(t, s); len(rows) != 0 {
		t.Fatalf("rows: %+v", rows)
	}
}

func TestClaimRefreshSkipsResolvedAndPendingOpens(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"))
	key := onlyPending(t, s, t0).Key
	if _, ok, err := s.ClaimRefresh(ctx, key); ok || err != nil {
		t.Fatalf("refresh of an undelivered open: %v %v", ok, err)
	}
	deliverAll(t, s, t0.Add(time.Second), "m1")
	process(t, s, scope, t0.Add(time.Minute))
	if _, ok, err := s.ClaimRefresh(ctx, key); ok || err != nil {
		t.Fatalf("refresh of a resolved occurrence: %v %v", ok, err)
	}
}

// Migration 0004 adds the revision column to a database that 0003 left.
func TestRevisionMigrationAppliesToAnExistingDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relay.db")
	s := openStore(t, path, Options{Routes: routeByTag})
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"))
	// Back to the 0003 schema, with a pending row in it.
	for _, q := range []string{
		`ALTER TABLE sink_messages DROP COLUMN revision`,
		`DELETE FROM schema_migrations WHERE version = '0004_delivery_revision'`,
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	s.Close()

	s = openStore(t, path, Options{Routes: routeByTag})
	var rev int64
	if err := s.db.QueryRow(`SELECT revision FROM sink_messages`).Scan(&rev); err != nil || rev != 0 {
		t.Fatalf("revision after migration: %d %v", rev, err)
	}
	l := claim(t, s, onlyPending(t, s, t0).Key, t0)
	process(t, s, scope, t0.Add(time.Second), obs("a", protocol.SeverityWarn, "A2", "ops"))
	if res, err := s.CommitDelivery(ctx, l, "m1", t0.Add(time.Second)); err != nil || !res.Pending {
		t.Fatalf("commit after migration: %+v %v", res, err)
	}
}

// Issue #183, item 2: a failed (or cancelled) Open that may have left a
// message stores its ID, whether the occurrence resolved meanwhile or
// later, so the resolve is still owed for it. Without one there is nothing
// to remove and the row goes.
func TestUndeliveredOpenKeepsTheMessageItLeft(t *testing.T) {
	settle := map[string]func(*Store, DeliveryLease, sink.MessageID) error{
		"fail": func(s *Store, l DeliveryLease, m sink.MessageID) error {
			return s.FailDelivery(ctx, l, m, t0.Add(time.Second), t0.Add(2*time.Second), "timeout")
		},
		"release": func(s *Store, l DeliveryLease, m sink.MessageID) error {
			return s.ReleaseDelivery(ctx, l, m, t0.Add(time.Second))
		},
	}
	for name, end := range settle {
		for _, msg := range []sink.MessageID{"", "left"} {
			for _, during := range []bool{true, false} {
				t.Run(name+"/"+string(msg)+map[bool]string{true: "/resolved during", false: "/resolved after"}[during], func(t *testing.T) {
					s := newStore(t)
					process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"))
					l := claim(t, s, onlyPending(t, s, t0).Key, t0)
					if during {
						process(t, s, scope, t0.Add(time.Second))
					}
					if err := end(s, l, msg); err != nil {
						t.Fatal(err)
					}
					if !during {
						process(t, s, scope, t0.Add(time.Second))
					}
					rows := sinkRows(t, s)
					if msg == "" {
						if len(rows) != 0 {
							t.Fatalf("rows %+v, want none", rows)
						}
						return
					}
					if len(rows) != 1 || rows[0].Msg != string(msg) || rows[0].Action != ActionResolve {
						t.Fatalf("rows %+v, want a resolve of %s", rows, msg)
					}
					if p := postedAt(t, s, l.Key); p == nil || *p != fmtTime(t0.Add(time.Second)) {
						t.Fatalf("posted_at %v", p)
					}
				})
			}
		}
	}
}

// An issue that changes while its failed Open is owed keeps the Open (and
// its loudness), although a message may be there: nobody was alerted yet.
func TestOpenWithALeftMessageStaysAnOpen(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityCritical, "A", "ops"))
	l := claim(t, s, onlyPending(t, s, t0).Key, t0)
	if err := s.FailDelivery(ctx, l, "left", t0, t0.Add(time.Second), "timeout"); err != nil {
		t.Fatal(err)
	}
	process(t, s, scope, t0.Add(time.Second), obs("a", protocol.SeverityCritical, "A2", "ops"))
	if r := rowFor(t, s, "telegram:1"); r.Action != ActionOpen || !r.Notify || r.Msg != "left" {
		t.Fatalf("row %+v, want a loud open with the message", r)
	}
}
