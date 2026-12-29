package ingest

import (
	"errors"
	"fmt"
	"time"
)

// Upgrade-required backoff (ADR 0002 §4, "426 upgrade_required").
const (
	// UpgradeBackoffMin is how long an endpoint that answered 426
	// upgrade_required gets no request; every further 426 doubles it.
	UpgradeBackoffMin = 15 * time.Minute
	// UpgradeBackoffMax caps the doubling.
	UpgradeBackoffMax = 6 * time.Hour
	// upgradeJitter spreads the waits of a fleet cut off at once (±10 %).
	upgradeJitter = 0.1
	// upgradeLogEvery is how often a still-rejecting endpoint is logged at
	// ERROR again after the first time.
	upgradeLogEvery = 24 * time.Hour
)

// ErrUpgradeRequired is matched (via errors.Is) by a send error when a
// receiver answered 426 upgrade_required (it no longer accepts this agent's
// protocol version), when the client sent nothing because every endpoint
// it could use still waits out its upgrade-required backoff, and when it
// dropped a collect batch gathered while a receiver refused the agent. Only
// upgrading the agent fixes it; the client already logs it (at ERROR, rate
// limited), so callers may log it at a lower level.
var ErrUpgradeRequired = errors.New("ingest: receiver requires a newer agent (426 upgrade_required)")

// errUpgradeWait is a batch dropped without a request: the endpoint is in
// its upgrade-required backoff, or still refuses and the batch is a collect
// batch, which never probes it (gate.closed).
var errUpgradeWait = fmt.Errorf("%w; waiting out the backoff, no request sent", ErrUpgradeRequired)

// errStaleRound is a collect batch dropped without a request: it belongs to
// the round that read UpgradeStatus while an endpoint refused, and that
// endpoint accepts again since, so the batch's "<host>/protocol" snapshot
// no longer holds (Client.UpgradeStatus).
var errStaleRound = fmt.Errorf("%w; collected while a receiver refused the agent, which it accepts again since: no request sent, the next round is current", ErrUpgradeRequired)

// UpgradeStatus is the client's view of which receivers refuse the agent's
// protocol version (Client.UpgradeStatus).
type UpgradeStatus struct {
	// Rejecting lists the endpoints whose latest answer was 426
	// upgrade_required, the primary first. Empty when none.
	Rejecting []UpgradeRejection
	// HasFallback reports whether a fallback endpoint is configured.
	HasFallback bool
}

// UpgradeRejection is one endpoint that answered 426 upgrade_required.
type UpgradeRejection struct {
	// Endpoint is "primary" or "fallback".
	Endpoint string
	// URL is the endpoint's configured base URL.
	URL string
	// MinVersion is the oldest protocol version the endpoint accepts, from
	// its 426 body (min_protocol_version); 0 when it named none.
	MinVersion int
}

// gate is one endpoint's upgrade-required state, guarded by Client.mu. A
// 426 upgrade_required answer sets it, any 2xx answer clears it. While set
// and before next, the endpoint gets no request at all; at next one
// heartbeat-only batch probes it (never a collect batch, see closed), and
// each further 426 doubles the wait from UpgradeBackoffMin up to
// UpgradeBackoffMax. The state lives in memory only: a restarted
// agent (also one that just updated itself) asks again at once.
type gate struct {
	active  bool
	backoff time.Duration // un-jittered wait after the latest 426
	wait    time.Duration // jittered backoff that set next
	next    time.Time     // no request before this
	minVer  int           // MinVersion of the latest 426
	// seq changes with every recorded 426 and every clear, so of two
	// answers to requests sent under one state only the first counts:
	// two concurrent 426s double the wait once, not twice.
	seq uint64
	// loggedAt is the last ERROR log; zero = never. A 2xx keeps it, so an
	// endpoint that flaps between 426 and 2xx (a rolling deploy, one bad
	// pod behind a load balancer) still logs at ERROR at most once per
	// upgradeLogEvery.
	loggedAt time.Time
}

// parked reports whether the endpoint must get no request at now. A next
// more than one wait ahead means the clock went back: the gate is due then,
// rather than parked for as long as the jump.
func (g *gate) parked(now time.Time) bool {
	if !g.active {
		return false
	}
	d := g.next.Sub(now)
	return d > 0 && d <= g.wait
}

// closed reports whether a batch for path must not go to the endpoint at
// now. A clear gate is open. A set gate is closed to collect batches
// (IngestPath) for as long as it is set: such a batch may have been
// gathered while the endpoint refused, and then its "<host>/protocol"
// snapshot still says so, so it must never be the request that finds the
// endpoint accepting again. Only a heartbeat-only batch (HeartbeatPath)
// probes a set gate, once its backoff is over (ADR 0002 §8).
func (g *gate) closed(now time.Time, path string) bool {
	return g.active && (path != HeartbeatPath || g.parked(now))
}

// claim reserves a request for path to the endpoint at now and returns the
// state's seq for settle. It is false while the gate is closed to path. A
// due gate stays set but moves next one wait ahead, so concurrent sends do
// not probe it at the same time (and a probe that gets no answer waits as
// long as a 426 would have).
func (g *gate) claim(now time.Time, path string) (uint64, bool) {
	if g.closed(now, path) {
		return 0, false
	}
	if g.active {
		g.next = now.Add(g.wait)
	}
	return g.seq, true
}

// reject records a 426 answer to a request claimed under seq and reports
// whether it changed the state, whether it began a refusal (the gate was
// clear) and whether to log it at ERROR: the first 426, then at most once
// per upgradeLogEvery, also across 2xx answers in between.
func (g *gate) reject(now time.Time, seq uint64, minVer int, jitter float64) (changed, began, log bool) {
	if g.seq != seq {
		// Another answer already moved the state since this request was
		// claimed.
		return false, false, false
	}
	if g.active {
		g.backoff = min(2*g.backoff, UpgradeBackoffMax)
	} else {
		g.active, g.backoff, began = true, UpgradeBackoffMin, true
	}
	j := max(-1, min(1, jitter))
	g.wait = time.Duration(float64(g.backoff) * (1 + upgradeJitter*j))
	g.next = now.Add(g.wait)
	g.minVer = minVer
	g.seq++
	if g.loggedAt.IsZero() || now.Sub(g.loggedAt) >= upgradeLogEvery || now.Before(g.loggedAt) {
		g.loggedAt = now
		log = true
	}
	return true, began, log
}

// accept records a 2xx answer and reports whether the gate was set. The
// ERROR rate limit (loggedAt) survives it.
func (g *gate) accept() bool {
	if !g.active {
		return false
	}
	*g = gate{seq: g.seq + 1, loggedAt: g.loggedAt}
	return true
}
