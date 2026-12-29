package reconciler_test

import (
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/reconciler"
)

// The Dead-Man's-Switch observation is identical for the whole outage, so
// reconciling it again later opens nothing new and emits no Update (no
// message churn, no re-notify).
func TestDeadMansSwitchObservationDoesNotChurn(t *testing.T) {
	scope := reconciler.Scope{Project: "home", Source: protocol.DeadMansSwitchSourceID("nas-01")}
	lastSeen := time.Date(2026, 12, 11, 13, 40, 0, 0, time.UTC)
	observe := func() []protocol.Observation {
		o := protocol.DeadMansSwitchObservation("NAS", lastSeen)
		o.RouteTags = []string{"ops"}
		return []protocol.Observation{o}
	}

	first, err := reconciler.Reconcile(scope, nil, observe(), lastSeen.Add(3*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Events) != 1 || first.Events[0].Kind != reconciler.EventOpen || !first.Events[0].Notify {
		t.Fatalf("first round: %+v", first.Events)
	}
	for _, later := range []time.Duration{10 * time.Minute, 5 * time.Hour, 72 * time.Hour} {
		next, err := reconciler.Reconcile(scope, first.Standing, observe(), lastSeen.Add(later))
		if err != nil {
			t.Fatal(err)
		}
		if len(next.Events) != 0 {
			t.Fatalf("after %v: events %+v, want none", later, next.Events)
		}
		if len(next.Standing) != 1 || next.Standing[0].Title != "NAS missed 3 heartbeats" ||
			next.Standing[0].Detail != "Last heartbeat at 2026-12-11T13:40:00Z" {
			t.Fatalf("after %v: standing %+v", later, next.Standing)
		}
	}
}
