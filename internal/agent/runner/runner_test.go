package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/agent/collector"
	"github.com/zeroaggro/zeroaggro/internal/agent/ingest"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

var (
	t0 = time.Date(2026, 12, 11, 14, 0, 0, 0, time.UTC)
	hb = protocol.Heartbeat{AgentVersion: "test", Hostname: "box", IntervalSec: 1}
)

const wait = 5 * time.Second // generous upper bound for event delivery

type event struct {
	kind  string // "hb" or "ingest"
	batch protocol.Batch
}

type fakeSender struct {
	events  chan event
	hbErr   error
	sendErr error
}

func newSender() *fakeSender { return &fakeSender{events: make(chan event, 100)} }

func (s *fakeSender) SendHeartbeat(_ context.Context, h protocol.Heartbeat) error {
	s.events <- event{kind: "hb", batch: protocol.Batch{Heartbeat: h}}
	return s.hbErr
}

func (s *fakeSender) SendIngest(_ context.Context, b protocol.Batch) error {
	s.events <- event{kind: "ingest", batch: b}
	return s.sendErr
}

func (s *fakeSender) next(t *testing.T) event {
	t.Helper()
	select {
	case e := <-s.events:
		return e
	case <-time.After(wait):
		t.Fatal("timed out waiting for a send")
		return event{}
	}
}

func (s *fakeSender) none(t *testing.T) {
	t.Helper()
	select {
	case e := <-s.events:
		t.Fatalf("unexpected send: %s %+v", e.kind, e.batch)
	case <-time.After(50 * time.Millisecond):
	}
}

// fakeCollector returns a fixed result, or blocks until ctx ends.
type fakeCollector struct {
	name    string
	res     collector.Result
	err     error
	block   bool
	started chan struct{}
}

func (f *fakeCollector) Name() string { return f.name }

func (f *fakeCollector) Collect(ctx context.Context, _ time.Time) (collector.Result, error) {
	if f.started != nil {
		f.started <- struct{}{}
	}
	if f.block {
		<-ctx.Done()
		return collector.Result{}, ctx.Err()
	}
	return f.res, f.err
}

func okCollector(src string) *fakeCollector {
	return &fakeCollector{name: src, res: collector.Result{
		Snapshot: &protocol.Snapshot{SourceID: protocol.SourceID(src), ObservedAt: t0, Issues: []protocol.Observation{}},
		Metrics:  []protocol.MetricSample{{Time: t0, SourceID: protocol.SourceID(src), MetricName: "x_count", Value: 1}},
	}}
}

// tickers hands out manually driven tickers keyed by interval.
type tickers struct {
	mu sync.Mutex
	ch map[time.Duration]chan time.Time
}

func newTickers() *tickers { return &tickers{ch: map[time.Duration]chan time.Time{}} }

func (tk *tickers) get(d time.Duration) chan time.Time {
	tk.mu.Lock()
	defer tk.mu.Unlock()
	if tk.ch[d] == nil {
		tk.ch[d] = make(chan time.Time)
	}
	return tk.ch[d]
}

func (tk *tickers) New(d time.Duration) (<-chan time.Time, func()) { return tk.get(d), func() {} }

func (tk *tickers) tick(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case tk.get(d) <- t0:
	case <-time.After(wait):
		t.Fatalf("loop with interval %s is not waiting for a tick", d)
	}
}

const (
	hbEvery      = time.Second
	collectEvery = 2 * time.Second
)

