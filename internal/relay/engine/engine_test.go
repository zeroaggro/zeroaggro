package engine_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/engine"
	. "github.com/zeroaggro/zeroaggro/internal/relay/engine/enginetest"
	"github.com/zeroaggro/zeroaggro/internal/relay/store"
	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/reconciler"
)

var ctx = context.Background()

func newHarness(t *testing.T, edit func(*Config)) *Harness {
	t.Helper()
	tg := NewTelegram(t)
	c := DefaultConfig(t, tg)
	if edit != nil {
		edit(&c)
	}
	return NewHarness(t, c, NewClock(T0), tg)
}

func sourceIDs(t *testing.T, h *Harness) []protocol.SourceID {
	t.Helper()
	res, err := h.Engine.Sources(ctx, string(ProjectID))
	if err != nil {
		t.Fatal(err)
	}
	var out []protocol.SourceID
	for _, s := range res.Sources {
		out = append(out, s.ID)
	}
	return out
}

func openIssues(t *testing.T, h *Harness) []protocol.Issue {
	t.Helper()
	res, err := h.Engine.Issues(ctx, string(ProjectID), api.IssueQuery{Status: protocol.StatusOpen})
	if err != nil {
		t.Fatal(err)
	}
	return res.Issues
}

func nodeStatus(t *testing.T, h *Harness, id protocol.AgentID) api.Node {
	t.Helper()
	res, err := h.Engine.Nodes(ctx, string(ProjectID))
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range res.Nodes {
		if n.ID == id {
			return n
		}
	}
	t.Fatalf("node %s missing", id)
	return api.Node{}
}

func metric(src protocol.SourceID, at time.Time) protocol.MetricSample {
	return protocol.MetricSample{Time: at, SourceID: src, MetricName: "disk_used_percent", Value: 42}
}

func TestIngestRejectsWholeBatchAndClaimsNothing(t *testing.T) {
	h := newHarness(t, nil)
	h.Ingest("nas-01", Batch(T0, []protocol.Snapshot{Snap("nas/disk")}, nil))

	cases := []struct {
		name  string
		batch protocol.Batch
		code  api.ErrorCode
		field string
	}{
		{"foreign source", Batch(T0, []protocol.Snapshot{Snap("pi/cpu"), Snap("nas/disk")}, nil), api.CodeForbiddenSource, "nas/disk"},
		{"foreign metric source", Batch(T0, nil, []protocol.MetricSample{metric("pi/cpu", T0), metric("nas/disk", T0)}), api.CodeForbiddenSource, "nas/disk"},
		{"reserved source", Batch(T0, []protocol.Snapshot{Snap("pi/cpu"), Snap("ZeroAggro/dms/nas-01")}, nil), api.CodeReservedSource, "ZeroAggro/dms/nas-01"},
	}
	var over []protocol.MetricSample
	for i := range protocol.MaxAutoSourcesPerAgent + 1 {
		over = append(over, metric(protocol.SourceID(fmt.Sprintf("pi/s%03d", i)), T0))
	}
	cases = append(cases, struct {
		name  string
		batch protocol.Batch
		code  api.ErrorCode
		field string
	}{"source cap", Batch(T0, nil, over), api.CodeSourceCapExceeded, ""})

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := h.Engine.Ingest(ctx, h.Agent("pi-02"), tc.batch, T0)
			var rej *engine.RejectError
			if !errors.As(err, &rej) || rej.Code != tc.code || rej.Field != tc.field {
				t.Fatalf("err = %#v, want %s field %q", err, tc.code, tc.field)
			}
			if got := sourceIDs(t, h); !slices.Equal(got, []protocol.SourceID{"nas/disk", "zeroaggro/dms/nas-01"}) {
				t.Fatalf("sources after reject: %v", got)
			}
			// A rejected batch is no heartbeat either.
			if n := nodeStatus(t, h, "pi-02"); n.Status != api.NodeNeverSeen {
				t.Fatalf("pi-02 status %s after a rejected batch", n.Status)
			}
		})
	}
}

func TestIngestDropsDisabledSourceButAcceptsBatch(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.DisabledSources = []string{"nas/smart"} })
	startAndStop(t, h)
	res := h.Ingest("nas-01", Batch(T0,
		[]protocol.Snapshot{
			Snap("nas/smart", Obs("sda", protocol.SeverityCritical, "SMART failing")),
			Snap("nas/disk", Obs("var", protocol.SeverityWarn, "/var at 91%")),
		},
		[]protocol.MetricSample{metric("nas/smart", T0), metric("nas/disk", T0)}))
	if !slices.Equal(res.Dropped, []protocol.SourceID{"nas/smart"}) {
		t.Fatalf("dropped = %v", res.Dropped)
	}
	is := openIssues(t, h)
	if len(is) != 1 || is[0].SourceID != "nas/disk" {
		t.Fatalf("open issues: %+v", is)
	}
	n := nodeStatus(t, h, "nas-01")
	if len(n.Latest) != 1 || n.Latest[0].SourceID != "nas/disk" {
		t.Fatalf("latest metrics: %+v", n.Latest)
	}
	if n.Status != api.NodeOK {
		t.Fatalf("status %s: the accepted batch is a heartbeat", n.Status)
	}
}

