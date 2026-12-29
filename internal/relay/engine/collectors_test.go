package engine_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
	"github.com/zeroaggro/zeroaggro/internal/relay/engine"
	. "github.com/zeroaggro/zeroaggro/internal/relay/engine/enginetest"
	"github.com/zeroaggro/zeroaggro/internal/relay/store"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// fakeReply is one scripted Collect outcome.
type fakeReply struct {
	issues []protocol.Observation
	state  string // "" → nil State
	err    error
}

// fakeCollector replays scripted replies (all clear with no state once the
// script is used up) and records the prev State of every call.
type fakeCollector struct {
	mu      sync.Mutex
	script  []fakeReply
	prevs   []string // "<nil>" for a nil prev
	block   bool     // block until ctx is done
	entered chan struct{}
}

func (f *fakeCollector) Collect(ctx context.Context, _ time.Time, prev collector.State) (collector.Result, error) {
	f.mu.Lock()
	p := "<nil>"
	if prev != nil {
		p = string(prev)
	}
	f.prevs = append(f.prevs, p)
	var r fakeReply
	if len(f.script) > 0 {
		r, f.script = f.script[0], f.script[1:]
	}
	block, entered := f.block, f.entered
	f.mu.Unlock()
	if block {
		if entered != nil {
			entered <- struct{}{}
		}
		<-ctx.Done()
		return collector.Result{}, ctx.Err()
	}
	if r.err != nil {
		return collector.Result{}, r.err
	}
	res := collector.Result{Issues: r.issues}
	if r.state != "" {
		res.State = collector.State(r.state)
	}
	return res, nil
}

func (f *fakeCollector) push(rs ...fakeReply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.script = append(f.script, rs...)
}

func (f *fakeCollector) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.prevs)
}

// syncBuffer is a log sink safe for concurrent writes.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

const collectorInterval = 5 * time.Minute

func mailSpec(f collector.Collector) collector.Spec {
	return collector.Spec{ID: "mail", Name: "Backup mail", Interval: collectorInterval, RouteTags: []string{"ops"}, Collector: f}
}

// collectorHarness builds a harness on c with specs; with loopsOff the
// collector loops are not started and the test runs passes with collect.
func collectorHarness(t *testing.T, c Config, clock *Clock, tg *Telegram, logs *syncBuffer, loopsOff bool, specs ...collector.Spec) *Harness {
	t.Helper()
	h := NewHarnessWith(t, c, clock, tg, func(o *engine.Options) {
		o.Collectors = specs
		if logs != nil {
			o.Logger = slog.New(slog.NewTextHandler(logs, nil))
		}
	})
	if loopsOff {
		h.Engine.DisableCollectorLoopsForTest()
	}
	return h
}

// newCollectorHarness is a started harness (loops stopped) running specs.
func newCollectorHarness(t *testing.T, specs ...collector.Spec) *Harness {
	t.Helper()
	tg := NewTelegram(t)
	h := collectorHarness(t, DefaultConfig(t, tg), NewClock(T0), tg, nil, true, specs...)
	startAndStop(t, h)
	return h
}

func collect(t *testing.T, h *Harness, id string) {
	t.Helper()
	if err := h.Engine.CollectNow(ctx, id); err != nil {
		t.Fatalf("collect %s: %v", id, err)
	}
}

// openIn returns the open issues of src, sorted by stable key.
func openIn(t *testing.T, h *Harness, src protocol.SourceID) []protocol.Issue {
	t.Helper()
	var out []protocol.Issue
	for _, is := range openIssues(t, h) {
		if is.SourceID == src {
			out = append(out, is)
		}
	}
	slices.SortFunc(out, func(a, b protocol.Issue) int { return strings.Compare(string(a.StableKey), string(b.StableKey)) })
	return out
}

func keys(is []protocol.Issue) []protocol.StableKey {
	out := []protocol.StableKey{}
	for _, i := range is {
		out = append(out, i.StableKey)
	}
	return out
}

