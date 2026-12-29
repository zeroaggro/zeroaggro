package ingest

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Tests of the active_endpoint stamp and the heartbeat mirror to the
// fallback (ADR 0002 §1 and §4, issue #42). Only bodies sent to the fallback
// carry active_endpoint; the primary never sees it.

// sendHeartbeat sends hb through the harness client.
func (h *harness) sendHeartbeat(t *testing.T) error {
	t.Helper()
	return h.c.SendHeartbeat(context.Background(), hb)
}

// render renders calls as "p: f:fallback" (endpoint, then the body's
// active_endpoint, empty when omitted) and fails if a call uses the wrong
// token or path.
func render(t *testing.T, calls []call, path string) string {
	t.Helper()
	var s []string
	for _, c := range calls {
		ep, tok := "p", "tok-p"
		if strings.HasPrefix(c.url, fallbackURL) {
			ep, tok = "f", "tok-f"
		}
		if c.token != tok || !strings.HasSuffix(c.url, path) {
			t.Errorf("call %+v: want token %s and path %s", c, tok, path)
		}
		s = append(s, ep+":"+string(c.active))
	}
	return strings.Join(s, " ")
}

func TestHeartbeatMirrorOnPrimary(t *testing.T) {
	cases := []struct {
		name   string
		mirror error // the fallback's answer to the mirror
	}{
		{"fallback accepts", nil},
		{"fallback 5xx: no retry", status(503)},
		{"fallback down: no retry", netErr},
		{"fallback rejects the token", status(401)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, true, 0)
			h.tr.set(primaryURL, nil)
			h.tr.set(fallbackURL, tc.mirror)
			h.ingestOnPrimary(t)
			if err := h.sendHeartbeat(t); err != nil {
				t.Fatalf("the mirror's outcome leaked into the heartbeat: %v", err)
			}
			calls := h.tr.take()
			if got := render(t, calls, HeartbeatPath); got != "p: f:primary" {
				t.Fatalf("calls = %q, want one primary send and exactly one mirror", got)
			}
			if !calls[1].deadline {
				t.Error("mirror attempt has no timeout")
			}
			if h.c.InFallback() || len(*h.sleeps) != 0 {
				t.Fatalf("the mirror changed state (fallback %v) or backed off (%v)", h.c.InFallback(), *h.sleeps)
			}
			logs := h.logs.String()
			if tc.mirror != nil && !strings.Contains(logs, `level=DEBUG msg="ingest: heartbeat mirror to fallback failed"`) {
				t.Errorf("mirror failure not logged at debug:\n%s", logs)
			}
			if strings.Contains(logs, "level=WARN") || strings.Contains(logs, "level=ERROR") {
				t.Errorf("mirror failure logged above debug:\n%s", logs)
			}
			// The client stays on primary.
			if err := h.send(t); err != nil {
				t.Fatal(err)
			}
			if got := render(t, h.tr.take(), IngestPath); got != "p:" {
				t.Fatalf("after the mirror: calls = %q", got)
			}
		})
	}
}