// A future-dated sample (an agent clock running ahead) is dropped and
// counted, and the rest of the batch applies: its snapshot (which may carry
// the agent's own clock-skew issue) still reconciles (#123).
func TestIngestDropsFutureDatedSampleButAcceptsBatch(t *testing.T) {
	h := newHarness(t, nil)
	now := h.Clock.Now()
	res := h.Ingest("nas-01", Batch(now,
		[]protocol.Snapshot{Snap("nas/clock", Obs("clock:skew", protocol.SeverityWarn, "Clock is off"))},
		[]protocol.MetricSample{metric("nas/disk", now), metric("nas/cpu", now.Add(protocol.MaxClockSkew+time.Second))}))
	if res.MetricsOutOfWindow != 1 {
		t.Fatalf("out of window = %d, want 1", res.MetricsOutOfWindow)
	}
	is := openIssues(t, h)
	if len(is) != 1 || is[0].SourceID != "nas/clock" || is[0].StableKey != "clock:skew" {
		t.Fatalf("open issues: %+v", is)
	}
	n := nodeStatus(t, h, "nas-01")
	if len(n.Latest) != 1 || n.Latest[0].SourceID != "nas/disk" {
		t.Fatalf("latest metrics: %+v", n.Latest)
	}
}

// startAndStop runs Start (the startup steps) and stops the loops again,
// so the test drives every pass itself.
func startAndStop(t *testing.T, h *Harness) {
	t.Helper()
	runCtx, stop := context.WithCancel(ctx)
	if err := h.Engine.Start(runCtx); err != nil {
		t.Fatal(err)
	}
	stop()
	h.Engine.Wait()
}

func TestOpenDeliverResolveEndToEnd(t *testing.T) {
	h := newHarness(t, nil)
	h.Ingest("nas-01", Batch(T0, []protocol.Snapshot{Snap("nas/disk", Obs("var", protocol.SeverityCritical, "/var full", "ops"))}, nil))
	if n := len(h.TG.Calls()); n != 0 {
		t.Fatalf("ingest called Telegram %d times; delivery must happen after commit", n)
	}
	h.Deliver()
	sends := h.TG.CallsOf("sendMessage")
	if len(sends) != 1 || sends[0].ChatID != OpsChat || sends[0].Silent || !strings.Contains(sends[0].Text, "/var full") {
		t.Fatalf("sends: %+v", sends)
	}
	h.Deliver() // nothing left
	if n := len(h.TG.Calls()); n != 1 {
		t.Fatalf("a second pass re-delivered: %+v", h.TG.Calls())
	}

	h.Clock.Advance(time.Minute)
	h.Ingest("nas-01", Batch(T0, []protocol.Snapshot{Snap("nas/disk")}, nil))
	h.Deliver()
	dels := h.TG.CallsOf("deleteMessage")
	if len(dels) != 1 || dels[0].MessageID != sends[0].MessageID || dels[0].ChatID != OpsChat {
		t.Fatalf("deletes: %+v", dels)
	}
	if live := h.TG.Live(OpsChat); len(live) != 0 {
		t.Fatalf("live messages after resolve: %v", live)
	}
	if is := openIssues(t, h); len(is) != 0 {
		t.Fatalf("open issues: %+v", is)
	}
}

func TestDeliveryBackoffHonoursRetryAfterAndPausesSink(t *testing.T) {
	h := newHarness(t, nil)
	h.TG.On("sendMessage", Flood(30))
	h.Ingest("nas-01", Batch(T0, []protocol.Snapshot{Snap("nas/disk",
		Obs("a", protocol.SeverityWarn, "A", "ops"), Obs("b", protocol.SeverityWarn, "B", "ops"))}, nil))
	h.Deliver()
	if n := len(h.TG.CallsOf("sendMessage")); n != 1 {
		t.Fatalf("after a 429 the sink is paused; got %d sends", n)
	}
	h.Clock.Advance(20 * time.Second) // past the 5s backoff, inside retry_after
	h.Deliver()
	if n := len(h.TG.CallsOf("sendMessage")); n != 1 {
		t.Fatalf("retried inside retry_after: %d sends", n)
	}
	h.Clock.Advance(11 * time.Second)
	h.Deliver()
	if n := len(h.TG.CallsOf("sendMessage")); n != 3 {
		t.Fatalf("after retry_after both issues are sent; got %d sends", n)
	}
	if live := h.TG.Live(OpsChat); len(live) != 2 {
		t.Fatalf("live: %v", live)
	}
}

