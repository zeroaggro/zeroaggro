package store

import (
	"slices"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/reconciler"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

// thresholds returns a resolver of sinks that each admit the route tag
// "ops" at their own minimum severity.
func thresholds(sinks map[string]protocol.Severity) RouteResolver {
	return func(is protocol.Issue) []RoutedSink {
		var out []RoutedSink
		for id, min := range sinks {
			r := sink.Route{Tags: []string{"ops"}, MinSeverity: min}
			if r.Admits(is) {
				out = append(out, RoutedSink{ID: id, Route: r})
			}
		}
		return out
	}
}

func sinkIDs(t *testing.T, s *Store) []string {
	t.Helper()
	var out []string
	for _, r := range sinkRows(t, s) {
		out = append(out, r.Sink)
	}
	return out
}

// A held occurrence keeps its updates and its real resolve below the
// threshold (Director decision B, #144).
func TestStickyHeldOccurrenceBelowThreshold(t *testing.T) {
	s := openStore(t, "", Options{Routes: thresholds(map[string]protocol.Severity{
		"webhook:warn": protocol.SeverityWarn, "webhook:crit": protocol.SeverityCritical,
	})})
	process(t, s, scope, t0, obs("a", protocol.SeverityCritical, "A", "ops"))
	if got := sinkIDs(t, s); !slices.Equal(got, []string{"webhook:crit", "webhook:warn"}) {
		t.Fatalf("critical open: %v", got)
	}
	deliverAll(t, s, t0.Add(time.Second), "m")

	process(t, s, scope, t0.Add(time.Minute), obs("a", protocol.SeverityWarn, "A", "ops"))
	for _, id := range []string{"webhook:crit", "webhook:warn"} {
		if r := rowFor(t, s, id); r.Action != ActionUpdate || r.Msg != "m" {
			t.Fatalf("%s after drop to warn: %+v", id, r)
		}
	}
	deliverAll(t, s, t0.Add(2*time.Minute), "m")

	process(t, s, scope, t0.Add(3*time.Minute), obs("a", protocol.SeverityInfo, "A", "ops"))
	for _, id := range []string{"webhook:crit", "webhook:warn"} {
		if r := rowFor(t, s, id); r.Action != ActionUpdate || r.Msg != "m" {
			t.Fatalf("%s after drop to info: %+v", id, r)
		}
	}
	deliverAll(t, s, t0.Add(4*time.Minute), "m")

	process(t, s, scope, t0.Add(5*time.Minute))
	ds, err := s.PendingDeliveries(ctx, scope, t0.Add(6*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != 2 {
		t.Fatalf("want the real resolve on both sinks, got %+v", ds)
	}
	for _, d := range ds {
		if d.Event().Kind != reconciler.EventResolve || d.Issue.Status != protocol.StatusResolved || d.MessageID != "m" {
			t.Fatalf("%s: not a real resolve: %+v", d.Key.SinkID, d)
		}
	}
}

// An occurrence escalating past a sink's threshold opens there, loudly
// when it is critical.
func TestStickyEscalationOpensAtThresholdSink(t *testing.T) {
	s := openStore(t, "", Options{Routes: thresholds(map[string]protocol.Severity{
		"webhook:warn": protocol.SeverityWarn, "webhook:crit": protocol.SeverityCritical,
	})})
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"))
	if got := sinkIDs(t, s); !slices.Equal(got, []string{"webhook:warn"}) {
		t.Fatalf("warn open: %v", got)
	}
	deliverAll(t, s, t0.Add(time.Second), "m")
	process(t, s, scope, t0.Add(time.Minute), obs("a", protocol.SeverityCritical, "A", "ops"))
	if r := rowFor(t, s, "webhook:crit"); r.Action != ActionOpen || !r.Notify || r.Msg != "" {
		t.Fatalf("escalation into the critical sink: %+v", r)
	}
	if r := rowFor(t, s, "webhook:warn"); r.Action != ActionUpdate || !r.Notify {
		t.Fatalf("escalation at the warn sink: %+v", r)
	}
}

// An occurrence that never reaches a sink's threshold never opens there,
// through its whole lifecycle.
func TestStickyBelowThresholdNeverOpens(t *testing.T) {
	s := openStore(t, "", Options{Routes: thresholds(map[string]protocol.Severity{"webhook:crit": protocol.SeverityCritical})})
	process(t, s, scope, t0, obs("a", protocol.SeverityInfo, "A", "ops"))
	process(t, s, scope, t0.Add(time.Minute), obs("a", protocol.SeverityWarn, "A2", "ops"))
	process(t, s, scope, t0.Add(2*time.Minute), obs("a", protocol.SeverityInfo, "A3", "ops"))
	process(t, s, scope, t0.Add(3*time.Minute))
	if rows := sinkRows(t, s); len(rows) != 0 {
		t.Fatalf("below-threshold occurrence reached the sink: %+v", rows)
	}
}

// A route-tag change still withdraws a held occurrence, whatever the
// severity.
func TestStickyRouteTagChangeWithdraws(t *testing.T) {
	s := openStore(t, "", Options{Routes: thresholds(map[string]protocol.Severity{"webhook:crit": protocol.SeverityCritical})})
	process(t, s, scope, t0, obs("a", protocol.SeverityCritical, "A", "ops"))
	deliverAll(t, s, t0.Add(time.Second), "m")
	process(t, s, scope, t0.Add(time.Minute), obs("a", protocol.SeverityCritical, "A", "dev"))
	r := rowFor(t, s, "webhook:crit")
	if r.Action != ActionResolve || r.Msg != "m" {
		t.Fatalf("withdrawn row: %+v", r)
	}
	ds, err := s.PendingDeliveries(ctx, scope, t0.Add(2*time.Minute))
	if err != nil || len(ds) != 1 {
		t.Fatalf("pending: %+v %v", ds, err)
	}
	if ds[0].Event().Kind != reconciler.EventResolve || !sink.Withdrawn(ds[0].Issue) {
		t.Fatalf("a route-tag withdrawal must be a synthetic resolve of the open issue: %+v", ds[0])
	}
	// The tags come back while the occurrence is critical: it reopens with
	// its message.
	process(t, s, scope, t0.Add(2*time.Minute), obs("a", protocol.SeverityCritical, "A", "ops"))
	if r := rowFor(t, s, "webhook:crit"); r.Action != ActionUpdate || r.Msg != "m" {
		t.Fatalf("restored route: %+v", r)
	}
}

// A min_severity change across a restart behaves like the cloud's reroute:
// a raised threshold keeps what a sink holds, a lowered one opens what now
// reaches it, and a row on its way out is not revived below the threshold.
func TestStickyRerouteOnThresholdChange(t *testing.T) {
	path := t.TempDir() + "/relay.db"
	s := openStore(t, path, Options{Routes: thresholds(map[string]protocol.Severity{
		"webhook:x": protocol.SeverityInfo, "webhook:y": protocol.SeverityCritical, "webhook:z": protocol.SeverityInfo,
	})})
	process(t, s, scope, t0,
		obs("a", protocol.SeverityWarn, "A", "ops"), // x and z hold it; y does not
		obs("b", protocol.SeverityWarn, "B", "ops"))
	deliverAll(t, s, t0.Add(time.Second), "m")
	s.Close()

	// z is unrouted: its rows go pending resolve.
	s = openStore(t, path, Options{Routes: thresholds(map[string]protocol.Severity{
		"webhook:x": protocol.SeverityInfo, "webhook:y": protocol.SeverityCritical,
	})})
	if res, err := s.Reroute(ctx); err != nil || res != (RerouteResult{Retired: 2}) {
		t.Fatalf("unroute z: %+v %v", res, err)
	}
	s.Close()

	// x raises its threshold above warn, y lowers it to warn, z is back but
	// at critical.
	s = openStore(t, path, Options{Routes: thresholds(map[string]protocol.Severity{
		"webhook:x": protocol.SeverityCritical, "webhook:y": protocol.SeverityWarn, "webhook:z": protocol.SeverityCritical,
	})})
	res, err := s.Reroute(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res != (RerouteResult{Opened: 2}) {
		t.Fatalf("reroute: %+v", res)
	}
	for _, r := range sinkRows(t, s) {
		var want PendingAction
		switch r.Sink {
		case "webhook:x":
			want = ActionNone // held: sticky above its new threshold
		case "webhook:y":
			want = ActionOpen // newly receives warn
		case "webhook:z":
			want = ActionResolve // on its way out, below the new threshold
		}
		if r.Action != want {
			t.Fatalf("%s of %s: %+v, want %s", r.Sink, r.Issue, r, want)
		}
		if r.Sink == "webhook:y" && r.Notify {
			t.Fatalf("a warn issue opens silently on reroute: %+v", r)
		}
	}
	if n := len(sinkRows(t, s)); n != 6 {
		t.Fatalf("rows: %+v", sinkRows(t, s))
	}
	// Idempotent.
	if res, err := s.Reroute(ctx); err != nil || res != (RerouteResult{}) {
		t.Fatalf("second reroute: %+v %v", res, err)
	}
}
