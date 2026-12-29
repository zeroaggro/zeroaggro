package store

import (
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/reconciler"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

// pendingFor returns the one delivery of sinkID due at now.
func pendingFor(t *testing.T, s *Store, sinkID string, now time.Time) Delivery {
	t.Helper()
	ds, err := s.PendingDeliveries(ctx, scope, now)
	if err != nil {
		t.Fatal(err)
	}
	var found []Delivery
	for _, d := range ds {
		if d.Key.SinkID == sinkID {
			found = append(found, d)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want one delivery for %s, got %+v", sinkID, ds)
	}
	return found[0]
}

// A withdrawal (route-tag change) still pending when the issue really
// resolves stays a withdrawal: the sink gets no real resolve, like the
// cloud, where a sink whose newest pending row is a withdrawal gets nothing
// for the real resolve (review 1 P3-1, PR #165).
func TestPendingWithdrawalStaysWithdrawalAfterRealResolve(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityCritical, "A", "ops"))
	deliverAll(t, s, t0.Add(time.Second), "m")
	process(t, s, scope, t0.Add(time.Minute), obs("a", protocol.SeverityCritical, "A", "home"))
	process(t, s, scope, t0.Add(2*time.Minute)) // the issue resolves before delivery

	d := pendingFor(t, s, "telegram:1", t0.Add(3*time.Minute))
	ev := d.Event()
	if ev.Kind != reconciler.EventResolve || d.MessageID != "m" {
		t.Fatalf("telegram:1: want a resolve of m, got %+v", d)
	}
	if !sink.Withdrawn(ev.Issue) || ev.Issue.ResolvedAt != nil || ev.Notify {
		t.Fatalf("telegram:1: a pending withdrawal turned into a real resolve: %+v", ev)
	}
	// The sink that newly received the issue (telegram:2) never posted, so
	// it has nothing left.
	for _, r := range sinkRows(t, s) {
		if r.Sink == "telegram:2" {
			t.Fatalf("telegram:2 kept a row: %+v", r)
		}
	}
}

// A withdrawal that lands while the sink's update is in flight, followed
// by the real resolve, is still delivered as a withdrawal once the update
// commits (the lease merge keeps the flag).
func TestWithdrawalDuringLeaseStaysWithdrawal(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"))
	deliverAll(t, s, t0.Add(time.Second), "m")
	process(t, s, scope, t0.Add(time.Minute), obs("a", protocol.SeverityWarn, "A2", "ops"))
	l := claim(t, s, pendingFor(t, s, "telegram:1", t0.Add(2*time.Minute)).Key, t0.Add(2*time.Minute))
	process(t, s, scope, t0.Add(3*time.Minute), obs("a", protocol.SeverityWarn, "A2", "home"))
	process(t, s, scope, t0.Add(4*time.Minute))
	if _, err := s.CommitDelivery(ctx, l, "m", t0.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	ev := pendingFor(t, s, "telegram:1", t0.Add(6*time.Minute)).Event()
	if ev.Kind != reconciler.EventResolve || !sink.Withdrawn(ev.Issue) {
		t.Fatalf("want a withdrawal after the lease merge, got %+v", ev)
	}
}

// A real resolve is still a real resolve.
func TestRealResolveIsNotWithdrawn(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"))
	deliverAll(t, s, t0.Add(time.Second), "m")
	process(t, s, scope, t0.Add(time.Minute))
	ev := pendingFor(t, s, "telegram:1", t0.Add(2*time.Minute)).Event()
	if ev.Kind != reconciler.EventResolve || sink.Withdrawn(ev.Issue) || ev.Issue.ResolvedAt == nil {
		t.Fatalf("want a real resolve, got %+v", ev)
	}
}

// A loud Open still pending stays loud when the issue drops below critical
// before delivery (review 1 P3-2, PR #165): the cloud delivers the loud
// Open and then the update.
func TestPendingLoudOpenStaysLoud(t *testing.T) {
	s := newStore(t)
	process(t, s, scope, t0, obs("a", protocol.SeverityCritical, "A", "ops"))
	if r := rowFor(t, s, "telegram:1"); r.Action != ActionOpen || !r.Notify {
		t.Fatalf("critical open: %+v", r)
	}
	process(t, s, scope, t0.Add(time.Minute), obs("a", protocol.SeverityWarn, "A", "ops"))
	d := pendingFor(t, s, "telegram:1", t0.Add(2*time.Minute))
	if ev := d.Event(); ev.Kind != reconciler.EventOpen || !ev.Notify {
		t.Fatalf("the pending loud Open went quiet: %+v", ev)
	}
}