// pendingAttempts returns the attempts of every pending delivery of src,
// keyed by issue ID.
func pendingAttempts(t *testing.T, h *Harness, src protocol.SourceID) map[string]int {
	t.Helper()
	ds, err := h.Store.PendingDeliveries(ctx, reconciler.Scope{Project: ProjectID, Source: src}, h.Clock.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, d := range ds {
		got[d.Key.IssueID] = d.Attempts
	}
	return got
}

func TestTransportFailureKeepsRowAndPausesSink(t *testing.T) {
	h := newHarness(t, nil)
	h.Ingest("nas-01", Batch(T0, []protocol.Snapshot{
		Snap("nas/disk", Obs("a", protocol.SeverityWarn, "A", "ops"), Obs("b", protocol.SeverityWarn, "B", "ops")),
		Snap("nas/smart", Obs("sda", protocol.SeverityWarn, "sda", "ops")),
	}, nil))
	h.TG.On("sendMessage", HangUp()) // the connection drops: EOF, not a net.Error
	h.Deliver()
	if n := len(h.TG.CallsOf("sendMessage")); n != 1 {
		t.Fatalf("after a dropped connection the sink is paused for the pass; got %d sends", n)
	}
	disk, smart := pendingAttempts(t, h, "nas/disk"), pendingAttempts(t, h, "nas/smart")
	if len(disk) != 2 || len(smart) != 1 {
		t.Fatalf("a failure dropped rows: disk %v, smart %v", disk, smart)
	}
	tried := 0
	for _, m := range []map[string]int{disk, smart} {
		for id, n := range m {
			switch n {
			case 1:
				tried++
			case 0:
			default:
				t.Fatalf("%s: attempts %d", id, n)
			}
		}
	}
	if tried != 1 {
		t.Fatalf("want exactly the failed row at attempts 1: disk %v, smart %v", disk, smart)
	}
	h.Clock.Advance(engine.BackoffBase)
	h.Deliver()
	if live := h.TG.Live(OpsChat); len(live) != 3 {
		t.Fatalf("after the pause every row is delivered; live %v", live)
	}
}

func TestTelegramRefusalBacksOffWithoutPausingSink(t *testing.T) {
	h := newHarness(t, nil)
	h.Ingest("nas-01", Batch(T0, []protocol.Snapshot{
		Snap("nas/disk", Obs("a", protocol.SeverityWarn, "A", "ops"), Obs("b", protocol.SeverityWarn, "B", "ops")),
	}, nil))
	h.TG.On("sendMessage", Reply{Status: 400, Body: `{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`})
	h.Deliver()
	if n := len(h.TG.CallsOf("sendMessage")); n != 2 {
		t.Fatalf("a refusal of one message must not pause the sink; got %d sends", n)
	}
	got := pendingAttempts(t, h, "nas/disk")
	if len(got) != 1 {
		t.Fatalf("pending after a refusal: %v", got)
	}
	for id, n := range got {
		if n != 1 {
			t.Fatalf("%s: attempts %d, want 1", id, n)
		}
	}
}

func TestDeliveryFailureSkipsTheRestOfThatSinkIssue(t *testing.T) {
	h := newHarness(t, nil)
	snap := func(o ...protocol.Observation) protocol.Batch {
		return Batch(T0, []protocol.Snapshot{Snap("nas/disk", o...)}, nil)
	}
	x := Obs("x", protocol.SeverityWarn, "X", "ops")
	h.Ingest("nas-01", snap(x))
	h.Deliver()
	first := h.TG.CallsOf("sendMessage")[0].MessageID

	// x resolves and reopens before delivery: the old occurrence owes a
	// resolve, the new one an open, both on the ops sink.
	h.Clock.Advance(time.Minute)
	h.Ingest("nas-01", snap())
	h.Clock.Advance(time.Minute)
	h.Ingest("nas-01", snap(x))
	h.TG.On("deleteMessage", ServerError())
	h.Deliver()
	if n := len(h.TG.CallsOf("sendMessage")); n != 1 {
		t.Fatalf("the new occurrence was posted although the old message's resolve failed: %+v", h.TG.Calls())
	}
	h.Clock.Advance(4 * time.Second) // inside the 5s backoff
	h.Deliver()
	if n := len(h.TG.CallsOf("deleteMessage")); n != 1 {
		t.Fatalf("retried inside backoff: %+v", h.TG.Calls())
	}
	h.Clock.Advance(2 * time.Second)
	h.Deliver()
	calls := h.TG.Calls()
	last := calls[len(calls)-2:]
	if last[0].Method != "deleteMessage" || last[0].MessageID != first || last[1].Method != "sendMessage" {
		t.Fatalf("want delete of %d then send, got %+v", first, calls)
	}
	if live := h.TG.Live(OpsChat); len(live) != 1 || live[0] == first {
		t.Fatalf("live: %v", live)
	}
}

func TestBackoffGrowsAndCaps(t *testing.T) {
	h := newHarness(t, nil)
	h.Ingest("nas-01", Batch(T0, []protocol.Snapshot{Snap("nas/disk", Obs("a", protocol.SeverityWarn, "A", "ops"))}, nil))
	for range 12 {
		h.TG.On("sendMessage", ServerError())
	}
	// Each failure doubles the wait from 5s up to the 15m cap: a pass just
	// before the due time sends nothing, one at it sends.
	wait := engine.BackoffBase
	h.Deliver() // attempt 1 fails
	for i := 0; i < 10; i++ {
		h.Clock.Advance(wait - time.Second)
		before := len(h.TG.CallsOf("sendMessage"))
		h.Deliver()
		if n := len(h.TG.CallsOf("sendMessage")); n != before {
			t.Fatalf("attempt %d: retried after %s, before the %s backoff", i+2, wait-time.Second, wait)
		}
		h.Clock.Advance(time.Second)
		h.Deliver()
		if n := len(h.TG.CallsOf("sendMessage")); n != before+1 {
			t.Fatalf("attempt %d: not retried after %s", i+2, wait)
		}
		wait = min(wait*2, engine.BackoffMax)
	}
	if wait != engine.BackoffMax {
		t.Fatalf("backoff did not reach the cap: %s", wait)
	}
}

func TestRefreshRotatesOldMessages(t *testing.T) {
	h := newHarness(t, nil)
	h.Ingest("nas-01", Batch(T0, []protocol.Snapshot{Snap("nas/disk", Obs("var", protocol.SeverityCritical, "/var full", "ops"))}, nil))
	h.Deliver()
	old := h.TG.CallsOf("sendMessage")[0].MessageID

	h.Clock.Advance(43 * time.Hour)
	if err := h.Engine.RefreshMessages(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(h.TG.Calls()); n != 1 {
		t.Fatalf("a young message was touched: %+v", h.TG.Calls())
	}
	h.Clock.Advance(time.Hour)
	if err := h.Engine.RefreshMessages(ctx); err != nil {
		t.Fatal(err)
	}
	sends := h.TG.CallsOf("sendMessage")
	if len(sends) != 2 || !sends[1].Silent {
		t.Fatalf("rotation must post a silent copy: %+v", sends)
	}
	if live := h.TG.Live(OpsChat); !slices.Equal(live, []int64{sends[1].MessageID}) {
		t.Fatalf("live after rotation: %v (old %d)", live, old)
	}
	// The new ID is stored: a later resolve deletes the new message.
	h.Ingest("nas-01", Batch(T0, []protocol.Snapshot{Snap("nas/disk")}, nil))
	h.Deliver()
	if live := h.TG.Live(OpsChat); len(live) != 0 {
		t.Fatalf("resolve after rotation left %v", live)
	}
}

func TestRefreshRotatesRowStuckInPendingUpdate(t *testing.T) {
	h := newHarness(t, nil)
	h.Ingest("nas-01", Batch(T0, []protocol.Snapshot{Snap("nas/disk", Obs("var", protocol.SeverityWarn, "/var at 91%", "ops"))}, nil))
	h.Deliver()
	old := h.TG.CallsOf("sendMessage")[0].MessageID

	// The title changes and every edit fails temporarily.
	h.Clock.Advance(time.Minute)
	h.Ingest("nas-01", Batch(T0, []protocol.Snapshot{Snap("nas/disk", Obs("var", protocol.SeverityWarn, "/var at 95%", "ops"))}, nil))
	h.TG.On("editMessageText", ServerError())
	h.Deliver()
	if n := len(h.TG.CallsOf("editMessageText")); n != 1 {
		t.Fatalf("edits: %d", n)
	}

	h.Clock.Set(T0.Add(44 * time.Hour))
	if err := h.Engine.RefreshMessages(ctx); err != nil {
		t.Fatal(err)
	}
	sends := h.TG.CallsOf("sendMessage")
	if len(sends) != 2 || !sends[1].Silent {
		t.Fatalf("the stuck row was not rotated: %+v", h.TG.Calls())
	}
	rotated := sends[1].MessageID
	if live := h.TG.Live(OpsChat); !slices.Equal(live, []int64{rotated}) {
		t.Fatalf("live: %v (old %d)", live, old)
	}
	if !strings.Contains(h.TG.LiveText(OpsChat, rotated), "95%") {
		t.Fatalf("the rotated copy shows stale content: %q", h.TG.LiveText(OpsChat, rotated))
	}
	// The pending update is then delivered to the new message.
	h.Deliver()
	edits := h.TG.CallsOf("editMessageText")
	if len(edits) < 2 || edits[len(edits)-1].MessageID != rotated {
		t.Fatalf("the pending update did not target the rotated message: %+v", edits)
	}
}

func dmsIssue(t *testing.T, h *Harness) []protocol.Issue {
	t.Helper()
	var out []protocol.Issue
	for _, is := range openIssues(t, h) {
		if is.SourceID == protocol.DeadMansSwitchSourceID("nas-01") {
			out = append(out, is)
		}
	}
	return out
}

func TestDeadMansSwitchOpensAfterMissedIntervalsAndResolvesOnHeartbeat(t *testing.T) {
	h := newHarness(t, nil)
	h.Ingest("nas-01", Batch(T0, nil, nil)) // interval 60s

	h.Clock.Set(T0.Add(179 * time.Second))
	if err := h.Engine.CheckDeadMansSwitch(ctx); err != nil {
		t.Fatal(err)
	}
	if is := dmsIssue(t, h); len(is) != 0 {
		t.Fatalf("DMS open before 3 intervals: %+v", is)
	}
	h.Clock.Set(T0.Add(180 * time.Second))
	if err := h.Engine.CheckDeadMansSwitch(ctx); err != nil {
		t.Fatal(err)
	}
	is := dmsIssue(t, h)
	if len(is) != 1 || is[0].Severity != protocol.SeverityCritical || is[0].Title != "NAS missed 3 heartbeats" ||
		is[0].Detail != "Last heartbeat at 2026-12-11T10:00:00Z" || !slices.Equal(is[0].RouteTags, []string{"ops"}) {
		t.Fatalf("DMS issue: %+v", is)
	}
	h.Deliver()
	sends := h.TG.CallsOf("sendMessage")
	if len(sends) != 1 || sends[0].ChatID != OpsChat || sends[0].Silent {
		t.Fatalf("DMS alert must be loud on the ops chat: %+v", sends)
	}

	// Repeated checks during the outage change nothing in Telegram.
	for i := range 5 {
		h.Clock.Advance(time.Duration(i+1) * time.Minute)
		if err := h.Engine.CheckDeadMansSwitch(ctx); err != nil {
			t.Fatal(err)
		}
		h.Deliver()
	}
	if n := len(h.TG.Calls()); n != 1 {
		t.Fatalf("message churn during the outage: %+v", h.TG.Calls())
	}

	// The agent is back: the heartbeat resolves the DMS at once.
	h.Ingest("nas-01", Batch(h.Clock.Now(), nil, nil))
	if is := dmsIssue(t, h); len(is) != 0 {
		t.Fatalf("DMS still open after a heartbeat: %+v", is)
	}
	h.Deliver()
	if dels := h.TG.CallsOf("deleteMessage"); len(dels) != 1 || dels[0].MessageID != sends[0].MessageID {
		t.Fatalf("deletes: %+v", dels)
	}
}

func TestDeadMansSwitchStartupGraceAndNeverSeenAgent(t *testing.T) {
	tg := NewTelegram(t)
	c := DefaultConfig(t, tg)
	clock := NewClock(T0)
	first := NewHarness(t, c, clock, tg)
	first.Ingest("nas-01", Batch(T0, nil, nil)) // interval 60s
	first.Store.Close()

	// The relay restarts 10 minutes later: nas-01 is long overdue, but the
	// grace of 3 intervals holds the alert back.
	clock.Set(T0.Add(10 * time.Minute))
	h := NewHarness(t, c, clock, tg)
	startAndStop(t, h)
	clock.Set(T0.Add(12*time.Minute + 59*time.Second))
	if err := h.Engine.CheckDeadMansSwitch(ctx); err != nil {
		t.Fatal(err)
	}
	if is := dmsIssue(t, h); len(is) != 0 {
		t.Fatalf("DMS opened inside the startup grace: %+v", is)
	}
	clock.Set(T0.Add(13 * time.Minute))
	if err := h.Engine.CheckDeadMansSwitch(ctx); err != nil {
		t.Fatal(err)
	}
	if is := dmsIssue(t, h); len(is) != 1 {
		t.Fatalf("DMS not open after the grace: %+v", is)
	}

	// pi-02 never sent a heartbeat: no alert, no DMS source, however late.
	clock.Advance(240 * time.Hour)
	if err := h.Engine.CheckDeadMansSwitch(ctx); err != nil {
		t.Fatal(err)
	}
	for _, is := range openIssues(t, h) {
		if is.SourceID == protocol.DeadMansSwitchSourceID("pi-02") {
			t.Fatalf("DMS for a never-seen agent: %+v", is)
		}
	}
	if slices.Contains(sourceIDs(t, h), protocol.DeadMansSwitchSourceID("pi-02")) {
		t.Fatal("DMS source created for a never-seen agent")
	}
}

// Issue #62: when the relay is an agent's primary (its heartbeats carry no
// active_endpoint), an agent that failed over while the relay was down
// returns only on its next recovery probe, so the startup grace covers the
// probe; when the relay is its fallback (heartbeats carry active_endpoint),
// the agent mirrors its next heartbeat and 3 intervals suffice.
func TestDeadMansSwitchStartupGraceCoversTheRecoveryProbeOnAPrimaryRelay(t *testing.T) {
	for name, tc := range map[string]struct {
		endpoint protocol.ActiveEndpoint
		probe    int
		grace    time.Duration
	}{
		"primary, probe reported":          {"", 60, 70 * time.Second}, // max(3 × 10s, 60s + 10s)
		"primary, short probe":             {"", 5, 30 * time.Second},
		"primary or older agent, no probe": {"", 0, 70 * time.Second}, // protocol.DefaultRecoveryProbeInterval
		"fallback, mirrored heartbeat":     {protocol.ActiveEndpointPrimary, 60, 30 * time.Second},
		"fallback, failed over":            {protocol.ActiveEndpointFallback, 600, 30 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			tg := NewTelegram(t)
			c := DefaultConfig(t, tg)
			clock := NewClock(T0)
			first := NewHarness(t, c, clock, tg)
			b := Batch(T0, nil, nil)
			b.Heartbeat.IntervalSec = 10
			b.Heartbeat.ActiveEndpoint = tc.endpoint
			b.Heartbeat.RecoveryProbeSec = tc.probe
			first.Ingest("nas-01", b)
			first.Store.Close()

			restart := T0.Add(10 * time.Minute) // nas-01 is long overdue
			clock.Set(restart)
			h := NewHarness(t, c, clock, tg)
			startAndStop(t, h)
			clock.Set(restart.Add(tc.grace - time.Second))
			if err := h.Engine.CheckDeadMansSwitch(ctx); err != nil {
				t.Fatal(err)
			}
			if is := dmsIssue(t, h); len(is) != 0 {
				t.Fatalf("DMS opened %s after the restart, inside the grace of %s", tc.grace-time.Second, tc.grace)
			}
			clock.Set(restart.Add(tc.grace))
			if err := h.Engine.CheckDeadMansSwitch(ctx); err != nil {
				t.Fatal(err)
			}
			if is := dmsIssue(t, h); len(is) != 1 {
				t.Fatalf("DMS not open after the grace of %s: %+v", tc.grace, is)
			}
		})
	}
}

func TestStartupRetainsReroutesAndResolvesDisabledSources(t *testing.T) {
	tg := NewTelegram(t)
	c := DefaultConfig(t, tg)
	clock := NewClock(T0)
	first := NewHarness(t, c, clock, tg)
	first.Ingest("nas-01", Batch(T0, []protocol.Snapshot{
		Snap("nas/disk", Obs("var", protocol.SeverityWarn, "/var at 91%", "ops")),
		Snap("nas/smart", Obs("sda", protocol.SeverityWarn, "sda reallocated sectors")),
	}, nil))
	first.Deliver()
	opsMsg := tg.Live(OpsChat)
	defMsg := tg.Live(DefaultChat)
	if len(opsMsg) != 1 || len(defMsg) != 1 {
		t.Fatalf("setup: ops %v default %v", opsMsg, defMsg)
	}
	first.Store.Close()

	// Restart with ops routed to a new chat and nas/smart disabled.
	const newOps = int64(-300)
	c.Telegram.Routes = map[string]int64{"ops": newOps}
	c.DisabledSources = []string{"nas/smart"}
	clock.Advance(time.Minute)
	h := NewHarness(t, c, clock, tg)
	runCtx, stop := context.WithCancel(ctx)
	if err := h.Engine.Start(runCtx); err != nil {
		t.Fatal(err)
	}
	// The startup steps ran before Start returned.
	if is := openIssues(t, h); len(is) != 1 || is[0].SourceID != "nas/disk" {
		t.Fatalf("nas/smart's issue must resolve at startup: %+v", is)
	}
	// The delivery loop's first pass posts to the new chat and deletes the
	// disabled source's message. The old ops chat's sink is gone, so its
	// message is left alone.
	Eventually(t, "startup deliveries", func() bool {
		return len(tg.Live(newOps)) == 1 && len(tg.Live(DefaultChat)) == 0
	})
	stop()
	h.Engine.Wait()
	if live := tg.Live(OpsChat); !slices.Equal(live, opsMsg) {
		t.Fatalf("message of the removed sink changed: %v", live)
	}
	for _, call := range tg.Calls() {
		if call.ChatID == OpsChat && call.Method != "sendMessage" {
			t.Fatalf("call to the removed sink: %+v", call)
		}
	}
}

func TestLoopsRunOnTicksAndStopGracefully(t *testing.T) {
	h := newHarness(t, nil)
	runCtx, stop := context.WithCancel(ctx)
	if err := h.Engine.Start(runCtx); err != nil {
		t.Fatal(err)
	}
	if err := h.Engine.Start(runCtx); err == nil {
		t.Fatal("second Start succeeded")
	}
	// Ingest wakes the delivery loop.
	h.Ingest("nas-01", Batch(T0, []protocol.Snapshot{Snap("nas/disk", Obs("var", protocol.SeverityWarn, "/var at 91%"))}, nil))
	h.WaitDelivered("delivery after ingest", 1)

	// A DMS tick after the outage opens the DMS, which the delivery loop
	// posts.
	h.Clock.Advance(10 * time.Minute)
	h.Tickers.Tick(t, engine.LoopDMS)
	h.WaitDelivered("DMS alert", 2)
	if live := h.TG.Live(OpsChat); len(live) != 1 {
		t.Fatalf("DMS alert not on the ops chat: %v", live)
	}

	// A refresh tick 44h later rotates both messages.
	h.Clock.Advance(44 * time.Hour)
	h.Tickers.Tick(t, engine.LoopRefresh)
	Eventually(t, "rotation", func() bool { return len(h.TG.CallsOf("deleteMessage")) == 2 })
	h.Tickers.Tick(t, engine.LoopPrune)

	stop()
	done := make(chan struct{})
	go func() { h.Engine.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Wait did not return after cancel")
	}
	for _, loop := range []string{engine.LoopDelivery, engine.LoopRefresh, engine.LoopDMS, engine.LoopPrune} {
		if !h.Tickers.Stopped(loop) {
			t.Errorf("ticker of %s not stopped", loop)
		}
	}
}

func TestPruneUsesRetention(t *testing.T) {
	h := newHarness(t, nil)
	h.Ingest("nas-01", Batch(T0, []protocol.Snapshot{Snap("nas/disk", Obs("var", protocol.SeverityWarn, "x"))},
		[]protocol.MetricSample{metric("nas/disk", T0)}))
	h.Clock.Advance(time.Minute)
	h.Ingest("nas-01", Batch(T0, []protocol.Snapshot{Snap("nas/disk")}, nil))
	// The open was never delivered, so the resolve dropped its sink row and
	// nothing holds the occurrence back from pruning.
	h.Clock.Set(T0.Add(8 * 24 * time.Hour))
	if err := h.Engine.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	res, err := h.Engine.Issues(ctx, string(ProjectID), api.IssueQuery{ResolvedLimit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Issues) != 0 {
		t.Fatalf("resolved issue older than 7 days kept: %+v", res.Issues)
	}
	if n := nodeStatus(t, h, "nas-01"); len(n.Latest) != 0 {
		t.Fatalf("metrics older than 48h kept: %+v", n.Latest)
	}
}

func TestReadMethodsRejectOtherProjectsAndUnknownNodes(t *testing.T) {
	h := newHarness(t, nil)
	if _, err := h.Engine.Nodes(ctx, "other"); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("other project: %v", err)
	}
	if _, err := h.Engine.NodeMetrics(ctx, string(ProjectID), "ghost", api.WindowQuery{Range: api.Range1h}); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("unknown node: %v", err)
	}
	m, err := h.Engine.NodeMetrics(ctx, string(ProjectID), "nas-01", api.WindowQuery{Range: api.Range1h})
	if err != nil || m.NodeID != "nas-01" {
		t.Fatalf("metrics: %+v %v", m, err)
	}
	if p := h.Engine.Projects(); len(p.Projects) != 1 || p.Projects[0].ID != ProjectID || p.Projects[0].Role != api.RoleOwner {
		t.Fatalf("projects: %+v", p)
	}
}

