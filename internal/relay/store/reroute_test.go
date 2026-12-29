package store

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

func TestReroute(t *testing.T) {
	path := t.TempDir() + "/relay.db"
	s := openStore(t, path, Options{Routes: routeByTag})
	process(t, s, scope, t0,
		obs("a", protocol.SeverityWarn, "A", "ops"),         // delivered to telegram:1
		obs("b", protocol.SeverityCritical, "B", "ops"),     // delivered, then a pending update
		obs("c", protocol.SeverityWarn, "C", "ops", "home")) // delivered to both
	deliverAll(t, s, t0.Add(time.Second), "m")
	process(t, s, scope, t0.Add(time.Minute),
		obs("a", protocol.SeverityWarn, "A", "ops"),
		obs("b", protocol.SeverityCritical, "B2", "ops"),
		obs("c", protocol.SeverityWarn, "C", "ops", "home"),
		obs("d", protocol.SeverityWarn, "D", "home")) // pending open on telegram:2, never posted
	s.Close()

	// New config: "ops" now goes to telegram:2 and telegram:3, "home" nowhere.
	routes := tagRoutes(func(tags []string) []string {
		var out []string
		for _, t := range tags {
			if t == "ops" {
				out = append(out, "telegram:3", "telegram:2")
			}
		}
		return out
	})
	s = openStore(t, path, Options{Routes: routes})
	res, err := s.Reroute(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]msgRow{}
	for _, r := range sinkRows(t, s) {
		got[r.Issue[strings.LastIndex(r.Issue, ":")+1:]+"@"+r.Sink] = r
	}
	want := map[string]struct {
		action PendingAction
		notify bool
		msg    string
	}{
		// notify on a resolve row is the withdrawal flag.
		"a@telegram:1": {ActionResolve, true, "m"}, // unrouted with a message
		"a@telegram:2": {ActionOpen, false, ""},    // newly routed, warn
		"a@telegram:3": {ActionOpen, false, ""},
		"b@telegram:1": {ActionResolve, true, "m"}, // its pending update becomes a withdrawal
		"b@telegram:2": {ActionOpen, true, ""},     // newly routed, critical
		"b@telegram:3": {ActionOpen, true, ""},
		"c@telegram:1": {ActionResolve, true, "m"},
		"c@telegram:2": {ActionNone, false, "m"}, // still routed: untouched
		"c@telegram:3": {ActionOpen, false, ""},
		// d@telegram:2 had no message and is no longer routed: deleted.
	}
	if len(got) != len(want) {
		t.Fatalf("rows: %+v", got)
	}
	for k, w := range want {
		r, ok := got[k]
		if !ok || r.Action != w.action || r.Notify != w.notify || r.Msg != w.msg {
			t.Fatalf("%s: got %+v (present %v), want %+v", k, r, ok, w)
		}
	}
	if res.Opened != 5 || res.Retired != 4 {
		t.Fatalf("result: %+v", res)
	}
	// Idempotent.
	if res, err := s.Reroute(ctx); err != nil || res != (RerouteResult{}) {
		t.Fatalf("second reroute: %+v %v", res, err)
	}
}

// A route removed and restored across restarts while the resolve was never
// delivered: the open issue keeps its message in that chat (round-2 P3).
func TestRerouteRestoresPendingResolve(t *testing.T) {
	path := t.TempDir() + "/relay.db"
	s := openStore(t, path, Options{Routes: routeByTag})
	process(t, s, scope, t0, obs("a", protocol.SeverityWarn, "A", "ops"))
	deliverAll(t, s, t0.Add(time.Second), "m")
	s.Close()

	s = openStore(t, path, Options{Routes: tagRoutes(func([]string) []string { return nil })})
	if res, err := s.Reroute(ctx); err != nil || res.Retired != 1 {
		t.Fatalf("unroute: %+v %v", res, err)
	}
	s.Close()

	s = openStore(t, path, Options{Routes: routeByTag})
	if _, err := s.Reroute(ctx); err != nil {
		t.Fatal(err)
	}
	rows := sinkRows(t, s)
	if len(rows) != 1 || rows[0].Action != ActionUpdate || rows[0].Notify || rows[0].Msg != "m" {
		t.Fatalf("restored route: %+v", rows)
	}
}

func TestSyncDisabledSources(t *testing.T) {
	s := openStore(t, "", Options{Routes: routeByTag, DisabledSources: []protocol.SourceID{"nas-01/b"}})
	if _, err := s.ClaimSources(ctx, "nas-01", []protocol.SourceID{"nas-01/a", "nas-01/b", "nas-01/c"}, t0); err != nil {
		t.Fatal(err)
	}
	dms := protocol.DeadMansSwitchSourceID("nas-01")
	if err := s.EnsureReceiverSource(ctx, dms, "nas-01", t0); err != nil {
		t.Fatal(err)
	}
	enabled := func() map[protocol.SourceID]bool {
		out := map[protocol.SourceID]bool{}
		for _, src := range must(s.ListSources(ctx)) {
			out[src.ID] = src.Enabled
		}
		return out
	}
	// Now disable a and c, re-enable b; the DMS source is never touched;
	// unknown "nas-01/new" is remembered for its first claim.
	res, err := s.SyncDisabledSources(ctx, []protocol.SourceID{"nas-01/a", "nas-01/c", dms, "nas-01/new"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Disabled, []protocol.SourceID{"nas-01/a", "nas-01/c"}) || !slices.Equal(res.Enabled, []protocol.SourceID{"nas-01/b"}) {
		t.Fatalf("sync: %+v", res)
	}
	if e := enabled(); e["nas-01/a"] || !e["nas-01/b"] || e["nas-01/c"] || !e[dms] {
		t.Fatalf("enabled: %+v", e)
	}
	claim, err := s.ClaimSources(ctx, "nas-01", []protocol.SourceID{"nas-01/new", "nas-01/b"}, t0)
	if err != nil || !claim.IsDisabled("nas-01/new") || claim.IsDisabled("nas-01/b") {
		t.Fatalf("claim after sync: %+v %v", claim, err)
	}
	// Same list again: nothing changes.
	res, err = s.SyncDisabledSources(ctx, []protocol.SourceID{"nas-01/a", "nas-01/c", dms, "nas-01/new"})
	if err != nil || len(res.Disabled) != 0 || len(res.Enabled) != 0 {
		t.Fatalf("idempotent: %+v %v", res, err)
	}
	if _, err := s.SyncDisabledSources(ctx, []protocol.SourceID{"bad id"}); err == nil {
		t.Fatal("invalid ID accepted")
	}
}

func TestAgentIDsAreValidated(t *testing.T) {
	s := newStore(t)
	hb := protocol.Heartbeat{Hostname: "h", AgentVersion: "1", OS: "linux", Arch: "amd64", IntervalSec: 60}
	for _, bad := range []protocol.AgentID{"", "a/b", protocol.AgentID(strings.Repeat("x", protocol.MaxAgentIDLen+1))} {
		if _, err := s.RecordHeartbeat(ctx, bad, protocol.Version, hb, HeartbeatOnly, t0); err == nil {
			t.Fatalf("heartbeat accepted agent %q", bad)
		}
		if _, err := s.ClaimSources(ctx, bad, []protocol.SourceID{"x/y"}, t0); err == nil {
			t.Fatalf("claim accepted agent %q", bad)
		}
		if err := s.EnsureReceiverSource(ctx, "zeroaggro/dms/x", bad, t0); err == nil {
			t.Fatalf("receiver source accepted agent %q", bad)
		}
	}
}
