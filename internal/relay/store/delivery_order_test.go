package store

import (
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// An older occurrence's resolve that is in retry backoff must still go out
// before the newer occurrence's open on the same sink (review P2-1).
func TestPendingDeliveriesHoldsNewOccurrenceBehindBackingOffResolve(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"))
	deliverAll(t, s, t0.Add(time.Second), "m1")
	process(t, s, scope, t0.Add(time.Minute)) // resolve pending
	ds, err := s.PendingDeliveries(ctx, scope, t0.Add(time.Minute))
	if err != nil || len(ds) != 1 || ds[0].Action != ActionResolve {
		t.Fatalf("resolve: %+v %v", ds, err)
	}
	oldKey := ds[0].Key
	retry := t0.Add(time.Hour)
	failAt(t, s, oldKey, t0.Add(time.Minute), retry, "telegram down")
	process(t, s, scope, t0.Add(2*time.Minute), obs("a", protocol.SeverityWarn, "A", "ops")) // reopen

	// Old resolve backing off: the new open is held back.
	if ds, _ := s.PendingDeliveries(ctx, scope, t0.Add(3*time.Minute)); len(ds) != 0 {
		t.Fatalf("new occurrence overtook the backing-off resolve: %+v", ds)
	}
	// At retry both are due, resolve first.
	ds, _ = s.PendingDeliveries(ctx, scope, retry)
	if len(ds) != 2 || ds[0].Action != ActionResolve || ds[0].Key != oldKey || ds[1].Action != ActionOpen {
		t.Fatalf("at retry: %+v", ds)
	}
	// Once the old row is gone, the open is returned on its own.
	commitAt(t, s, oldKey, "", retry)
	ds, _ = s.PendingDeliveries(ctx, scope, retry)
	if len(ds) != 1 || ds[0].Action != ActionOpen || !ds[0].Key.FirstSeenAt.After(t0) {
		t.Fatalf("after old row is gone: %+v", ds)
	}
}

// An older occurrence row that still holds a live message but nothing
// pending (e.g. left behind) also blocks the newer open.
func TestPendingDeliveriesHoldsBehindOlderLiveMessage(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"))
	deliverAll(t, s, t0.Add(time.Second), "m1")
	process(t, s, scope, t0.Add(time.Minute))
	process(t, s, scope, t0.Add(2*time.Minute), obs("a", protocol.SeverityWarn, "A", "ops"))
	if _, err := s.db.Exec(`UPDATE sink_messages SET pending_action = '' WHERE first_seen_at = ?`, fmtTime(t0)); err != nil {
		t.Fatal(err)
	}
	if ds, _ := s.PendingDeliveries(ctx, scope, t0.Add(3*time.Minute)); len(ds) != 0 {
		t.Fatalf("open returned while an older message is live: %+v", ds)
	}
}

// DueScopes reports a scope exactly when PendingDeliveries returns
// something for it, including while a newer occurrence is held back
// behind a backing-off resolve (round-2 review P2).
func TestDueScopesAgreesWithPendingDeliveries(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"))
	deliverAll(t, s, t0.Add(time.Second), "m1")
	process(t, s, scope, t0.Add(time.Minute)) // resolve pending
	ds, err := s.PendingDeliveries(ctx, scope, t0.Add(time.Minute))
	if err != nil || len(ds) != 1 {
		t.Fatalf("resolve: %+v %v", ds, err)
	}
	retry := t0.Add(time.Hour)
	failAt(t, s, ds[0].Key, t0.Add(time.Minute), retry, "telegram down")
	process(t, s, scope, t0.Add(2*time.Minute), obs("a", protocol.SeverityWarn, "A", "ops")) // reopen

	for _, at := range []time.Time{t0.Add(3 * time.Minute), retry.Add(-time.Second), retry} {
		scopes, err := s.DueScopes(ctx, at)
		if err != nil {
			t.Fatal(err)
		}
		ds, err := s.PendingDeliveries(ctx, scope, at)
		if err != nil {
			t.Fatal(err)
		}
		if (len(scopes) > 0) != (len(ds) > 0) {
			t.Fatalf("at %v: DueScopes %v but PendingDeliveries %+v", at.Sub(t0), scopes, ds)
		}
	}
	if scopes, _ := s.DueScopes(ctx, retry); len(scopes) != 1 || scopes[0] != scope {
		t.Fatalf("at retry: %v", scopes)
	}
}