// await returns what c delivers, failing after a generous deadline (the
// deadline only guards against a hang; nothing waits on it).
func await[T any](t *testing.T, what string, c <-chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		var zero T
		return zero
	}
}

func TestStartupResolvesDisabledSourceLeftOpenByACrash(t *testing.T) {
	tg := NewTelegram(t)
	c := DefaultConfig(t, tg)
	clock := NewClock(T0)
	first := NewHarness(t, c, clock, tg)
	first.Ingest("nas-01", Batch(T0, []protocol.Snapshot{Snap("nas/smart", Obs("sda", protocol.SeverityWarn, "sda reallocated sectors"))}, nil))
	// A start with nas/smart disabled commits the flag, then crashes before
	// it resolves the source's issue.
	if _, err := first.Store.SyncDisabledSources(ctx, []protocol.SourceID{"nas/smart"}); err != nil {
		t.Fatal(err)
	}
	first.Store.Close()

	c.DisabledSources = []string{"nas/smart"}
	h := NewHarness(t, c, clock, tg)
	startAndStop(t, h)
	if is := openIssues(t, h); len(is) != 0 {
		t.Fatalf("the disabled source's issue survived the restart: %+v", is)
	}
}

func TestStartupResolvesSourcesOfRemovedAgents(t *testing.T) {
	tg := NewTelegram(t)
	c := DefaultConfig(t, tg)
	clock := NewClock(T0)
	first := NewHarness(t, c, clock, tg)
	first.Ingest("pi-02", Batch(T0, []protocol.Snapshot{Snap("pi/temp", Obs("cpu", protocol.SeverityWarn, "CPU at 80°C"))}, nil))
	first.Ingest("nas-01", Batch(T0, []protocol.Snapshot{Snap("nas/disk", Obs("var", protocol.SeverityWarn, "/var at 91%"))}, nil))
	first.Store.Close()

	c.Agents = slices.DeleteFunc(c.Agents, func(a Agent) bool { return a.ID == "pi-02" })
	h := NewHarness(t, c, clock, tg)
	startAndStop(t, h)
	is := openIssues(t, h)
	if len(is) != 1 || is[0].SourceID != "nas/disk" {
		t.Fatalf("want only nas/disk open (pi-02 is gone and can never resolve pi/temp): %+v", is)
	}
}

