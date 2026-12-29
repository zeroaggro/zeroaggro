// Package clockskew measures the agent's clock against its receivers'.
//
// Every accepted ingest answer carries the receiver's server_time
// (api.IngestAck). Receivers drop metric samples dated more than
// protocol.MaxClockSkew after their own clock, so an agent whose clock runs
// ahead silently loses its metrics. The Monitor turns those answers into a
// state the clock collector reports as a standing issue, and logs when the
// state changes.
package clockskew

import (
	"log/slog"
	"sync"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Measurement is one comparison of the agent's clock with a receiver's.
type Measurement struct {
	// Offset is how far the agent's clock is ahead of the receiver's
	// (negative: behind), taken at the midpoint of the request.
	Offset time.Duration
	// RTT is the request's round trip by the agent's clock. The receiver
	// stamped server_time somewhere inside it, so Offset is only known to
	// within RTT/2.
	RTT time.Duration
}

// Measure compares the agent's clock with a receiver's from one request:
// sent and received are the agent's clock before sending and after the
// answer arrived, server the server_time of the answer.
func Measure(sent, received, server time.Time) Measurement {
	rtt := received.Sub(sent)
	if rtt < 0 {
		rtt = 0
	}
	return Measurement{Offset: sent.Add(rtt / 2).Sub(server), RTT: rtt}
}

// OutOfRange reports whether the agent's clock is certainly off by more than
// protocol.MaxClockSkew: even the most favourable placement of server_time
// within the round trip leaves |Offset| above it. Network delay alone never
// makes a measurement out of range.
func (m Measurement) OutOfRange() bool {
	off := m.Offset
	if off < 0 {
		off = -off
	}
	return off-m.RTT/2 > protocol.MaxClockSkew
}

// Status is the Monitor's state over the latest measurement of every
// receiver.
type Status struct {
	// Measured is false until the first measurement.
	Measured bool
	// OutOfRange: the latest measurement of at least one receiver is out
	// of range. The primary and the fallback (which gets a heartbeat
	// mirror) may disagree when their own clocks differ; any receiver
	// that drops the agent's samples is worth the warning.
	OutOfRange bool
}

// MaxReceivers bounds how many receivers a Monitor tracks. An agent has at
// most two (primary and fallback); measurements from further receivers are
// ignored.
const MaxReceivers = 4

// Monitor keeps the latest measurement per receiver. It is safe for
// concurrent use: the heartbeat loop, the collect loop and the fallback
// mirror all report to it.
type Monitor struct {
	log *slog.Logger

	mu   sync.Mutex
	last map[string]Measurement
}

// NewMonitor returns a Monitor that logs state changes to log
// (slog.Default() if nil).
func NewMonitor(log *slog.Logger) *Monitor {
	if log == nil {
		log = slog.Default()
	}
	return &Monitor{log: log, last: make(map[string]Measurement, 2)}
}

// Observe records one answer of receiver (its origin, scheme://host[:port];
// never a URL with credentials or a token; see Measure for the times). Per
// receiver it logs a warning when the clock goes out of range (also on the
// first measurement) and an info line when it is back in range; an
// unchanged state logs nothing. The decision and the log line happen under
// the Monitor's lock, so concurrent observations log in the order they are
// stored.
func (m *Monitor) Observe(receiver string, sent, received, server time.Time) {
	meas := Measure(sent, received, server)
	out := meas.OutOfRange()
	m.mu.Lock()
	defer m.mu.Unlock()
	prev, known := m.last[receiver]
	if !known && len(m.last) >= MaxReceivers {
		return
	}
	m.last[receiver] = meas
	wasOut := known && prev.OutOfRange()

	offset := meas.Offset.Round(time.Second).String()
	switch {
	case out && !wasOut:
		dir := "ahead"
		if meas.Offset < 0 {
			dir = "behind"
		}
		m.log.Warn("clock: the system clock differs from the receiver's by more than the allowed skew, so metric samples carry wrong times and receivers drop those dated in their future; sync the clock (NTP)",
			"receiver", receiver, "offset", offset, "clock", dir, "max_skew", protocol.MaxClockSkew.String())
	case !out && wasOut:
		m.log.Info("clock: the system clock is back within the allowed skew of the receiver's", "receiver", receiver, "offset", offset)
	}
}

// Status returns the state over the latest measurement of every receiver.
func (m *Monitor) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := Status{Measured: len(m.last) > 0}
	for _, meas := range m.last {
		if meas.OutOfRange() {
			st.OutOfRange = true
		}
	}
	return st
}