func stateOf(t *testing.T, h *Harness, id string) (string, time.Time) {
	t.Helper()
	st, ok, err := h.Store.CollectorState(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return "", time.Time{}
	}
	at, _, err := h.Store.CollectorStateUpdatedAt(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return string(st), at
}

var (
	errDown = collector.Errorf(collector.KindUnreachable, "dial imap.example:993: connection refused")
	errAuth = collector.Errorf(collector.KindAuth, "LOGIN refused")
)

func TestCollectorSourcesAreCreatedAtStart(t *testing.T) {
	h := newCollectorHarness(t, mailSpec(&fakeCollector{}))
	srcs, err := h.Store.ListSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got []protocol.SourceID
	for _, s := range srcs {
		if s.AgentID != "" || !s.ReceiverOwned {
			t.Fatalf("collector source %+v", s)
		}
		got = append(got, s.ID)
	}
	if want := []protocol.SourceID{"zeroaggro/collector-health/mail", "zeroaggro/collector/mail"}; !slices.Equal(got, want) {
		t.Fatalf("sources = %v, want %v", got, want)
	}
}

func TestCollectorSuccessReconcilesAndPersistsState(t *testing.T) {
	f := &fakeCollector{}
	h := newCollectorHarness(t, mailSpec(f))
	src := collector.SourceID("mail")

	f.push(fakeReply{issues: []protocol.Observation{Obs("a", protocol.SeverityWarn, "A", "ops"), Obs("b", protocol.SeverityCritical, "B")}, state: `{"v":1,"uid":7}`})
	collect(t, h, "mail")
	if got := keys(openIn(t, h, src)); !slices.Equal(got, []protocol.StableKey{"a", "b"}) {
		t.Fatalf("open = %v", got)
	}
	st, at := stateOf(t, h, "mail")
	if st != `{"v":1,"uid":7}` || !at.Equal(T0) {
		t.Fatalf("state %q at %s", st, at)
	}
	if !h.Engine.TakeWakeForTest() {
		t.Fatal("an opening reconcile did not wake delivery")
	}

	// Same state again: not rewritten (updated_at stays); b resolves.
	h.Clock.Advance(collectorInterval)
	f.push(fakeReply{issues: []protocol.Observation{Obs("a", protocol.SeverityWarn, "A", "ops")}, state: `{"v":1,"uid":7}`})
	collect(t, h, "mail")
	if got := keys(openIn(t, h, src)); !slices.Equal(got, []protocol.StableKey{"a"}) {
		t.Fatalf("open = %v", got)
	}
	if _, at := stateOf(t, h, "mail"); !at.Equal(T0) {
		t.Fatalf("unchanged state was rewritten at %s", at)
	}

	// A nil State keeps the stored one; nil issues resolve everything.
	h.Clock.Advance(collectorInterval)
	f.push(fakeReply{issues: nil})
	collect(t, h, "mail")
	if got := openIn(t, h, src); len(got) != 0 {
		t.Fatalf("nil issues left %v open", keys(got))
	}
	if st, at := stateOf(t, h, "mail"); st != `{"v":1,"uid":7}` || !at.Equal(T0) {
		t.Fatalf("nil State changed the stored state: %q at %s", st, at)
	}

	// A new state is written.
	t3 := h.Clock.Advance(collectorInterval)
	f.push(fakeReply{state: `{"v":1,"uid":9}`})
	collect(t, h, "mail")
	if st, at := stateOf(t, h, "mail"); st != `{"v":1,"uid":9}` || !at.Equal(t3) {
		t.Fatalf("state %q at %s", st, at)
	}

	// Every call got the stored state as prev.
	collect(t, h, "mail")
	want := []string{"<nil>", `{"v":1,"uid":7}`, `{"v":1,"uid":7}`, `{"v":1,"uid":7}`, `{"v":1,"uid":9}`}
	if got := f.calls(); !slices.Equal(got, want) {
		t.Fatalf("prevs = %v, want %v", got, want)
	}
}

func TestCollectorFailureKeepsStandingSetAndOpensHealthAfterThree(t *testing.T) {
	f := &fakeCollector{}
	logs := &syncBuffer{}
	tg := NewTelegram(t)
	h := collectorHarness(t, DefaultConfig(t, tg), NewClock(T0), tg, logs, true, mailSpec(f))
	startAndStop(t, h)
	src, health := collector.SourceID("mail"), collector.HealthSourceID("mail")

	f.push(fakeReply{issues: []protocol.Observation{Obs("a", protocol.SeverityWarn, "A")}, state: `{"v":1}`})
	collect(t, h, "mail")
	first := h.Clock.Advance(collectorInterval)
	f.push(fakeReply{err: errDown}, fakeReply{err: errDown}, fakeReply{err: errDown})
	for i := range 3 {
		if i > 0 {
			h.Clock.Advance(collectorInterval)
		}
		collect(t, h, "mail")
		if got := keys(openIn(t, h, src)); !slices.Equal(got, []protocol.StableKey{"a"}) {
			t.Fatalf("failure %d changed the standing set: %v", i+1, got)
		}
		if hs := openIn(t, h, health); (len(hs) > 0) != (i == 2) {
			t.Fatalf("after %d failures the health issue is open=%v", i+1, len(hs) > 0)
		}
	}
	hs := openIn(t, h, health)[0]
	if hs.StableKey != collector.HealthStableKey || hs.Severity != protocol.SeverityWarn ||
		hs.Title != "Backup mail: collector cannot check its source" ||
		!slices.Equal(hs.RouteTags, []string{"ops"}) ||
		hs.Detail != "Failure: unreachable. Failing since "+first.Format(time.RFC3339)+"." {
		t.Fatalf("health issue: %+v", hs)
	}
	if strings.Contains(hs.Detail, "refused") {
		t.Fatal("the health issue carries the error text")
	}
	// The failure is logged with the collector, its kind and the error.
	if l := logs.String(); !strings.Contains(l, "collector=mail") || !strings.Contains(l, "kind=unreachable") || !strings.Contains(l, "connection refused") {
		t.Fatalf("logs: %s", l)
	}
	if st, _ := stateOf(t, h, "mail"); st != `{"v":1}` {
		t.Fatalf("a failure changed the state: %q", st)
	}

	// The health issue goes to the collector's route (ops chat).
	h.Deliver()
	sends := h.TG.CallsOf("sendMessage")
	if len(sends) != 2 || !slices.ContainsFunc(sends, func(c Call) bool {
		return c.ChatID == OpsChat && strings.Contains(c.Text, "collector cannot check its source")
	}) {
		t.Fatalf("sends: %+v", sends)
	}

	// A fourth failure, of another kind, changes nothing (backoff aside):
	// the health issue keeps the kind that opened it.
	h.Clock.Advance(time.Hour)
	f.push(fakeReply{err: errAuth})
	before := len(f.calls())
	collect(t, h, "mail")
	if n := len(f.calls()); n != before+1 {
		t.Fatalf("the fourth failure was not checked (%d calls, want %d)", n, before+1)
	}
	if hs := openIn(t, h, health); len(hs) != 1 || hs[0].Detail != "Failure: unreachable. Failing since "+first.Format(time.RFC3339)+"." {
		t.Fatalf("health issue after a failure of another kind: %+v", hs)
	}
	h.Deliver()
	if n := len(h.TG.Calls()); n != 2 {
		t.Fatalf("a repeated failure touched Telegram: %+v", h.TG.Calls())
	}

	// Success resolves the health issue and reconciles the content.
	h.Clock.Advance(time.Hour)
	collect(t, h, "mail")
	if hs := openIn(t, h, health); len(hs) != 0 {
		t.Fatalf("health still open: %+v", hs)
	}
	if got := openIn(t, h, src); len(got) != 0 {
		t.Fatalf("content still open: %v", keys(got))
	}
}

func TestCollectorHealthResolvesAfterRestart(t *testing.T) {
	tg := NewTelegram(t)
	c := DefaultConfig(t, tg)
	clock := NewClock(T0)
	f := &fakeCollector{}
	first := collectorHarness(t, c, clock, tg, nil, true, mailSpec(f))
	startAndStop(t, first)
	f.push(fakeReply{err: errDown}, fakeReply{err: errDown}, fakeReply{err: errDown})
	for range 3 {
		collect(t, first, "mail")
		clock.Advance(collectorInterval)
	}
	if hs := openIn(t, first, collector.HealthSourceID("mail")); len(hs) != 1 {
		t.Fatalf("health issue not open: %+v", hs)
	}
	first.Store.Close()

	// The new process has no failure count; its first success resolves the
	// health issue that the old one opened, and Start left it alone.
	h := collectorHarness(t, c, clock, tg, nil, true, mailSpec(f))
	startAndStop(t, h)
	if hs := openIn(t, h, collector.HealthSourceID("mail")); len(hs) != 1 {
		t.Fatalf("Start touched the configured collector's health issue: %+v", hs)
	}
	collect(t, h, "mail")
	if hs := openIn(t, h, collector.HealthSourceID("mail")); len(hs) != 0 {
		t.Fatalf("health issue survived a success after restart: %+v", hs)
	}
}

func TestCollectorBackoff(t *testing.T) {
	t.Run("auth backs off from the first failure", func(t *testing.T) {
		f := &fakeCollector{}
		h := newCollectorHarness(t, mailSpec(f))
		f.push(fakeReply{err: errAuth})
		collect(t, h, "mail") // failure 1 at T0: next attempt T0+10m
		h.Clock.Set(T0.Add(collectorInterval))
		collect(t, h, "mail")
		if n := len(f.calls()); n != 1 {
			t.Fatalf("checked during the backoff: %d calls", n)
		}
		h.Clock.Set(T0.Add(2 * collectorInterval))
		collect(t, h, "mail")
		if n := len(f.calls()); n != 2 {
			t.Fatalf("not checked after the backoff: %d calls", n)
		}
	})
	t.Run("unreachable backs off from the third failure", func(t *testing.T) {
		f := &fakeCollector{}
		h := newCollectorHarness(t, mailSpec(f))
		f.push(fakeReply{err: errDown}, fakeReply{err: errDown}, fakeReply{err: errDown}, fakeReply{err: errDown})
		for i := range 3 {
			h.Clock.Set(T0.Add(time.Duration(i) * collectorInterval))
			collect(t, h, "mail")
			if n := len(f.calls()); n != i+1 {
				t.Fatalf("pass %d skipped (%d calls)", i+1, n)
			}
		}
		// Failure 3 at T0+10m: next attempt T0+20m.
		h.Clock.Set(T0.Add(3 * collectorInterval))
		collect(t, h, "mail")
		if n := len(f.calls()); n != 3 {
			t.Fatalf("checked during the backoff: %d calls", n)
		}
		h.Clock.Set(T0.Add(4 * collectorInterval))
		collect(t, h, "mail")
		if n := len(f.calls()); n != 4 {
			t.Fatalf("not checked after the backoff: %d calls", n)
		}
	})
	t.Run("the backoff is capped at an hour", func(t *testing.T) {
		f := &fakeCollector{}
		h := newCollectorHarness(t, mailSpec(f))
		for i := range 8 {
			f.push(fakeReply{err: errAuth})
			collect(t, h, "mail")
			if n := len(f.calls()); n != i+1 {
				t.Fatalf("failure %d: not checked an hour after the previous one (%d calls)", i+1, n)
			}
			h.Clock.Advance(time.Hour)
		}
		// Failure 8 at T0+7h: next attempt T0+8h (capped), checked from
		// a minute before it.
		h.Clock.Set(T0.Add(8*time.Hour - collectorInterval))
		collect(t, h, "mail")
		if n := len(f.calls()); n != 8 {
			t.Fatalf("checked an interval before the capped backoff ends: %d calls", n)
		}
	})
	t.Run("success clears the backoff", func(t *testing.T) {
		f := &fakeCollector{}
		h := newCollectorHarness(t, mailSpec(f))
		f.push(fakeReply{err: errAuth})
		collect(t, h, "mail")
		h.Clock.Set(T0.Add(2 * collectorInterval))
		collect(t, h, "mail") // success
		h.Clock.Advance(collectorInterval)
		collect(t, h, "mail")
		if n := len(f.calls()); n != 3 {
			t.Fatalf("backoff survived a success: %d calls", n)
		}
	})
}

func TestCollectorInvalidResultIsAFailureAndWritesNothing(t *testing.T) {
	tooMany := make([]protocol.Observation, protocol.MaxObservationsPerSnapshot+1)
	for i := range tooMany {
		tooMany[i] = Obs(fmt.Sprintf("k%03d", i), protocol.SeverityInfo, "x")
	}
	cases := []struct {
		name  string
		reply fakeReply
	}{
		{"too many issues", fakeReply{issues: tooMany, state: `{"v":2}`}},
		{"duplicate key", fakeReply{issues: []protocol.Observation{Obs("a", protocol.SeverityWarn, "A"), Obs("a", protocol.SeverityWarn, "A2")}, state: `{"v":2}`}},
		{"invalid observation", fakeReply{issues: []protocol.Observation{Obs("a", protocol.SeverityWarn, "")}, state: `{"v":2}`}},
		{"invalid state", fakeReply{issues: []protocol.Observation{Obs("a", protocol.SeverityWarn, "A")}, state: `{"v":`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeCollector{}
			h := newCollectorHarness(t, mailSpec(f))
			f.push(fakeReply{issues: []protocol.Observation{Obs("old", protocol.SeverityWarn, "Old")}, state: `{"v":1}`})
			collect(t, h, "mail")
			f.push(tc.reply, tc.reply, tc.reply)
			for range 3 {
				h.Clock.Advance(collectorInterval)
				collect(t, h, "mail")
			}
			if got := keys(openIn(t, h, collector.SourceID("mail"))); !slices.Equal(got, []protocol.StableKey{"old"}) {
				t.Fatalf("an invalid result changed the issues: %v", got)
			}
			if st, _ := stateOf(t, h, "mail"); st != `{"v":1}` {
				t.Fatalf("an invalid result changed the state: %q", st)
			}
			hs := openIn(t, h, collector.HealthSourceID("mail"))
			if len(hs) != 1 || !strings.HasPrefix(hs[0].Detail, "Failure: protocol.") {
				t.Fatalf("3 invalid results: health %+v", hs)
			}
		})
	}
}

type panicCollector struct{}

func (panicCollector) Collect(context.Context, time.Time, collector.State) (collector.Result, error) {
	panic("adapter bug")
}

func TestCollectorPanicIsAFailure(t *testing.T) {
	h := newCollectorHarness(t, mailSpec(panicCollector{}))
	for range 3 {
		collect(t, h, "mail")
		h.Clock.Advance(collectorInterval)
	}
	if hs := openIn(t, h, collector.HealthSourceID("mail")); len(hs) != 1 || !strings.HasPrefix(hs[0].Detail, "Failure: protocol.") {
		t.Fatalf("health: %+v", hs)
	}
}

func TestStartupResolvesRemovedCollector(t *testing.T) {
	tg := NewTelegram(t)
	c := DefaultConfig(t, tg)
	clock := NewClock(T0)
	mail, old := &fakeCollector{}, &fakeCollector{}
	oldSpec := mailSpec(old)
	oldSpec.ID = "old"
	first := collectorHarness(t, c, clock, tg, nil, true, mailSpec(mail), oldSpec)
	startAndStop(t, first)
	mail.push(fakeReply{issues: []protocol.Observation{Obs("m", protocol.SeverityWarn, "M")}, state: `{"m":1}`})
	old.push(fakeReply{issues: []protocol.Observation{Obs("o", protocol.SeverityWarn, "O")}, state: `{"o":1}`},
		fakeReply{err: errDown}, fakeReply{err: errDown}, fakeReply{err: errDown})
	collect(t, first, "mail")
	for range 4 {
		collect(t, first, "old")
		clock.Advance(collectorInterval)
	}
	if n := len(openIn(t, first, collector.HealthSourceID("old"))); n != 1 {
		t.Fatalf("old health open: %d", n)
	}
	first.Store.Close()

	h := collectorHarness(t, c, clock, tg, nil, true, mailSpec(mail))
	startAndStop(t, h)
	for _, src := range []protocol.SourceID{collector.SourceID("old"), collector.HealthSourceID("old")} {
		if got := openIn(t, h, src); len(got) != 0 {
			t.Fatalf("%s still open after its collector was removed: %v", src, keys(got))
		}
	}
	if got := keys(openIn(t, h, collector.SourceID("mail"))); !slices.Equal(got, []protocol.StableKey{"m"}) {
		t.Fatalf("the configured collector's issues changed: %v", got)
	}
	if st, _ := stateOf(t, h, "old"); st != "" {
		t.Fatalf("removed collector's state kept: %q", st)
	}
	if st, _ := stateOf(t, h, "mail"); st != `{"m":1}` {
		t.Fatalf("configured collector's state: %q", st)
	}
}

func TestCollectorTimeoutBoundsAHangingCollect(t *testing.T) {
	f := &fakeCollector{block: true}
	spec := mailSpec(f)
	spec.Interval = 2 * time.Second // timeout 1s
	logs := &syncBuffer{}
	tg := NewTelegram(t)
	h := collectorHarness(t, DefaultConfig(t, tg), NewClock(T0), tg, logs, true, spec)
	startAndStop(t, h)
	done := make(chan error, 1)
	go func() { done <- h.Engine.CollectNow(ctx, "mail") }()
	if err := await(t, "a hanging collect to time out", done); err != nil {
		t.Fatalf("a timed-out collect returned %v; adapter failures are not loop errors", err)
	}
	if l := logs.String(); !strings.Contains(l, "kind=unreachable") || !strings.Contains(l, "timed out") {
		t.Fatalf("logs: %s", l)
	}
}

func TestCollectorShutdownDoesNotWaitForAHangingCollect(t *testing.T) {
	f := &fakeCollector{block: true, entered: make(chan struct{}, 1)}
	spec := mailSpec(f)
	spec.Interval = time.Hour // timeout 60s: only shutdown can end it in time
	tg := NewTelegram(t)
	h := collectorHarness(t, DefaultConfig(t, tg), NewClock(T0), tg, nil, false, spec)
	runCtx, cancel := context.WithCancel(ctx)
	if err := h.Engine.Start(runCtx); err != nil {
		t.Fatal(err)
	}
	await(t, "the collector loop's first pass", f.entered)
	cancel()
	stopped := make(chan struct{})
	go func() { h.Engine.Wait(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Wait did not return while a Collect hung")
	}
	if !h.Tickers.Stopped(engine.CollectorLoop("mail")) {
		t.Fatal("the collector loop's ticker was not stopped")
	}
	// Shutdown is not a failure of the source.
	if hs := openIn(t, h, collector.HealthSourceID("mail")); len(hs) != 0 {
		t.Fatalf("health: %+v", hs)
	}
}

func TestCollectorLoopRunsOnTicks(t *testing.T) {
	f := &fakeCollector{}
	tg := NewTelegram(t)
	h := collectorHarness(t, DefaultConfig(t, tg), NewClock(T0), tg, nil, false, mailSpec(f))
	runCtx, cancel := context.WithCancel(ctx)
	defer func() { cancel(); h.Engine.Wait() }()
	if err := h.Engine.Start(runCtx); err != nil {
		t.Fatal(err)
	}
	loop := engine.CollectorLoop("mail")
	h.Tickers.Tick(t, loop) // the first pass has finished
	h.Tickers.Tick(t, loop) // the second has finished
	if n := len(f.calls()); n < 2 {
		t.Fatalf("calls = %d", n)
	}
}

func TestNewRejectsInvalidCollectors(t *testing.T) {
	tg := NewTelegram(t)
	c := DefaultConfig(t, tg)
	cfg := c.Parse(t)
	st, err := store.Open(ctx, cfg.DBPath, cfg.ProjectID, engine.StoreOptions(cfg))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	bad := mailSpec(&fakeCollector{})
	bad.ID = "a/b"
	cases := map[string][]collector.Spec{
		"duplicate": {mailSpec(&fakeCollector{}), mailSpec(&fakeCollector{})},
		"invalid":   {bad},
	}
	for name, specs := range cases {
		if _, err := engine.New(engine.Options{Config: cfg, Store: st, Collectors: specs}); err == nil {
			t.Errorf("%s: New accepted %+v", name, specs)
		}
	}
	// Control: a valid spec is accepted.
	if _, err := engine.New(engine.Options{Config: cfg, Store: st, Collectors: []collector.Spec{mailSpec(&fakeCollector{})}}); err != nil {
		t.Fatal(err)
	}
}

// A backoff capped at an hour is not cut short by a long interval: with a
// 45 min interval, the tick 45 min after an auth failure is skipped and the
// one at 90 min checks.
func TestCollectorBackoffWithLongInterval(t *testing.T) {
	f := &fakeCollector{}
	spec := mailSpec(f)
	spec.Interval = 45 * time.Minute
	h := newCollectorHarness(t, spec)
	f.push(fakeReply{err: errAuth}, fakeReply{err: errAuth})
	collect(t, h, "mail") // failure 1 at T0: next attempt T0+1h
	h.Clock.Set(T0.Add(45 * time.Minute))
	collect(t, h, "mail")
	if n := len(f.calls()); n != 1 {
		t.Fatalf("checked 45 min into a 1 h backoff: %d calls", n)
	}
	h.Clock.Set(T0.Add(90 * time.Minute))
	collect(t, h, "mail")
	if n := len(f.calls()); n != 2 {
		t.Fatalf("not checked after the backoff: %d calls", n)
	}
}

// cancelingCollector cancels the pass's context from inside Collect (as a
// shutdown arriving at that moment would) and then reports a success.
type cancelingCollector struct {
	cancel func()
}

func (c *cancelingCollector) Collect(context.Context, time.Time, collector.State) (collector.Result, error) {
	c.cancel()
	return collector.Result{Issues: []protocol.Observation{Obs("late", protocol.SeverityWarn, "Late")}, State: collector.State(`{"v":1,"uid":3}`)}, nil
}

// A check that finished when shutdown began is still written in full: its
// issues and its State, on a context detached from the cancelled one.
func TestCollectorWritesSurviveShutdown(t *testing.T) {
	c := &cancelingCollector{}
	h := newCollectorHarness(t, mailSpec(c))
	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c.cancel = cancel
	if err := h.Engine.CollectNow(pctx, "mail"); err != nil {
		t.Fatalf("collect: %v", err)
	}
	if got := keys(openIn(t, h, collector.SourceID("mail"))); !slices.Equal(got, []protocol.StableKey{"late"}) {
		t.Fatalf("open = %v", got)
	}
	if st, _ := stateOf(t, h, "mail"); st != `{"v":1,"uid":3}` {
		t.Fatalf("state %q", st)
	}
}

// CollectorHealth is what the cloud heartbeat says about collectors (issue
// #150): counts by kind only, a failure counted from the third in a row on.
func TestCollectorHealth(t *testing.T) {
	good, bad := &fakeCollector{}, &fakeCollector{}
	fail := fakeReply{err: &collector.Error{Kind: collector.KindUnreachable, Err: errors.New("dial mail.example.org: refused")}}
	bad.push(fail, fail, fail, fakeReply{})
	spec := func(id string, kind protocol.CollectorKind, c collector.Collector) collector.Spec {
		s := mailSpec(c)
		s.ID, s.Kind = id, kind
		return s
	}
	h := newCollectorHarness(t,
		spec("inbox-a", protocol.CollectorKindIMAP, good),
		spec("inbox-b", protocol.CollectorKindIMAP, bad),
		spec("ha", protocol.CollectorKindHomeAssistant, &fakeCollector{}),
		spec("builtin", "", &fakeCollector{}))
	want := func(what string, imap protocol.CollectorHealth) {
		t.Helper()
		imap.Kind, imap.Total = protocol.CollectorKindIMAP, 2
		w := []protocol.CollectorHealth{{Kind: protocol.CollectorKindHomeAssistant, Total: 1}, imap}
		if got := h.Engine.CollectorHealth(); !slices.Equal(got, w) {
			t.Fatalf("%s: %+v, want %+v", what, got, w)
		}
	}
	want("not polled yet", protocol.CollectorHealth{})
	collect(t, h, "inbox-a")
	collect(t, h, "inbox-b")
	want("one failure", protocol.CollectorHealth{OK: 1})
	collect(t, h, "inbox-b")
	collect(t, h, "inbox-b")
	want("three failures", protocol.CollectorHealth{OK: 1, Failing: 1})
	h.Clock.Advance(time.Hour) // past the backoff
	collect(t, h, "inbox-b")
	want("recovered", protocol.CollectorHealth{OK: 2})
}