func TestHungSinkGetsOneCallPerPass(t *testing.T) {
	tg := NewTelegram(t)
	tg.ClientTimeout = 100 * time.Millisecond
	h := NewHarness(t, DefaultConfig(t, tg), NewClock(T0), tg)
	h.Ingest("nas-01", Batch(T0, []protocol.Snapshot{
		Snap("nas/disk", Obs("a", protocol.SeverityWarn, "A", "ops"), Obs("b", protocol.SeverityWarn, "B", "ops"), Obs("c", protocol.SeverityWarn, "C", "ops")),
		Snap("nas/smart", Obs("sda", protocol.SeverityWarn, "sda", "ops")),
	}, nil))
	entered, _ := tg.Hold("sendMessage") // the Bot API accepts but never answers

	// Four deliveries in two scopes are due; after the first times out the
	// sink is paused, so the pass holds each scope lock for one timeout.
	h.Deliver()
	await(t, "the first send", entered)
	if n := len(entered); n != 0 {
		t.Fatalf("a hung sink got %d more calls in the same pass", n)
	}
	h.Clock.Advance(engine.BackoffBase - time.Second)
	h.Deliver()
	if n := len(entered); n != 0 {
		t.Fatalf("a paused sink got %d calls", n)
	}
	h.Clock.Advance(time.Second)
	h.Deliver()
	await(t, "the probe after the pause", entered)
	if n := len(entered); n != 0 {
		t.Fatalf("the next pass made %d extra calls", n)
	}
}