func TestNoHeartbeatMirror(t *testing.T) {
	t.Run("no fallback configured", func(t *testing.T) {
		// E.g. a LAN-only setup whose primary_url is the relay: the relay
		// must never see a "primary" stamp, or every heartbeat would
		// resolve the agent's issues there.
		h := newHarness(t, false, 0)
		if err := h.sendHeartbeat(t); err != nil {
			t.Fatal(err)
		}
		hbCalls := h.tr.take()
		if err := h.send(t); err != nil {
			t.Fatal(err)
		}
		if got := render(t, hbCalls, HeartbeatPath) + " " + render(t, h.tr.take(), IngestPath); got != "p: p:" {
			t.Fatalf("calls = %q, want no mirror and no stamp", got)
		}
	})
	t.Run("ingest batches are not mirrored", func(t *testing.T) {
		h := newHarness(t, true, 0)
		if err := h.send(t); err != nil {
			t.Fatal(err)
		}
		if got := render(t, h.tr.take(), IngestPath); got != "p:" {
			t.Fatalf("calls = %q", got)
		}
	})
	t.Run("primary rejects the heartbeat", func(t *testing.T) {
		h := newHarness(t, true, 0)
		h.tr.set(primaryURL, status(401))
		if err := h.sendHeartbeat(t); err == nil {
			t.Fatal("err = nil")
		}
		if got := summary(h.tr.take()); got != "p" {
			t.Fatalf("calls = %q", got)
		}
	})
	t.Run("heartbeat fails over: the fallback gets it once, stamped fallback", func(t *testing.T) {
		h := newHarness(t, true, 0)
		h.tr.set(primaryURL, netErr)
		if err := h.sendHeartbeat(t); err != nil {
			t.Fatal(err)
		}
		if got := render(t, h.tr.take(), HeartbeatPath); got != "p: p: p: p: f:fallback" {
			t.Fatalf("calls = %q", got)
		}
	})
	t.Run("in fallback: batches are stamped fallback", func(t *testing.T) {
		h := newHarness(t, true, 0)
		h.enterFallbackState(t)
		h.clk.Advance(10 * time.Second) // no probe due
		if err := h.sendHeartbeat(t); err != nil {
			t.Fatal(err)
		}
		hbCalls := h.tr.take()
		if err := h.send(t); err != nil {
			t.Fatal(err)
		}
		got := render(t, hbCalls, HeartbeatPath) + " " + render(t, h.tr.take(), IngestPath)
		if got != "f:fallback f:fallback" {
			t.Fatalf("calls = %q", got)
		}
	})
	t.Run("another loop failed over while the heartbeat was in flight", func(t *testing.T) {
		h := newHarness(t, true, 0)
		// The primary accepts the heartbeat, but by the time it answers the
		// collect loop has failed over: the relay is the active receiver
		// again and must not get a stale "primary" heartbeat.
		h.tr.onPost = func(url string) {
			if strings.HasPrefix(url, primaryURL) {
				h.c.enterFallback(h.c.gen)
			}
		}
		if err := h.sendHeartbeat(t); err != nil {
			t.Fatal(err)
		}
		if got := summary(h.tr.take()); got != "p" {
			t.Fatalf("calls = %q, want no mirror", got)
		}
	})
}

// The first heartbeat after the primary recovered is mirrored, so the relay
// learns of the recovery within one heartbeat interval.
func TestHeartbeatMirrorAfterRecovery(t *testing.T) {
	h := newHarness(t, true, 0)
	h.enterFallbackState(t)
	h.tr.set(primaryURL, nil)
	h.clk.Advance(2 * time.Minute) // probe due
	if err := h.sendHeartbeat(t); err != nil {
		t.Fatal(err)
	}
	if got := render(t, h.tr.take(), HeartbeatPath); got != "p: f:fallback" {
		t.Fatalf("calls = %q, want the successful probe, then a liveness-only mirror", got)
	}
	if h.c.InFallback() {
		t.Fatal("still in fallback")
	}
	// Once the primary holds the agent's snapshots, the mirror says so.
	h.ingestOnPrimary(t)
	if err := h.sendHeartbeat(t); err != nil {
		t.Fatal(err)
	}
	if got := render(t, h.tr.take(), HeartbeatPath); got != "p: f:primary" {
		t.Fatalf("calls = %q", got)
	}
}

// The caller's heartbeat value is never trusted: the client stamps what goes
// to the fallback and leaves what goes to the primary unstamped.
func TestActiveEndpointIsStampedByTheClient(t *testing.T) {
	h := newHarness(t, true, 0)
	h.tr.set(fallbackURL, status(503))
	h.ingestOnPrimary(t)
	lying := hb
	lying.ActiveEndpoint = protocol.ActiveEndpointFallback
	if err := h.c.SendHeartbeat(context.Background(), lying); err != nil {
		t.Fatal(err)
	}
	if got := render(t, h.tr.take(), HeartbeatPath); got != "p: f:primary" {
		t.Fatalf("calls = %q", got)
	}
}

