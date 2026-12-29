package engine_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	. "github.com/zeroaggro/zeroaggro/internal/relay/engine/enginetest"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Failover recovery (issue #42): an agent back on its primary receiver
// mirrors its heartbeats to the relay stamped active_endpoint "primary".

// stamped returns b with its heartbeat's active_endpoint set to a.
func stamped(b protocol.Batch, a protocol.ActiveEndpoint) protocol.Batch {
	b.Heartbeat.ActiveEndpoint = a
	return b
}

// mirror is the heartbeat an agent on primary sends the relay at now.
func mirror(now time.Time) protocol.Batch {
	return stamped(Batch(now, nil, nil), protocol.ActiveEndpointPrimary)
}

func openBySource(t *testing.T, h *Harness) []protocol.SourceID {
	t.Helper()
	var out []protocol.SourceID
	for _, is := range openIssues(t, h) {
		out = append(out, is.SourceID)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func TestPrimaryHeartbeatResolvesOnlyThatAgentsIssuesSilently(t *testing.T) {
	h := newHarness(t, nil)
	// Failed over: both agents report to the relay.
	h.Ingest("nas-01", stamped(Batch(T0, []protocol.Snapshot{
		Snap("nas/disk", Obs("var", protocol.SeverityCritical, "/var full", "ops")),
		Snap("nas/smart", Obs("sda", protocol.SeverityWarn, "sda reallocated sectors")),
		Snap("nas/ok"),
	}, nil), protocol.ActiveEndpointFallback))
	h.Ingest("pi-02", stamped(Batch(T0, []protocol.Snapshot{Snap("pi/cpu", Obs("hot", protocol.SeverityCritical, "CPU hot", "ops"))}, nil),
		protocol.ActiveEndpointFallback))
	h.Deliver()
	sends := h.TG.CallsOf("sendMessage")
	if len(sends) != 3 {
		t.Fatalf("sends: %+v", sends)
	}
	msg := func(title string) Call {
		t.Helper()
		for _, c := range sends {
			if strings.Contains(c.Text, title) {
				return c
			}
		}
		t.Fatalf("no message for %q in %+v", title, sends)
		return Call{}
	}
	varMsg, sdaMsg, piMsg := msg("/var full"), msg("sda reallocated"), msg("CPU hot")
	// pi-02 is dead (its DMS is open); nas-01 is not.
	h.Clock.Set(T0.Add(3 * time.Minute))
	h.Ingest("nas-01", stamped(Batch(h.Clock.Now(), nil, nil), protocol.ActiveEndpointFallback))
	if err := h.Engine.CheckDeadMansSwitch(ctx); err != nil {
		t.Fatal(err)
	}
	piDMS := protocol.DeadMansSwitchSourceID("pi-02")
	if got := openBySource(t, h); !slices.Equal(got, []protocol.SourceID{"nas/disk", "nas/smart", "pi/cpu", piDMS}) {
		t.Fatalf("open before recovery: %v", got)
	}
	h.Deliver()
	before := len(h.TG.Calls())

	// The cloud is back: nas-01 delivers there and mirrors its heartbeat.
	h.Clock.Advance(time.Minute)
	h.Ingest("nas-01", mirror(h.Clock.Now()))
	if got := openBySource(t, h); !slices.Equal(got, []protocol.SourceID{"pi/cpu", piDMS}) {
		t.Fatalf("open after nas-01's primary heartbeat: %v; want only pi-02's issues", got)
	}
	h.Deliver()
	calls := h.TG.Calls()[before:]
	for _, c := range calls {
		if c.Method != "deleteMessage" {
			t.Fatalf("a resolve must only delete messages, got %+v", calls)
		}
	}
	if len(calls) != 2 {
		t.Fatalf("want nas-01's 2 messages deleted, got %+v", calls)
	}
	for _, m := range []Call{varMsg, sdaMsg} {
		if slices.Contains(h.TG.Live(m.ChatID), m.MessageID) {
			t.Fatalf("nas-01's message %q is still live", m.Text)
		}
	}
	if !slices.Contains(h.TG.Live(piMsg.ChatID), piMsg.MessageID) {
		t.Fatal("pi-02's message was touched")
	}

	// Further mirrors are no-ops.
	h.Clock.Advance(time.Minute)
	h.Ingest("nas-01", mirror(h.Clock.Now()))
	h.Deliver()
	if n := len(h.TG.Calls()); n != before+2 {
		t.Fatalf("a repeated mirror touched Telegram: %+v", h.TG.Calls()[before+2:])
	}
}

func TestPrimaryHeartbeatKeepsTheRelayDMSQuietAndADeadAgentStillPages(t *testing.T) {
	h := newHarness(t, nil)
	// Healthy on primary: a mirror every interval (60s) for 10 minutes.
	for i := range 10 {
		h.Clock.Set(T0.Add(time.Duration(i) * time.Minute))
		h.Ingest("nas-01", mirror(h.Clock.Now()))
		h.Clock.Advance(59 * time.Second)
		if err := h.Engine.CheckDeadMansSwitch(ctx); err != nil {
			t.Fatal(err)
		}
		if is := dmsIssue(t, h); len(is) != 0 {
			t.Fatalf("relay DMS fired for an agent healthy on primary: %+v", is)
		}
	}

	// The cloud goes down: the agent fails over, then the agent itself dies.
	last := T0.Add(10 * time.Minute)
	h.Clock.Set(last)
	h.Ingest("nas-01", stamped(Batch(last, []protocol.Snapshot{Snap("nas/disk")}, nil), protocol.ActiveEndpointFallback))
	h.Clock.Set(last.Add(179 * time.Second))
	if err := h.Engine.CheckDeadMansSwitch(ctx); err != nil {
		t.Fatal(err)
	}
	if is := dmsIssue(t, h); len(is) != 0 {
		t.Fatalf("DMS open before 3 intervals: %+v", is)
	}
	h.Clock.Set(last.Add(180 * time.Second))
	if err := h.Engine.CheckDeadMansSwitch(ctx); err != nil {
		t.Fatal(err)
	}
	if is := dmsIssue(t, h); len(is) != 1 || is[0].Severity != protocol.SeverityCritical {
		t.Fatalf("a dead agent must still page: %+v", is)
	}
	h.Deliver()
	if sends := h.TG.CallsOf("sendMessage"); len(sends) != 1 || sends[0].Silent || sends[0].ChatID != OpsChat {
		t.Fatalf("DMS page must be loud on the ops chat: %+v", sends)
	}

	// The same holds when the agent dies while still on primary.
	h2 := newHarness(t, nil)
	h2.Ingest("nas-01", mirror(T0))
	h2.Clock.Set(T0.Add(180 * time.Second))
	if err := h2.Engine.CheckDeadMansSwitch(ctx); err != nil {
		t.Fatal(err)
	}
	if is := dmsIssue(t, h2); len(is) != 1 {
		t.Fatalf("agent died on primary: DMS %+v", is)
	}
}

func TestOnlyPrimaryStampResolves(t *testing.T) {
	for _, a := range []protocol.ActiveEndpoint{"", protocol.ActiveEndpointFallback} {
		t.Run("active_endpoint="+string(a), func(t *testing.T) {
			h := newHarness(t, nil)
			h.Ingest("nas-01", Batch(T0, []protocol.Snapshot{Snap("nas/disk", Obs("var", protocol.SeverityWarn, "/var at 91%"))}, nil))
			h.Clock.Advance(time.Minute)
			h.Ingest("nas-01", stamped(Batch(h.Clock.Now(), nil, nil), a))
			if got := openBySource(t, h); !slices.Equal(got, []protocol.SourceID{"nas/disk"}) {
				t.Fatalf("open: %v; a heartbeat without the primary stamp must leave issues alone", got)
			}
		})
	}
}

// A batch with snapshots or metrics is never a mirror, whatever its stamp
// (review P1-1: a relay that is an agent's primary must not resolve the
// sources an earlier batch of the same round just reported).
func TestOnlyHeartbeatOnlyBatchesResolve(t *testing.T) {
	for _, tc := range []struct {
		name  string
		batch func(now time.Time) protocol.Batch
	}{
		{"with a snapshot", func(now time.Time) protocol.Batch {
			return Batch(now, []protocol.Snapshot{Snap("nas/disk", Obs("var", protocol.SeverityWarn, "/var at 92%"))}, nil)
		}},
		{"with metrics only", func(now time.Time) protocol.Batch {
			return Batch(now, nil, []protocol.MetricSample{metric("nas/disk", now)})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, nil)
			h.Ingest("nas-01", Batch(T0, []protocol.Snapshot{
				Snap("nas/disk", Obs("var", protocol.SeverityWarn, "/var at 91%")),
				Snap("nas/smart", Obs("sda", protocol.SeverityCritical, "sda")),
			}, nil))
			h.Clock.Advance(time.Minute)
			h.Ingest("nas-01", stamped(tc.batch(h.Clock.Now()), protocol.ActiveEndpointPrimary))
			if got := openBySource(t, h); !slices.Equal(got, []protocol.SourceID{"nas/disk", "nas/smart"}) {
				t.Fatalf("open: %v; a batch with data must not resolve other sources", got)
			}
		})
	}
}