func TestRefreshPausesHungSink(t *testing.T) {
	tg := NewTelegram(t)
	tg.ClientTimeout = 100 * time.Millisecond
	h := NewHarness(t, DefaultConfig(t, tg), NewClock(T0), tg)
	h.Ingest("nas-01", Batch(T0, []protocol.Snapshot{
		Snap("nas/disk", Obs("a", protocol.SeverityWarn, "A", "ops"), Obs("b", protocol.SeverityWarn, "B", "ops")),
		Snap("nas/smart", Obs("sda", protocol.SeverityWarn, "sda", "ops")),
	}, nil))
	h.Deliver()
	if live := tg.Live(OpsChat); len(live) != 3 {
		t.Fatalf("setup: live %v", live)
	}
	h.Clock.Advance(44 * time.Hour)
	entered, _ := tg.Hold("sendMessage")
	if err := h.Engine.RefreshMessages(ctx); err == nil {
		t.Fatal("a failed rotation was not reported")
	}
	await(t, "the first rotation", entered)
	if n := len(entered); n != 0 {
		t.Fatalf("a hung sink got %d more rotation calls in the same pass", n)
	}
}

// Issue #35 item 3: the connection drops in the middle of a rotation,
// either on the post of the copy or on the delete of the old message. The
// pass reports the failure and pauses the sink (no further call to it),
// the stored message stays the old one and is the only live message (a
// failed delete rolls the copy back), and once the pause ends the next
// pass completes the rotation.
func TestRefreshSurvivesADroppedConnection(t *testing.T) {
	for _, method := range []string{"sendMessage", "deleteMessage"} {
		t.Run(method, func(t *testing.T) {
			h := newHarness(t, nil)
			h.Ingest("nas-01", Batch(T0, []protocol.Snapshot{
				Snap("nas/disk", Obs("a", protocol.SeverityWarn, "A", "ops"), Obs("b", protocol.SeverityWarn, "B", "ops")),
			}, nil))
			h.Deliver()
			sc := reconciler.Scope{Project: ProjectID, Source: "nas/disk"}
			before, err := h.Store.RefreshCandidates(ctx, &sc)
			if err != nil || len(before) != 2 {
				t.Fatalf("setup: %v %v", before, err)
			}
			calls := len(h.TG.Calls())

			h.Clock.Advance(44 * time.Hour)
			h.TG.On(method, HangUp())
			if err := h.Engine.RefreshMessages(ctx); err == nil {
				t.Fatal("a rotation cut off by a dropped connection was not reported")
			}
			wantCalls := 1 // the post that hung up
			if method == "deleteMessage" {
				wantCalls = 3 // post, the delete that hung up, the rollback delete
			}
			if n := len(h.TG.Calls()) - calls; n != wantCalls {
				t.Fatalf("the pass made %d calls, want %d (the sink must be paused after the drop): %+v", n, wantCalls, h.TG.Calls()[calls:])
			}
			after, err := h.Store.RefreshCandidates(ctx, &sc)
			if err != nil {
				t.Fatal(err)
			}
			same := func(a, b store.RefreshCandidate) bool {
				return a.Key == b.Key && a.MessageID == b.MessageID && a.PostedAt.Equal(b.PostedAt)
			}
			if !slices.EqualFunc(after, before, same) {
				t.Fatalf("stored messages changed by the failed rotation:\n got %+v\nwant %+v", after, before)
			}
			var stored []int64
			for _, c := range before {
				id, err := strconv.ParseInt(string(c.MessageID), 10, 64)
				if err != nil {
					t.Fatalf("stored message ID %q: %v", c.MessageID, err)
				}
				stored = append(stored, id)
			}
			slices.Sort(stored)
			if live := h.TG.Live(OpsChat); !slices.Equal(live, stored) {
				t.Fatalf("live messages %v, want exactly the stored ones %v", live, stored)
			}

			h.Clock.Advance(engine.BackoffBase)
			if err := h.Engine.RefreshMessages(ctx); err != nil {
				t.Fatalf("rotation after the pause: %v", err)
			}
			after, err = h.Store.RefreshCandidates(ctx, &sc)
			if err != nil {
				t.Fatal(err)
			}
			var rotated []int64
			for _, c := range after {
				if !c.PostedAt.Equal(h.Clock.Now()) {
					t.Fatalf("%s not rotated after the pause: %+v", c.Key.IssueID, c)
				}
				id, err := strconv.ParseInt(string(c.MessageID), 10, 64)
				if err != nil {
					t.Fatalf("stored message ID %q: %v", c.MessageID, err)
				}
				rotated = append(rotated, id)
			}
			slices.Sort(rotated)
			if live := h.TG.Live(OpsChat); !slices.Equal(live, rotated) {
				t.Fatalf("live messages %v after the rotation, want the stored copies %v", live, rotated)
			}
		})
	}
}

