package engine_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/engine"
	. "github.com/zeroaggro/zeroaggro/internal/relay/engine/enginetest"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Cloud reachability (issue #127): agents that keep delivering data to their
// fallback (this relay) for their recovery probe interval plus 2 heartbeat
// intervals (3 min here: interval 60s, default probe 60s) open one
// aggregated critical issue.

// The sources nas-01 and pi-02 report.
const nasSrc, piSrc protocol.SourceID = "nas/ok", "pi/ok"

// onFallback is a failed-over batch with a snapshot of src an agent sends
// the relay at now.
func onFallback(now time.Time, src protocol.SourceID) protocol.Batch {
	return stamped(Batch(now, []protocol.Snapshot{Snap(src)}, nil), protocol.ActiveEndpointFallback)
}

// fallbackHeartbeat is a batch without data stamped "fallback": the mirror
// of an agent whose primary holds no data of it yet, or a failed-over agent
// whose collectors deliver nothing.
func fallbackHeartbeat(now time.Time) protocol.Batch {
	return stamped(Batch(now, nil, nil), protocol.ActiveEndpointFallback)
}

// failOver has the agent deliver src to the relay every minute from the
// clock's now for d, ending at now+d.
func failOver(h *Harness, agent string, src protocol.SourceID, d time.Duration) {
	end := h.Clock.Now().Add(d)
	for {
		h.Ingest(protocol.AgentID(agent), onFallback(h.Clock.Now(), src))
		if !h.Clock.Now().Before(end) {
			return
		}
		h.Clock.Advance(min(time.Minute, end.Sub(h.Clock.Now())))
	}
}

func cloudIssues(t *testing.T, h *Harness) []protocol.Issue {
	t.Helper()
	var out []protocol.Issue
	for _, is := range openIssues(t, h) {
		if is.SourceID == engine.CloudReachabilitySourceID {
			out = append(out, is)
		}
	}
	return out
}

func checkCloud(t *testing.T, h *Harness) {
	t.Helper()
	if err := h.Engine.CheckCloudReachability(ctx); err != nil {
		t.Fatal(err)
	}
}

// callsSince returns the Telegram calls after the first n.
func callsSince(h *Harness, n int) []Call { return h.TG.Calls()[n:] }

func TestCloudUnreachableOpensAfterGraceAggregatesAndResolvesSilently(t *testing.T) {
	h := newHarness(t, nil)
	// nas-01 fails over at T0 and keeps delivering here.
	failOver(h, "nas-01", nasSrc, 179*time.Second)
	checkCloud(t, h)
	if is := cloudIssues(t, h); len(is) != 0 {
		t.Fatalf("open inside the grace: %+v", is)
	}
	h.Clock.Set(T0.Add(180 * time.Second))
	h.Ingest("nas-01", onFallback(h.Clock.Now(), nasSrc))
	checkCloud(t, h)
	is := cloudIssues(t, h)
	if len(is) != 1 || is[0].Severity != protocol.SeverityCritical || is[0].Title != "ZeroAggro Cloud unreachable" ||
		is[0].StableKey != engine.CloudUnreachableStableKey ||
		is[0].Detail != "1 agent delivers to this relay instead of ZeroAggro Cloud:\nNAS since 2026-12-11T10:00:00Z" {
		t.Fatalf("cloud issue after the grace: %+v", is)
	}
	h.Deliver()
	sends := h.TG.CallsOf("sendMessage")
	if len(sends) != 1 || sends[0].ChatID != DefaultChat || sends[0].Silent || !strings.Contains(sends[0].Text, "ZeroAggro Cloud unreachable") {
		t.Fatalf("want one loud page to the default chat, got %+v", sends)
	}
	page := sends[0]

	// A steady outage changes nothing.
	n := len(h.TG.Calls())
	for range 3 {
		h.Clock.Advance(time.Minute)
		h.Ingest("nas-01", onFallback(h.Clock.Now(), nasSrc))
		checkCloud(t, h)
		h.Deliver()
	}
	if c := callsSince(h, n); len(c) != 0 {
		t.Fatalf("a steady outage touched Telegram: %+v", c)
	}

	// pi-02 fails over too: once past its grace it joins the same issue,
	// with a silent edit.
	piSince := h.Clock.Now().Add(time.Minute)
	for range 4 {
		h.Clock.Advance(time.Minute)
		h.Ingest("nas-01", onFallback(h.Clock.Now(), nasSrc))
		h.Ingest("pi-02", onFallback(h.Clock.Now(), piSrc))
	}
	checkCloud(t, h)
	if is := cloudIssues(t, h); len(is) != 1 || !strings.HasPrefix(is[0].Detail, "2 agents deliver") ||
		!strings.Contains(is[0].Detail, "\npi-02 since "+piSince.Format(time.RFC3339)) {
		t.Fatalf("after pi-02 failed over: %+v", is)
	}
	h.Deliver()
	for _, c := range callsSince(h, n) {
		if c.Method != "editMessageText" || c.MessageID != page.MessageID {
			t.Fatalf("a second agent must only edit the page, got %+v", callsSince(h, n))
		}
	}
	if s := h.TG.CallsOf("sendMessage"); len(s) != 1 {
		t.Fatalf("a second agent sent a new message: %+v", s)
	}

	// Both return to the cloud: their mirrors say "primary", and the issue
	// resolves silently once the last one is back.
	h.Clock.Advance(time.Minute)
	h.Ingest("nas-01", mirror(h.Clock.Now()))
	h.Ingest("pi-02", onFallback(h.Clock.Now(), piSrc))
	checkCloud(t, h)
	if is := cloudIssues(t, h); len(is) != 1 || !strings.HasPrefix(is[0].Detail, "1 agent delivers") {
		t.Fatalf("with only pi-02 left: %+v", is)
	}
	h.Deliver()
	n = len(h.TG.Calls())
	h.Clock.Advance(time.Minute)
	h.Ingest("pi-02", mirror(h.Clock.Now()))
	checkCloud(t, h)
	if is := cloudIssues(t, h); len(is) != 0 {
		t.Fatalf("still open after every agent is back: %+v", is)
	}
	h.Deliver()
	if c := callsSince(h, n); len(c) != 1 || c[0].Method != "deleteMessage" || c[0].MessageID != page.MessageID {
		t.Fatalf("the resolve must only delete the page, got %+v", c)
	}
	// Resolved stays resolved; a later check writes nothing.
	n = len(h.TG.Calls())
	h.Clock.Advance(time.Minute)
	checkCloud(t, h)
	h.Deliver()
	if c := callsSince(h, n); len(c) != 0 {
		t.Fatalf("a check after the resolve touched Telegram: %+v", c)
	}
}

// Only data delivered to the relay proves a failover: a stamp on heartbeats
// alone, a short outage the agent rides out until its recovery probe, and
// two runs split by the agent's death never page.
func TestCloudUnreachableNeedsAFailoverThatLasts(t *testing.T) {
	h := newHarness(t, nil)
	check := func(what string) {
		t.Helper()
		checkCloud(t, h)
		if is := cloudIssues(t, h); len(is) != 0 {
			t.Fatalf("%s opened the issue: %+v", what, is)
		}
	}
	// nas-01's primary holds no data of it (no collector): its mirrors say
	// "fallback" forever.
	for range 10 {
		h.Ingest("nas-01", fallbackHeartbeat(h.Clock.Now()))
		check("a heartbeat-only fallback stamp")
		h.Clock.Advance(time.Minute)
	}
	// One failed-over batch, then only heartbeats (collectors failing).
	h.Ingest("nas-01", onFallback(h.Clock.Now(), nasSrc))
	for range 10 {
		h.Clock.Advance(time.Minute)
		h.Ingest("nas-01", fallbackHeartbeat(h.Clock.Now()))
		check("a single failed-over batch")
	}
	// The cloud restarts: nas-01 delivers here until its recovery probe
	// finds the cloud back, 2 minutes at most.
	h.Ingest("nas-01", mirror(h.Clock.Now()))
	failOver(h, "nas-01", nasSrc, 2*time.Minute)
	check("a cloud restart")
	h.Clock.Advance(time.Minute)
	h.Ingest("nas-01", mirror(h.Clock.Now()))
	check("a cloud restart")
	// Two short runs split by a silence the relay saw as the agent's death
	// do not add up.
	failOver(h, "nas-01", nasSrc, 2*time.Minute)
	h.Clock.Advance(4 * time.Minute)
	check("a dead agent")
	failOver(h, "nas-01", nasSrc, 2*time.Minute)
	check("two runs split by the agent's death")
}

// An agent whose primary refuses its protocol version (failover_reason
// "upgrade_required", issue #115) is not cut off from the cloud: however
// long it delivers here, the issue does not open for it. Once its primary
// is unreachable instead (no reason), it counts after its full grace.
func TestCloudUnreachableIgnoresAnAgentRefusedByItsPrimary(t *testing.T) {
	h := newHarness(t, nil)
	refused := func(now time.Time, reason protocol.FailoverReason) protocol.Batch {
		b := onFallback(now, nasSrc)
		b.Heartbeat.FailoverReason = reason
		return b
	}
	for range 10 {
		h.Ingest("nas-01", refused(h.Clock.Now(), protocol.FailoverReasonUpgradeRequired))
		checkCloud(t, h)
		if is := cloudIssues(t, h); len(is) != 0 {
			t.Fatalf("a refused agent opened the issue: %+v", is)
		}
		h.Clock.Advance(time.Minute)
	}
	// The primary goes away: an ordinary failover, a new run.
	for range 3 {
		h.Ingest("nas-01", refused(h.Clock.Now(), ""))
		checkCloud(t, h)
		if is := cloudIssues(t, h); len(is) != 0 {
			t.Fatalf("the outage paged before its grace: %+v", is)
		}
		h.Clock.Advance(time.Minute)
	}
	h.Ingest("nas-01", refused(h.Clock.Now(), ""))
	checkCloud(t, h)
	if is := cloudIssues(t, h); len(is) != 1 {
		t.Fatalf("after the outage's grace: %d issues, want 1", len(is))
	}
	// A reason the relay does not know counts like none: the run starts
	// afresh, and the issue opens again after its grace.
	h.Ingest("nas-01", mirror(h.Clock.Now()))
	checkCloud(t, h)
	for range 4 {
		h.Clock.Advance(time.Minute)
		h.Ingest("nas-01", refused(h.Clock.Now(), "maintenance_2027"))
	}
	checkCloud(t, h)
	if is := cloudIssues(t, h); len(is) != 1 {
		t.Fatalf("an unknown reason: %d issues, want 1", len(is))
	}
}

func TestCloudUnreachableIgnoresPrimaryRoleAndDeadAgents(t *testing.T) {
	h := newHarness(t, nil)
	// pi-02 has the relay as its primary: its batches carry no stamp.
	h.Ingest("pi-02", Batch(T0, []protocol.Snapshot{Snap(piSrc)}, nil))
	// nas-01 sends a mirror before the cloud holds its snapshots
	// ("fallback"), then delivers there: a blip that never pages.
	h.Ingest("nas-01", fallbackHeartbeat(T0))
	h.Clock.Set(T0.Add(time.Minute))
	h.Ingest("nas-01", mirror(h.Clock.Now()))
	for range 5 {
		h.Clock.Advance(time.Minute)
		h.Ingest("pi-02", Batch(h.Clock.Now(), []protocol.Snapshot{Snap(piSrc)}, nil))
		h.Ingest("nas-01", mirror(h.Clock.Now()))
		checkCloud(t, h)
	}
	if is := cloudIssues(t, h); len(is) != 0 {
		t.Fatalf("opened without an agent on fallback: %+v", is)
	}
	for _, src := range sourceIDs(t, h) {
		if src == engine.CloudReachabilitySourceID {
			t.Fatal("the source was created without an issue")
		}
	}

	// nas-01 fails over and the issue opens; then nas-01 dies. Its
	// Dead-Man's-Switch pages for it, and the cloud issue resolves: a dead
	// agent says nothing about the cloud.
	failOver(h, "nas-01", nasSrc, 3*time.Minute)
	checkCloud(t, h)
	if is := cloudIssues(t, h); len(is) != 1 {
		t.Fatalf("not open for nas-01: %+v", is)
	}
	h.Clock.Advance(3 * time.Minute)
	if err := h.Engine.CheckDeadMansSwitch(ctx); err != nil {
		t.Fatal(err)
	}
	checkCloud(t, h)
	if is := dmsIssue(t, h); len(is) != 1 {
		t.Fatalf("nas-01's DMS: %+v", is)
	}
	if is := cloudIssues(t, h); len(is) != 0 {
		t.Fatalf("open for a dead agent: %+v", is)
	}
	// Its death ended its run: back on the relay, it needs the grace again.
	failOver(h, "nas-01", nasSrc, 2*time.Minute)
	checkCloud(t, h)
	if is := cloudIssues(t, h); len(is) != 0 {
		t.Fatalf("a dead agent's old run counted after it came back: %+v", is)
	}
	failOver(h, "nas-01", nasSrc, time.Minute)
	checkCloud(t, h)
	if is := cloudIssues(t, h); len(is) != 1 {
		t.Fatalf("not open once the new run passed the grace: %+v", is)
	}
}

// A silence shorter than the Dead-Man's-Switch (an agent reboot) keeps the
// run: the page stays as it is, with no delete and no second page.
func TestCloudUnreachableSurvivesAnAgentReboot(t *testing.T) {
	h := newHarness(t, nil)
	failOver(h, "nas-01", nasSrc, 3*time.Minute)
	checkCloud(t, h)
	h.Deliver()
	n := len(h.TG.Calls())
	if s := h.TG.CallsOf("sendMessage"); len(s) != 1 {
		t.Fatalf("page: %+v", s)
	}
	for range 10 { // 150 s of silence, checked every 15 s
		h.Clock.Advance(15 * time.Second)
		checkCloud(t, h)
	}
	failOver(h, "nas-01", nasSrc, 5*time.Minute)
	checkCloud(t, h)
	h.Deliver()
	if is := cloudIssues(t, h); len(is) != 1 || !strings.Contains(is[0].Detail, "NAS since 2026-12-11T10:00:00Z") {
		t.Fatalf("after the reboot: %+v", is)
	}
	if c := callsSince(h, n); len(c) != 0 {
		t.Fatalf("the reboot touched the page: %+v", c)
	}
}

func TestCloudUnreachableSurvivesARelayRestart(t *testing.T) {
	tg := NewTelegram(t)
	c := DefaultConfig(t, tg)
	clock := NewClock(T0)
	first := NewHarness(t, c, clock, tg)
	failOver(first, "nas-01", nasSrc, 3*time.Minute)
	if err := first.Engine.CheckCloudReachability(ctx); err != nil {
		t.Fatal(err)
	}
	first.Deliver()
	if s := tg.CallsOf("sendMessage"); len(s) != 1 || s[0].Silent {
		t.Fatalf("page before the restart: %+v", s)
	}
	first.Store.Close()

	// The relay restarts 10 minutes later, while the cloud is still down:
	// nas-01 is overdue until it reaches the relay again, so the startup
	// (and its first checks) leave the issue open.
	clock.Set(T0.Add(13 * time.Minute))
	h := NewHarness(t, c, clock, tg)
	startAndStop(t, h)
	n := len(tg.Calls())
	clock.Advance(30 * time.Second)
	checkCloud(t, h)
	h.Deliver()
	if is := cloudIssues(t, h); len(is) != 1 {
		t.Fatalf("resolved by the restart: %+v", openIssues(t, h))
	}
	// nas-01 is back on the relay, still failed over: the outage goes on
	// under the same page and the same run.
	failOver(h, "nas-01", nasSrc, 5*time.Minute)
	checkCloud(t, h)
	h.Deliver()
	if is := cloudIssues(t, h); len(is) != 1 || !strings.Contains(is[0].Detail, "NAS since 2026-12-11T10:00:00Z") {
		t.Fatalf("after the restart: %+v", is)
	}
	if c := callsSince(h, n); len(c) != 0 {
		t.Fatalf("the restart touched the page: %+v", c)
	}

	// Past the startup grace with nas-01 dead, the issue resolves.
	clock.Advance(10 * time.Minute)
	checkCloud(t, h)
	if is := cloudIssues(t, h); len(is) != 0 {
		t.Fatalf("open for a dead agent after the grace: %+v", is)
	}
}

// An agent that collects less often than it sends heartbeats: after a relay
// restart longer than its Dead-Man's-Switch, its heartbeats come back before
// its next data. The page stays as it is through the restart and after it.
func TestCloudUnreachableRelayRestartWithASlowCollector(t *testing.T) {
	tg := NewTelegram(t)
	c := DefaultConfig(t, tg)
	clock := NewClock(T0)
	first := NewHarness(t, c, clock, tg)
	// Heartbeats every minute, data every 5 minutes.
	tick := func(h *Harness, minute int) {
		if minute%5 == 0 {
			h.Ingest("nas-01", onFallback(clock.Now(), nasSrc))
		} else {
			h.Ingest("nas-01", fallbackHeartbeat(clock.Now()))
		}
	}
	for minute := 0; minute <= 5; minute++ {
		clock.Set(T0.Add(time.Duration(minute) * time.Minute))
		tick(first, minute)
	}
	if err := first.Engine.CheckCloudReachability(ctx); err != nil {
		t.Fatal(err)
	}
	first.Deliver()
	if s := tg.CallsOf("sendMessage"); len(s) != 1 {
		t.Fatalf("page before the restart: %+v", s)
	}
	first.Store.Close()

	// The relay is down from minute 5 to 9.
	clock.Set(T0.Add(9 * time.Minute))
	h := NewHarness(t, c, clock, tg)
	startAndStop(t, h)
	n := len(tg.Calls())
	for minute := 9; minute <= 25; minute++ {
		clock.Set(T0.Add(time.Duration(minute)*time.Minute + 30*time.Second))
		tick(h, minute)
		checkCloud(t, h)
		h.Deliver()
		if is := cloudIssues(t, h); len(is) != 1 || !strings.Contains(is[0].Detail, "NAS since 2026-12-11T10:00:00Z") {
			t.Fatalf("minute %d after the restart: %+v", minute, is)
		}
	}
	if c := callsSince(h, n); len(c) != 0 {
		t.Fatalf("the restart touched the page: %+v", c)
	}
}

func TestDMSLoopRunsTheCloudCheck(t *testing.T) {
	h := newHarness(t, nil)
	runCtx, stop := context.WithCancel(ctx)
	defer func() { stop(); h.Engine.Wait() }()
	if err := h.Engine.Start(runCtx); err != nil {
		t.Fatal(err)
	}
	failOver(h, "nas-01", nasSrc, 3*time.Minute)
	h.Tickers.Tick(t, engine.LoopDMS)
	Eventually(t, "cloud page", func() bool { return len(h.TG.CallsOf("sendMessage")) == 1 })
}
