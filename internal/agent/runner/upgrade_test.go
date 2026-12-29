package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/agent/collector"
	"github.com/zeroaggro/zeroaggro/internal/agent/ingest"
	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// The protocol cutoff inside the agent (ADR 0002 §8): the real ingest
// client, the real protocol collector and the runner's rounds against
// receivers that refuse the agent and then accept it again.

const (
	primaryBase  = "https://cloud.example"
	fallbackBase = "https://relay.example"
	protocolSrc  = protocol.SourceID("box/protocol")
)

// receivers is the transport: it records every request and answers 426
// upgrade_required for the bases in refuse.
type receivers struct {
	mu     sync.Mutex
	refuse map[string]bool
	got    []delivery
}

// delivery is one request: the endpoint ("p" or "f"), the path kind
// ("ingest" or "heartbeat") and the "<host>/protocol" snapshot it carried.
type delivery struct {
	ep, kind string
	protocol *protocol.Snapshot
}

func (rc *receivers) Post(_ context.Context, url, _ string, body []byte) error {
	b, err := protocol.DecodeBatch(bytes.NewReader(body))
	if err != nil {
		return err
	}
	d := delivery{ep: "f", kind: "heartbeat"}
	base := fallbackBase
	if strings.HasPrefix(url, primaryBase) {
		d.ep, base = "p", primaryBase
	}
	if strings.HasSuffix(url, ingest.IngestPath) {
		d.kind = "ingest"
	}
	for i := range b.Snapshots {
		if b.Snapshots[i].SourceID == protocolSrc {
			d.protocol = &b.Snapshots[i]
		}
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.got = append(rc.got, d)
	if rc.refuse[base] {
		return &ingest.HTTPError{Status: http.StatusUpgradeRequired, Code: api.CodeUpgradeRequired, MinVersion: protocol.Version + 1}
	}
	return nil
}

func (rc *receivers) set(base string, refuse bool) {
	rc.mu.Lock()
	rc.refuse[base] = refuse
	rc.mu.Unlock()
}

// take returns the requests since the last call as "p:ingest:critical
// f:heartbeat" (the protocol snapshot's issue severities after the kind,
// "resolved" for an empty snapshot) and fails the test if a request to
// the primary carried the refusal issue once the primary accepts again.
func (rc *receivers) take() string {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	var s []string
	for _, d := range rc.got {
		v := d.ep + ":" + d.kind
		if d.protocol != nil {
			if len(d.protocol.Issues) == 0 {
				v += ":resolved"
			}
			for _, o := range d.protocol.Issues {
				v += ":" + string(o.Severity)
			}
		}
		s = append(s, v)
	}
	rc.got = nil
	return strings.Join(s, " ")
}

type stepClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *stepClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *stepClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// statusHook passes the client's UpgradeStatus to the protocol collector
// and closes read once the collector has read it.
type statusHook struct {
	c    *ingest.Client
	once sync.Once
	read chan struct{}
}

func (h *statusHook) UpgradeStatus() ingest.UpgradeStatus {
	st := h.c.UpgradeStatus()
	h.once.Do(func() { close(h.read) })
	return st
}

// afterRead is a collector that waits until the protocol collector read the
// status, then runs during (in its first round only), then returns an empty
// snapshot of its source.
type afterRead struct {
	read   chan struct{}
	during func()
}

func (afterRead) Name() string { return "box/slow" }

func (a afterRead) Collect(ctx context.Context, now time.Time) (collector.Result, error) {
	select {
	case <-a.read:
	case <-ctx.Done():
		return collector.Result{}, ctx.Err()
	}
	a.during()
	return collector.Result{Snapshot: &protocol.Snapshot{SourceID: "box/slow", ObservedAt: now, Issues: []protocol.Observation{}}}, nil
}

type cutoff struct {
	rc  *receivers
	clk *stepClock
	c   *ingest.Client
	r   *Runner
}

func newCutoff(t *testing.T, withFallback bool, extra ...collector.Collector) *cutoff {
	t.Helper()
	rc := &receivers{refuse: map[string]bool{}}
	clk := &stepClock{now: t0}
	log := slog.New(slog.DiscardHandler)
	opt := ingest.Options{
		Primary:   ingest.Endpoint{URL: primaryBase, Token: "p"},
		Transport: rc,
		Logger:    log,
		Now:       clk.Now,
		Sleep:     func(context.Context, time.Duration) error { return nil },
		Jitter:    func() float64 { return 0 },
	}
	if withFallback {
		opt.Fallback = ingest.Endpoint{URL: fallbackBase, Token: "f"}
	}
	c, err := ingest.NewClient(opt)
	if err != nil {
		t.Fatal(err)
	}
	x := &cutoff{rc: rc, clk: clk, c: c}
	var status collector.UpgradeStatus = c
	for _, e := range extra {
		if a, ok := e.(afterRead); ok {
			status = &statusHook{c: c, read: a.read}
		}
	}
	r, err := New(Options{
		Sender:            c,
		Collectors:        append([]collector.Collector{collector.NewProtocol(protocolSrc, status)}, extra...),
		Heartbeat:         hb,
		HeartbeatInterval: time.Minute,
		CollectInterval:   time.Minute,
		Logger:            log,
		Now:               clk.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	x.r = r
	return x
}

// The receiver refuses the agent, its backoff ends, and it accepts again.
// A collect round gathered while it refused (its "<host>/protocol" issue
// is critical) is never what reaches it: the round after the backoff goes
// to the fallback only (or nowhere without one), the heartbeat probes the
// primary, and the next round sends the resolved protocol source.
func TestCollectRoundNeverProbesARefusingPrimary(t *testing.T) {
	for _, tc := range []struct {
		name     string
		fallback bool
		// want* are the requests of each step.
		refused, refusing, afterBackoff, probe, recovered string
	}{
		{
			name: "with fallback", fallback: true,
			refused:      "p:ingest:resolved f:ingest:resolved",
			refusing:     "f:ingest:critical",
			afterBackoff: "f:ingest:critical",
			probe:        "p:heartbeat f:heartbeat",
			recovered:    "p:ingest:resolved",
		},
		{
			name:         "without fallback",
			refused:      "p:ingest:resolved",
			refusing:     "",
			afterBackoff: "",
			probe:        "p:heartbeat",
			recovered:    "p:ingest:resolved",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			x := newCutoff(t, tc.fallback)
			x.rc.set(primaryBase, true)
			x.r.CollectRound(ctx)
			if got := x.rc.take(); got != tc.refused {
				t.Fatalf("first round: %q, want %q", got, tc.refused)
			}
			x.clk.Advance(time.Minute)
			x.r.CollectRound(ctx)
			if got := x.rc.take(); got != tc.refusing {
				t.Fatalf("round while refused: %q, want %q", got, tc.refusing)
			}
			// The primary is upgraded, and the backoff ends: the collect
			// round, gathered while the agent still saw the refusal, does
			// not probe it.
			x.rc.set(primaryBase, false)
			x.clk.Advance(ingest.UpgradeBackoffMin)
			err := x.r.CollectRound(ctx)
			if got := x.rc.take(); got != tc.afterBackoff {
				t.Fatalf("round after the backoff: %q, want %q", got, tc.afterBackoff)
			}
			if !tc.fallback && !ingest.OnlyUpgradeRequired(err) {
				t.Fatalf("round after the backoff without a fallback: err = %v", err)
			}
			if err := x.r.Heartbeat(ctx); err != nil {
				t.Fatal(err)
			}
			if got := x.rc.take(); got != tc.probe {
				t.Fatalf("heartbeat probe: %q, want %q", got, tc.probe)
			}
			// The next round reads the cleared status: the protocol issue
			// resolves on the primary.
			x.clk.Advance(time.Minute)
			if err := x.r.CollectRound(ctx); err != nil {
				t.Fatal(err)
			}
			if got := x.rc.take(); got != tc.recovered {
				t.Fatalf("round after recovery: %q, want %q", got, tc.recovered)
			}
		})
	}
}

// A heartbeat probe that finds the primary accepting while a collect round
// is under way (its protocol collector already read the refusal): the
// round's batches are dropped without a request, so the stale critical
// never reaches the primary, and the next round resolves it.
func TestRoundGatheredBeforeTheRefusalEndedIsDropped(t *testing.T) {
	for _, withFallback := range []bool{true, false} {
		t.Run(fmt.Sprintf("fallback=%v", withFallback), func(t *testing.T) {
			ctx := context.Background()
			read := make(chan struct{})
			var x *cutoff
			var once sync.Once
			probe := afterRead{read: read, during: func() {
				once.Do(func() {
					x.rc.set(primaryBase, false)
					if err := x.r.Heartbeat(ctx); err != nil {
						t.Errorf("heartbeat probe: %v", err)
					}
				})
			}}
			x = newCutoff(t, withFallback, probe)
			x.rc.set(primaryBase, true)
			if err := x.r.Heartbeat(ctx); err != nil && !ingest.OnlyUpgradeRequired(err) {
				t.Fatal(err)
			}
			x.rc.take()
			x.clk.Advance(ingest.UpgradeBackoffMin)

			err := x.r.CollectRound(ctx)
			if !errors.Is(err, ingest.ErrUpgradeRequired) || !ingest.OnlyUpgradeRequired(err) {
				t.Fatalf("stale round: err = %v, want only ErrUpgradeRequired", err)
			}
			want := "p:heartbeat f:heartbeat"
			if !withFallback {
				want = "p:heartbeat"
			}
			if got := x.rc.take(); got != want {
				t.Fatalf("stale round: requests %q, want only the probe %q", got, want)
			}
			x.clk.Advance(time.Minute)
			if err := x.r.CollectRound(ctx); err != nil {
				t.Fatal(err)
			}
			if got := x.rc.take(); got != "p:ingest:resolved" {
				t.Fatalf("next round: %q", got)
			}
		})
	}
}