// ingestOnPrimary delivers one ingest batch through the primary and clears
// the recorded calls.
func (h *harness) ingestOnPrimary(t *testing.T) {
	t.Helper()
	if err := h.send(t); err != nil {
		t.Fatal(err)
	}
	if got := summary(h.tr.take()); got != "p" {
		t.Fatalf("ingest calls = %q, want one primary send", got)
	}
}

// The mirror says "primary" only while the primary holds the agent's current
// snapshots: never before the first ingest batch reached it.
func TestHeartbeatMirrorBeforeFirstIngestIsLivenessOnly(t *testing.T) {
	h := newHarness(t, true, 0)
	if err := h.sendHeartbeat(t); err != nil {
		t.Fatal(err)
	}
	if got := render(t, h.tr.take(), HeartbeatPath); got != "p: f:fallback" {
		t.Fatalf("calls = %q", got)
	}
}

// Partial primary outage (review P2-1): the primary takes heartbeats but
// refuses ingest. Each heartbeat probe switches the client back to Primary,
// and the collect loop fails over again. The mirror must never claim
// "primary" then, or the relay would resolve and reopen (and re-page) the
// agent's issues every probe interval.
func TestPartialPrimaryOutageNeverMirrorsPrimary(t *testing.T) {
	h := newHarness(t, true, 0)
	h.ingestOnPrimary(t) // healthy at first
	h.tr.mu.Lock()
	h.tr.scripts = map[string][]error{
		primaryURL + IngestPath:    {status(503)},
		primaryURL + HeartbeatPath: {nil},
		fallbackURL:                {nil},
	}
	h.tr.mu.Unlock()
	for cycle := range 3 {
		if err := h.send(t); err != nil {
			t.Fatal(err)
		}
		if got := render(t, h.tr.take(), IngestPath); got != "p: p: p: p: f:fallback" {
			t.Fatalf("cycle %d: ingest calls = %q", cycle, got)
		}
		h.clk.Advance(2 * time.Minute) // probe due
		if err := h.sendHeartbeat(t); err != nil {
			t.Fatal(err)
		}
		if got := render(t, h.tr.take(), HeartbeatPath); got != "p: f:fallback" {
			t.Fatalf("cycle %d: heartbeat calls = %q, want the probe and a liveness-only mirror", cycle, got)
		}
		if h.c.InFallback() {
			t.Fatalf("cycle %d: the heartbeat probe did not switch back", cycle)
		}
	}
}

// A body for the fallback is only encoded when a batch goes there (review
// P3-1): on Primary, sends cost one encoding.
func TestFallbackBodyIsEncodedLazily(t *testing.T) {
	h := newHarness(t, true, 0)
	b, err := PackBatches(hb, t0, snaps(1), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := h.c.encode(b[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.send(context.Background(), IngestPath, body); err != nil {
		t.Fatal(err)
	}
	if body.fallback != nil {
		t.Fatal("fallback body encoded although the primary took the batch")
	}
}

// The mirror runs inside the heartbeat loop, so a fallback that never
// answers must not delay the next primary heartbeat past the cloud's
// Dead-Man's-Switch grace: the mirror gets at most half the heartbeat
// interval (review 2, P3-2).
func TestHeartbeatMirrorTimeoutFitsTheInterval(t *testing.T) {
	for _, tc := range []struct {
		intervalSec int
		min, max    time.Duration
	}{
		{1, 0, 500 * time.Millisecond},
		{2, 0, time.Second},
		{60, 4 * time.Second, DefaultProbeTimeout},
	} {
		h := newHarness(t, true, 0)
		h.ingestOnPrimary(t)
		beat := hb
		beat.IntervalSec = tc.intervalSec
		if err := h.c.SendHeartbeat(context.Background(), beat); err != nil {
			t.Fatal(err)
		}
		calls := h.tr.take()
		if got := render(t, calls, HeartbeatPath); got != "p: f:primary" {
			t.Fatalf("interval %ds: calls = %q", tc.intervalSec, got)
		}
		if b := calls[1].budget; b <= tc.min || b > tc.max {
			t.Errorf("interval %ds: mirror timeout %v, want in (%v, %v]", tc.intervalSec, b, tc.min, tc.max)
		}
	}
}