func newRunner(t *testing.T, s Sender, tk *tickers, logs *bytes.Buffer, cs ...collector.Collector) *Runner {
	t.Helper()
	if logs == nil {
		logs = &bytes.Buffer{}
	}
	r, err := New(Options{
		Sender: s, Collectors: cs, Heartbeat: hb,
		HeartbeatInterval: hbEvery, CollectInterval: collectEvery, CollectTimeout: time.Hour,
		Logger:    slog.New(slog.NewTextHandler(&syncWriter{w: logs}, nil)),
		Now:       func() time.Time { return t0 },
		NewTicker: tk.New,
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

type syncWriter struct {
	mu sync.Mutex
	w  *bytes.Buffer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

func (s *syncWriter) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.String()
}

func runAsync(r *Runner) (cancel func(), done <-chan struct{}) {
	ctx, cancel := context.WithCancel(context.Background())
	d := make(chan struct{})
	go func() { r.Run(ctx); close(d) }()
	return cancel, d
}

func waitDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(wait):
		t.Fatal("Run did not return after cancel")
	}
}

func TestHeartbeatKeepsFiringWhileCollectorBlocks(t *testing.T) {
	s, tk := newSender(), newTickers()
	blocker := &fakeCollector{name: "slow", block: true, started: make(chan struct{}, 10)}
	cancel, done := runAsync(newRunner(t, s, tk, nil, blocker))

	if e := s.next(t); e.kind != "hb" {
		t.Fatalf("first send = %s, want immediate heartbeat", e.kind)
	}
	select {
	case <-blocker.started:
	case <-time.After(wait):
		t.Fatal("collect round did not start immediately")
	}
	for i := range 3 {
		tk.tick(t, hbEvery)
		if e := s.next(t); e.kind != "hb" {
			t.Fatalf("tick %d: send = %s, want heartbeat", i, e.kind)
		}
	}
	cancel()
	waitDone(t, done)
	s.none(t) // the blocked round was cancelled, nothing sent
}

func TestRunSendsBothLoopsAndStopsOnCancel(t *testing.T) {
	s, tk := newSender(), newTickers()
	cancel, done := runAsync(newRunner(t, s, tk, nil, okCollector("box/a")))
	kinds := map[string]int{}
	for range 2 {
		kinds[s.next(t).kind]++
	}
	if kinds["hb"] != 1 || kinds["ingest"] != 1 {
		t.Fatalf("initial sends = %v, want one heartbeat and one ingest", kinds)
	}
	tk.tick(t, collectEvery)
	if e := s.next(t); e.kind != "ingest" {
		t.Fatalf("collect tick sent %s", e.kind)
	}
	cancel()
	waitDone(t, done)
}

func TestFailingCollectorIsOmitted(t *testing.T) {
	s, logs := newSender(), &bytes.Buffer{}
	failing := okCollector("box/fail")
	failing.err = errors.New("disk read error")
	nilSnap := okCollector("box/nil")
	nilSnap.res.Snapshot = nil
	invalid := okCollector("box/invalid")
	invalid.res.Metrics[0].MetricName = "Bad"
	r := newRunner(t, s, newTickers(), logs, okCollector("box/ok"), failing, nilSnap, invalid)

	if err := r.CollectRound(context.Background()); err != nil {
		t.Fatal(err)
	}
	e := s.next(t)
	var srcs []string
	for _, sn := range e.batch.Snapshots {
		srcs = append(srcs, string(sn.SourceID))
	}
	for _, m := range e.batch.Metrics {
		srcs = append(srcs, "metric:"+string(m.SourceID))
	}
	if got := fmt.Sprint(srcs); got != "[box/ok metric:box/ok metric:box/nil]" {
		t.Errorf("sent = %s", got)
	}
	if !reflect.DeepEqual(e.batch.Heartbeat, hb) || e.batch.Version != protocol.Version {
		t.Errorf("batch envelope = %+v", e.batch)
	}
	s.none(t)
	for _, w := range []string{"box/fail", "disk read error", "box/invalid"} {
		if !strings.Contains(logs.String(), w) {
			t.Errorf("log missing %q:\n%s", w, logs)
		}
	}
}

func TestCollectorTimeoutAndPanic(t *testing.T) {
	s, logs := newSender(), &bytes.Buffer{}
	stuck := &stuckCollector{release: make(chan struct{})}
	defer close(stuck.release)
	r, err := New(Options{
		Sender: s, Heartbeat: hb, HeartbeatInterval: hbEvery, CollectInterval: collectEvery,
		// Long enough for box/ok on a loaded -race runner; stuck times out.
		CollectTimeout: time.Second,
		Collectors:     []collector.Collector{stuck, panicky{}, okCollector("box/ok")},
		Logger:         slog.New(slog.NewTextHandler(&syncWriter{w: logs}, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.CollectRound(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e := s.next(t); len(e.batch.Snapshots) != 1 || e.batch.Snapshots[0].SourceID != "box/ok" {
		t.Errorf("snapshots = %+v", e.batch.Snapshots)
	}
	for _, w := range []string{"timed out", "panic"} {
		if !strings.Contains(logs.String(), w) {
			t.Errorf("log missing %q", w)
		}
	}
}

// stuckCollector ignores ctx until released.
type stuckCollector struct{ release chan struct{} }

func (stuckCollector) Name() string { return "stuck" }
func (s *stuckCollector) Collect(context.Context, time.Time) (collector.Result, error) {
	<-s.release
	return collector.Result{}, nil
}

type panicky struct{}

func (panicky) Name() string { return "panicky" }
func (panicky) Collect(context.Context, time.Time) (collector.Result, error) {
	panic("boom")
}

func TestNoCollectorsSendsNoIngest(t *testing.T) {
	s, tk := newSender(), newTickers()
	cancel, done := runAsync(newRunner(t, s, tk, nil))
	if e := s.next(t); e.kind != "hb" {
		t.Fatalf("send = %s", e.kind)
	}
	tk.tick(t, collectEvery)
	tk.tick(t, hbEvery)
	if e := s.next(t); e.kind != "hb" {
		t.Fatalf("send = %s", e.kind)
	}
	s.none(t)
	cancel()
	waitDone(t, done)

	// All collectors failing also sends nothing.
	failing := okCollector("box/f")
	failing.err = errors.New("x")
	r := newRunner(t, s, newTickers(), nil, failing)
	if err := r.CollectRound(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.none(t)
}

func TestOnce(t *testing.T) {
	s := newSender()
	r := newRunner(t, s, newTickers(), nil, okCollector("box/a"))
	if err := r.Once(context.Background()); err != nil {
		t.Fatal(err)
	}
	if a, b := s.next(t).kind, s.next(t).kind; a != "hb" || b != "ingest" {
		t.Fatalf("order = %s, %s", a, b)
	}
	s.none(t)

	s.hbErr, s.sendErr = errors.New("hb down"), errors.New("ingest down")
	err := r.Once(context.Background())
	if err == nil || !strings.Contains(err.Error(), "hb down") || !strings.Contains(err.Error(), "ingest down") {
		t.Fatalf("err = %v", err)
	}
}

func TestRunWithCancelledContextReturns(t *testing.T) {
	s := newSender()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	go func() { newRunner(t, s, newTickers(), nil, okCollector("box/a")).Run(ctx); close(done) }()
	waitDone(t, done)
	s.none(t)
}

func TestNewValidates(t *testing.T) {
	if _, err := New(Options{HeartbeatInterval: 1, CollectInterval: 1}); err == nil {
		t.Error("nil sender accepted")
	}
	if _, err := New(Options{Sender: newSender()}); err == nil {
		t.Error("zero intervals accepted")
	}
}

// UpdateStatus is read for every send, so each heartbeat and each ingest
// batch carries the updater's current status; without it Update is omitted.
func TestUpdateStatusIsSentLive(t *testing.T) {
	var mu sync.Mutex
	state := protocol.UpdateStateIdle
	status := func() protocol.UpdateStatus {
		mu.Lock()
		defer mu.Unlock()
		return protocol.UpdateStatus{Mode: protocol.UpdateModeAuto, State: state}
	}
	s := newSender()
	r, err := New(Options{
		Sender: s, Collectors: []collector.Collector{okCollector("box/a")}, Heartbeat: hb, UpdateStatus: status,
		HeartbeatInterval: hbEvery, CollectInterval: collectEvery,
		Now: func() time.Time { return t0 },
	})
	if err != nil {
		t.Fatal(err)
	}
	want := func(e event, kind string, st protocol.UpdateState) {
		t.Helper()
		if e.kind != kind {
			t.Fatalf("send = %s, want %s", e.kind, kind)
		}
		u := e.batch.Heartbeat.Update
		if u == nil || u.State != st || u.Mode != protocol.UpdateModeAuto {
			t.Fatalf("%s update = %+v, want state %s", kind, u, st)
		}
	}
	if err := r.Once(context.Background()); err != nil {
		t.Fatal(err)
	}
	want(s.next(t), "hb", protocol.UpdateStateIdle)
	want(s.next(t), "ingest", protocol.UpdateStateIdle)

	mu.Lock()
	state = protocol.UpdateStateVerifying
	mu.Unlock()
	if err := r.Once(context.Background()); err != nil {
		t.Fatal(err)
	}
	want(s.next(t), "hb", protocol.UpdateStateVerifying)
	want(s.next(t), "ingest", protocol.UpdateStateVerifying)

	// The configured heartbeat itself is never modified.
	if hb.Update != nil {
		t.Fatal("Options.Heartbeat was modified")
	}
	plain := newSender()
	r2 := newRunner(t, plain, newTickers(), nil)
	if err := r2.Heartbeat(context.Background()); err != nil {
		t.Fatal(err)
	}
	if u := plain.next(t).batch.Heartbeat.Update; u != nil {
		t.Fatalf("update without UpdateStatus = %+v, want nil", u)
	}
}

// A receiver that requires a newer agent is logged by the ingest client (at
// ERROR, rate limited); the runner must not add a warning every interval.
func TestUpgradeRequiredFailuresLogAtDebug(t *testing.T) {
	upgrade := fmt.Errorf("batch 1/1: %w", &ingest.EndpointError{Endpoint: "primary", Err: ingest.ErrUpgradeRequired})
	if got := sendFailureLevel(upgrade); got != slog.LevelDebug {
		t.Errorf("upgrade required: level %v, want debug", got)
	}
	if got := sendFailureLevel(errors.New("dial tcp: refused")); got != slog.LevelWarn {
		t.Errorf("other failure: level %v, want warn", got)
	}
	// A round of only upgrade-required failures stays at debug ...
	two := errors.Join(upgrade, fmt.Errorf("batch 2/2: %w", ingest.ErrUpgradeRequired))
	if got := sendFailureLevel(two); got != slog.LevelDebug {
		t.Errorf("two upgrade failures: level %v, want debug", got)
	}
	// ... but an unrelated failure in the same round is not demoted with
	// it: another batch, or the fallback refusing the same batch.
	for name, err := range map[string]error{
		"other batch": errors.Join(upgrade, errors.New("batch 2/2: pack: too large")),
		"same batch": fmt.Errorf("batch 1/1: %w", errors.Join(
			&ingest.EndpointError{Endpoint: "primary", Err: ingest.ErrUpgradeRequired},
			&ingest.EndpointError{Endpoint: "fallback", Err: &ingest.HTTPError{Status: 503}})),
		"heartbeat and round": errors.Join(errors.New("heartbeat: dial tcp: refused"), upgrade),
	} {
		if got := sendFailureLevel(err); got != slog.LevelWarn {
			t.Errorf("%s: level %v, want warn", name, got)
		}
	}
}