func TestRefreshRepostsAnInvalidStoredMessageID(t *testing.T) {
	h := newHarness(t, nil)
	h.Ingest("nas-01", Batch(T0, []protocol.Snapshot{
		Snap("nas/disk", Obs("a", protocol.SeverityWarn, "A", "ops"), Obs("b", protocol.SeverityWarn, "B", "ops")),
	}, nil))
	h.Deliver()
	sc := reconciler.Scope{Project: ProjectID, Source: "nas/disk"}
	cands, err := h.Store.RefreshCandidates(ctx, &sc)
	if err != nil || len(cands) != 2 {
		t.Fatalf("setup: %v %v", cands, err)
	}
	bad := cands[0]
	l, ok, err := h.Store.ClaimRefresh(ctx, bad.Key)
	if !ok || err != nil {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if res, err := h.Store.CommitRefresh(ctx, l, "garbage", bad.PostedAt); !res.Swapped || err != nil {
		t.Fatalf("corrupt the stored ID: %+v %v", res, err)
	}
	h.Clock.Advance(44 * time.Hour)
	if err := h.Engine.RefreshMessages(ctx); err != nil {
		t.Fatalf("an unparsable stored ID must be re-posted, not fail: %v", err)
	}
	cands, err = h.Store.RefreshCandidates(ctx, &sc)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cands {
		if c.MessageID == "garbage" || !c.PostedAt.Equal(h.Clock.Now()) {
			t.Fatalf("%s not replaced in this pass (sink paused?): %q posted %v", c.Key.IssueID, c.MessageID, c.PostedAt)
		}
	}
}

func TestAdminTokenChangeEndsSessions(t *testing.T) {
	for name, cleanup := range map[string]func(*Harness){
		"start": func(h *Harness) {
			runCtx, stop := context.WithCancel(ctx)
			if err := h.Engine.Start(runCtx); err != nil {
				t.Fatal(err)
			}
			stop()
			h.Engine.Wait()
		},
		"prune": func(h *Harness) {
			if err := h.Engine.Prune(ctx); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			tg := NewTelegram(t)
			c := DefaultConfig(t, tg)
			clock := NewClock(T0)
			old := NewHarness(t, c, clock, tg)
			s, err := old.Engine.CreateSession(ctx)
			if err != nil {
				t.Fatal(err)
			}
			old.Store.Close()

			rotated := c
			rotated.AdminToken = "rotated-admin-token-0123"
			h := NewHarness(t, rotated, clock, tg)
			if ok, err := h.Engine.SessionValid(ctx, s.Token); err != nil || ok {
				t.Fatalf("session of the old admin token valid after rotation: %v %v", ok, err)
			}
			cleanup(h)
			h.Store.Close()

			// Back on the old token the session is gone, not just hidden.
			back := NewHarness(t, c, clock, tg)
			if ok, err := back.Engine.SessionValid(ctx, s.Token); err != nil || ok {
				t.Fatalf("%s kept the old admin token's session: %v %v", name, ok, err)
			}
		})
	}
}

