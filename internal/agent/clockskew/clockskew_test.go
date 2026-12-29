package clockskew_test

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/agent/clockskew"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

var server = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

const (
	cloud = "https://cloud.example.com"
	relay = "http://relay.lan:8080"
)

// at returns the agent's send and receive times for a request with round
// trip rtt whose midpoint is offset away from server.
func at(offset, rtt time.Duration) (time.Time, time.Time) {
	mid := server.Add(offset)
	return mid.Add(-rtt / 2), mid.Add(rtt / 2)
}

func TestMeasureSignAndRTTTolerance(t *testing.T) {
	max := protocol.MaxClockSkew
	for _, tc := range []struct {
		name        string
		offset, rtt time.Duration
		out         bool
	}{
		{"in sync", 0, 50 * time.Millisecond, false},
		{"ahead at the limit", max, 0, false},
		{"ahead past the limit", max + time.Second, 0, true},
		{"behind past the limit", -max - time.Second, 0, true},
		{"behind at the limit", -max, 0, false},
		{"ahead, but within the round trip", max + time.Second, 4 * time.Second, false},
		{"behind, but within the round trip", -max - time.Second, 4 * time.Second, false},
		{"ahead beyond the round trip", max + 3*time.Second, 4 * time.Second, true},
		{"far ahead", 365 * 24 * time.Hour, 200 * time.Millisecond, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent, recv := at(tc.offset, tc.rtt)
			m := clockskew.Measure(sent, recv, server)
			if m.Offset != tc.offset || m.RTT != tc.rtt {
				t.Fatalf("Measure = %+v, want offset %v rtt %v", m, tc.offset, tc.rtt)
			}
			if got := m.OutOfRange(); got != tc.out {
				t.Fatalf("OutOfRange = %v, want %v", got, tc.out)
			}
		})
	}
	// A receive time before the send time (a clock step) counts as rtt 0.
	m := clockskew.Measure(server.Add(time.Second), server, server)
	if m.RTT != 0 || m.Offset != time.Second {
		t.Fatalf("negative round trip: %+v", m)
	}
}

func TestMonitorLogsOnChangeOnly(t *testing.T) {
	var buf bytes.Buffer
	mon := clockskew.NewMonitor(slog.New(slog.NewTextHandler(&buf, nil)))
	if st := mon.Status(); st.Measured {
		t.Fatalf("fresh monitor: %+v", st)
	}
	lines := func() []string {
		defer buf.Reset()
		return strings.Split(strings.TrimSpace(buf.String()), "\n")
	}
	observe := func(offset time.Duration) {
		sent, recv := at(offset, 100*time.Millisecond)
		mon.Observe(cloud, sent, recv, server)
	}

	observe(time.Second) // first measurement, in range: nothing to say
	if buf.Len() != 0 {
		t.Fatalf("logged in range: %s", buf.String())
	}
	if st := mon.Status(); !st.Measured || st.OutOfRange {
		t.Fatalf("status %+v", st)
	}

	observe(10 * time.Minute)
	l := lines()
	if len(l) != 1 || !strings.Contains(l[0], "level=WARN") || !strings.Contains(l[0], "offset=10m0s") || !strings.Contains(l[0], "clock=ahead") ||
		!strings.Contains(l[0], "receiver="+cloud) {
		t.Fatalf("out of range: %q", l)
	}
	observe(11 * time.Minute) // unchanged state
	if buf.Len() != 0 {
		t.Fatalf("logged an unchanged state: %s", buf.String())
	}
	if st := mon.Status(); !st.OutOfRange {
		t.Fatalf("status %+v", st)
	}

	observe(0)
	l = lines()
	if len(l) != 1 || !strings.Contains(l[0], "level=INFO") || !strings.Contains(l[0], "back within") {
		t.Fatalf("back in range: %q", l)
	}
	observe(0)
	if buf.Len() != 0 {
		t.Fatalf("logged an unchanged state: %s", buf.String())
	}

	// A first measurement that is out of range warns too.
	buf.Reset()
	mon = clockskew.NewMonitor(slog.New(slog.NewTextHandler(&buf, nil)))
	observe(-time.Hour)
	l = lines()
	if len(l) != 1 || !strings.Contains(l[0], "level=WARN") || !strings.Contains(l[0], "clock=behind") {
		t.Fatalf("first out of range: %q", l)
	}
}

// The primary and the fallback (heartbeat mirror) answer alternately; their
// clocks disagree, so one is in range and the other not. The state stays
// out of range and only the out-of-range receiver's transition is logged,
// once: no flapping (#123 review P2-1).
func TestMonitorTwoReceiversDoNotFlap(t *testing.T) {
	var buf bytes.Buffer
	mon := clockskew.NewMonitor(slog.New(slog.NewTextHandler(&buf, nil)))
	for i := range 10 {
		sent, recv := at(10*time.Minute, 50*time.Millisecond)
		mon.Observe(cloud, sent, recv, server)
		if st := mon.Status(); !st.Measured || !st.OutOfRange {
			t.Fatalf("round %d after the cloud: %+v", i, st)
		}
		sent, recv = at(time.Second, 5*time.Millisecond)
		mon.Observe(relay, sent, recv, server)
		if st := mon.Status(); !st.OutOfRange {
			t.Fatalf("round %d after the relay: %+v", i, st)
		}
	}
	out := buf.String()
	if strings.Count(out, "level=WARN") != 1 || strings.Contains(out, "level=INFO") || !strings.Contains(out, "receiver="+cloud) {
		t.Fatalf("log:\n%s", out)
	}
	// Once the cloud's clock agrees again, the state clears and the cloud
	// logs its return.
	buf.Reset()
	sent, recv := at(time.Second, 50*time.Millisecond)
	mon.Observe(cloud, sent, recv, server)
	if st := mon.Status(); st.OutOfRange {
		t.Fatalf("after the cloud recovered: %+v", st)
	}
	if l := buf.String(); strings.Count(l, "level=INFO") != 1 || !strings.Contains(l, "receiver="+cloud) {
		t.Fatalf("recovery log: %q", l)
	}
}

// Measurements from more than MaxReceivers receivers are ignored.
func TestMonitorBoundsReceivers(t *testing.T) {
	mon := clockskew.NewMonitor(slog.New(slog.DiscardHandler))
	sent, recv := at(0, 0)
	for i := range clockskew.MaxReceivers {
		mon.Observe(fmt.Sprintf("https://r%d.example.com", i), sent, recv, server)
	}
	far, farRecv := at(time.Hour, 0)
	mon.Observe("https://extra.example.com", far, farRecv, server)
	if st := mon.Status(); st.OutOfRange {
		t.Fatalf("a receiver beyond the cap counted: %+v", st)
	}
	// Known receivers still update.
	mon.Observe("https://r0.example.com", far, farRecv, server)
	if st := mon.Status(); !st.OutOfRange {
		t.Fatalf("known receiver ignored: %+v", st)
	}
}

// Concurrent reports log a transition once.
func TestMonitorConcurrent(t *testing.T) {
	var mu sync.Mutex
	var buf bytes.Buffer
	mon := clockskew.NewMonitor(slog.New(slog.NewTextHandler(lockedWriter{&mu, &buf}, nil)))
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sent, recv := at(time.Hour, 0)
			mon.Observe(cloud, sent, recv, server)
			_ = mon.Status()
		}()
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if n := strings.Count(buf.String(), "level=WARN"); n != 1 {
		t.Fatalf("%d warnings, want 1:\n%s", n, buf.String())
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  *bytes.Buffer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