func TestSessionsExpireAndArePruned(t *testing.T) {
	h := newHarness(t, nil)
	a, err := h.Engine.CreateSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := h.Engine.CreateSession(ctx)
	if len(a.Token) != 43 || a.Token == b.Token || strings.ContainsAny(a.Token, "+/=") {
		t.Fatalf("want distinct 32-byte base64url tokens, got %q and %q", a.Token, b.Token)
	}
	if !a.ExpiresAt.Equal(T0.Add(engine.SessionTTL)) {
		t.Fatalf("expires at %s", a.ExpiresAt)
	}
	if ok, err := h.Engine.SessionValid(ctx, a.Token); err != nil || !ok {
		t.Fatalf("new session invalid: %v", err)
	}
	if err := h.Engine.DeleteSession(ctx, b.Token); err != nil {
		t.Fatal(err)
	}
	if ok, _ := h.Engine.SessionValid(ctx, b.Token); ok {
		t.Fatal("deleted session still valid")
	}
	h.Clock.Advance(engine.SessionTTL)
	if ok, _ := h.Engine.SessionValid(ctx, a.Token); ok {
		t.Fatal("session valid after SessionTTL")
	}
	if err := h.Engine.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := h.Store.PruneSessions(ctx, h.Clock.Now()); err != nil || n != 0 {
		t.Fatalf("the prune loop left %d expired sessions (%v)", n, err)
	}
}
