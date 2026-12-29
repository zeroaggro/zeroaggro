package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"sync"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Receiver paths, relative to an endpoint's base URL (ADR 0002).
const (
	IngestPath    = "/api/v1/ingest"
	HeartbeatPath = "/api/v1/heartbeat"
)

// Retry policy (ADR 0002).
const (
	attemptsPerEndpoint = 4
	baseBackoff         = time.Second
	maxBackoff          = 10 * time.Second
	jitterFraction      = 0.2
	maxRetryAfter       = 30 * time.Second
	// DefaultProbeTimeout bounds the single recovery-probe attempt and the
	// single heartbeat-mirror attempt.
	DefaultProbeTimeout = 5 * time.Second
)

// Endpoint is one receiver: a base URL (no trailing slash) and its bearer
// token.
type Endpoint struct {
	URL   string
	Token string
}

// Options configures a Client. Primary and Transport are required.
type Options struct {
	Primary Endpoint
	// Fallback is optional; a zero URL disables failover.
	Fallback Endpoint
	// RecoveryProbeInterval is how long the client stays in Fallback before
	// it probes the primary again with the current batch.
	RecoveryProbeInterval time.Duration
	// ProbeTimeout bounds each single-attempt send: the recovery probe and
	// the heartbeat mirror to the fallback (default DefaultProbeTimeout).
	// The mirror also gets at most half the heartbeat interval.
	ProbeTimeout time.Duration
	Transport    Transport
	Logger       *slog.Logger

	// Now, Sleep and Jitter are test seams. Defaults: time.Now, a
	// context-aware timer, and a uniform value in [-1, 1).
	Now    func() time.Time
	Sleep  func(ctx context.Context, d time.Duration) error
	Jitter func() float64
}

// Client delivers batches with retries and primary/fallback failover. It is
// safe for concurrent use; the heartbeat and collect loops share one Client,
// and so its failover state.
//
// States: Primary (initial) and Fallback (only with a fallback endpoint).
// See ADR 0002 for the full state machine. A batch that neither endpoint
// accepts is dropped: the agent keeps no queue, and the next complete
// snapshot repairs the receiver's state.
//
// An endpoint that answers 426 upgrade_required no longer accepts this
// agent's protocol version. It gets no request for a backoff of 15 minutes,
// doubling per further 426 up to 6 hours, and is logged at ERROR (once,
// then at most daily); its first 2xx ends that. A primary in that state
// sends the client to Fallback, and only the backoff (not
// RecoveryProbeInterval) times its probes. Only heartbeat-only batches
// probe a refusing endpoint, never a collect batch. When no endpoint can
// be used (no fallback, or both answered 426), batches are dropped without
// any request (ErrUpgradeRequired) until a backoff ends: never a tight
// loop. UpgradeStatus reports the state for the agent's standing issue.
type Client struct {
	opt Options
	log *slog.Logger

	mu         sync.Mutex
	inFallback bool
	lastProbe  time.Time // when Fallback was entered or primary last probed
	// gen counts state changes. A send only enters Fallback if gen is still
	// what it saw at its start, so a primary failure that finishes after
	// another loop already recovered primary cannot flip the state back.
	gen uint64
	// primaryHasSnapshots is true once the primary accepted an ingest batch
	// and no ingest batch went to the fallback since, nor did the client
	// fail over: the primary then holds the agent's current snapshots and
	// the heartbeat mirror may tell the fallback to resolve its copies.
	primaryHasSnapshots bool
	// gates hold the upgrade-required state of the primary and fallback.
	gates [2]gate
	// reported is which gates the latest UpgradeStatus call found set.
	// staleRound is true once one of them cleared since: the collect round
	// that made that call carries a "<host>/protocol" issue that no longer
	// holds, and SendIngest drops its batches until the next call.
	reported   [2]bool
	staleRound bool
}

// NewClient returns a Client in state Primary.
func NewClient(opt Options) (*Client, error) {
	if opt.Primary.URL == "" || opt.Transport == nil {
		return nil, errors.New("ingest: primary endpoint and transport are required")
	}
	if opt.RecoveryProbeInterval <= 0 {
		opt.RecoveryProbeInterval = protocol.DefaultRecoveryProbeInterval
	}
	if opt.ProbeTimeout <= 0 {
		opt.ProbeTimeout = DefaultProbeTimeout
	}
	if opt.Logger == nil {
		opt.Logger = slog.Default()
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Sleep == nil {
		opt.Sleep = sleepCtx
	}
	if opt.Jitter == nil {
		opt.Jitter = func() float64 { return rand.Float64()*2 - 1 }
	}
	return &Client{opt: opt, log: opt.Logger}, nil
}

// InFallback reports whether the client currently sends to the fallback.
func (c *Client) InFallback() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inFallback
}

// SendIngest delivers b to {base}/api/v1/ingest. b must pass Validate (use
// PackBatches). A non-nil error means the batch was not delivered and is
// dropped. A batch of a stale round (UpgradeStatus) is dropped without a
// request.
func (c *Client) SendIngest(ctx context.Context, b protocol.Batch) error {
	body, err := c.encode(b)
	if err != nil {
		return err
	}
	c.mu.Lock()
	stale := c.staleRound
	c.mu.Unlock()
	if stale {
		return dropped(errStaleRound)
	}
	to, err := c.send(ctx, IngestPath, body)
	switch to {
	case toPrimary:
		c.setPrimaryHasSnapshots(true)
	case toFallback:
		c.setPrimaryHasSnapshots(false)
	}
	return err
}

// SendHeartbeat delivers a heartbeat-only batch (current wire version, sent
// now in UTC) to {base}/api/v1/heartbeat.
//
// When the primary accepted it and the client is still in state Primary, the
// heartbeat is then mirrored to the fallback, if one is configured: one
// attempt bounded by ProbeTimeout, never retried, never a failover trigger,
// failures logged at debug level only. Its outcome never changes the
// returned error. The mirror keeps the relay's Dead-Man's-Switch fed. It is
// stamped active_endpoint "primary", which tells the relay that its issues
// of this agent are stale, only once the primary has accepted an ingest
// batch since the client last failed over; before that (also while the
// primary takes heartbeats but refuses ingest) it is stamped "fallback",
// liveness only (ADR 0002 §4, "Heartbeat mirror").
func (c *Client) SendHeartbeat(ctx context.Context, hb protocol.Heartbeat) error {
	b := protocol.Batch{Version: protocol.Version, SentAt: c.opt.Now().UTC(), Heartbeat: hb}
	body, err := c.encode(b)
	if err != nil {
		return err
	}
	to, err := c.send(ctx, HeartbeatPath, body)
	if err != nil {
		return err
	}
	if to == toPrimary {
		c.mirrorHeartbeat(ctx, b)
	}
	return nil
}

// target names the endpoint that accepted a batch.
type target int

const (
	toNone target = iota
	toPrimary
	toFallback
)

// bodies is one batch, encoded for the primary at once and for the fallback
// only when a send path needs it.
//
// Only what the fallback receives carries heartbeat.active_endpoint (ADR
// 0002 §1): "fallback" on a batch delivered there after a failover (with
// failover_reason "upgrade_required" while the primary refuses the agent's
// protocol version, §8), and the heartbeat mirror's stamp. A batch to the
// primary carries none, so a receiver configured as an agent's primary
// (also a relay, in a setup without the cloud) never mistakes the agent's
// normal traffic for a mirror.
type bodies struct {
	batch   protocol.Batch
	primary []byte // no stamp
	// fallback is the batch stamped fallbackStamp, encoded on first use.
	fallback      []byte
	fallbackStamp stamp
}

// forFallback returns the batch encoded for the fallback with s.
func (x *bodies) forFallback(s stamp) ([]byte, error) {
	if x.fallback == nil || x.fallbackStamp != s {
		body, err := encodeStamped(x.batch, s)
		if err != nil {
			return nil, err
		}
		x.fallback, x.fallbackStamp = body, s
	}
	return x.fallback, nil
}

// stamp is what the Client sets on a batch's heartbeat for the endpoint it
// goes to: active_endpoint and failover_reason (both omitted when empty).
type stamp struct {
	endpoint protocol.ActiveEndpoint
	reason   protocol.FailoverReason
}

// failedOver is the stamp of a batch delivered to the fallback after a
// failover; reason is set while the primary refuses the agent's protocol
// version.
func failedOver(reason protocol.FailoverReason) stamp {
	return stamp{endpoint: protocol.ActiveEndpointFallback, reason: reason}
}

// encode validates b and encodes it for the primary. The caller's
// b.Heartbeat.ActiveEndpoint and FailoverReason are ignored. PackBatches
// leaves room for the longest stamp, so a packed batch also fits once
// stamped.
func (c *Client) encode(b protocol.Batch) (*bodies, error) {
	primary, err := encodeStamped(b, stamp{})
	if err != nil {
		return nil, err
	}
	return &bodies{batch: b, primary: primary}, nil
}

// encodeStamped validates and encodes b with its heartbeat stamped s (empty
// fields omit theirs) and enforces protocol.MaxBatchBytes.
func encodeStamped(b protocol.Batch, s stamp) ([]byte, error) {
	b.Heartbeat.ActiveEndpoint, b.Heartbeat.FailoverReason = s.endpoint, s.reason
	if err := b.Validate(); err != nil {
		return nil, fmt.Errorf("ingest: refusing invalid batch: %w", err)
	}
	body, err := json.Marshal(b)
	if err != nil {
		return nil, fmt.Errorf("ingest: encode batch: %w", err)
	}
	if len(body) > protocol.MaxBatchBytes {
		return nil, fmt.Errorf("ingest: batch encodes to %d bytes, over the %d-byte limit", len(body), protocol.MaxBatchBytes)
	}
	return body, nil
}

// mirrorHeartbeat posts b, a heartbeat the primary just accepted, once to the
// fallback. It skips the mirror when the client left Primary meanwhile
// (another loop failed over while this heartbeat was in flight), since the
// fallback is then the active receiver again and gets every batch anyway,
// and while the fallback waits out an upgrade-required backoff.
func (c *Client) mirrorHeartbeat(ctx context.Context, b protocol.Batch) {
	ep := c.fallback()
	if ep.URL == "" {
		return
	}
	c.mu.Lock()
	inFallback, current := c.inFallback, c.primaryHasSnapshots
	var seq uint64
	ok := false
	if !inFallback {
		seq, ok = c.gates[ep.idx].claim(c.opt.Now(), HeartbeatPath)
	}
	c.mu.Unlock()
	if inFallback {
		return
	}
	if !ok {
		c.log.Debug("ingest: heartbeat mirror skipped; the fallback waits out its upgrade-required backoff", "url", ep.URL)
		return
	}
	// The mirror is liveness while the client is in Primary: never a
	// failover reason.
	s := stamp{endpoint: protocol.ActiveEndpointFallback}
	if current {
		s.endpoint = protocol.ActiveEndpointPrimary
	}
	body, err := encodeStamped(b, s)
	if err != nil {
		c.log.Debug("ingest: heartbeat mirror not sent", "error", err)
		return
	}
	mctx, cancel := context.WithTimeout(ctx, mirrorTimeout(c.opt.ProbeTimeout, b.Heartbeat.IntervalSec))
	defer cancel()
	err = c.opt.Transport.Post(mctx, ep.URL+HeartbeatPath, ep.Token, body)
	c.settle(ep, seq, err)
	if err != nil && !IsUpgradeRequired(err) {
		c.log.Debug("ingest: heartbeat mirror to fallback failed", "url", ep.URL, "error", err)
	}
}

// mirrorTimeout bounds the heartbeat mirror: ProbeTimeout, but at most half
// the heartbeat interval. The mirror runs inside the heartbeat loop, so a
// fallback that never answers must not delay the next primary heartbeat
// toward the primary's Dead-Man's-Switch grace (3 intervals).
func mirrorTimeout(probe time.Duration, intervalSec int) time.Duration {
	if half := time.Duration(intervalSec) * time.Second / 2; half > 0 && half < probe {
		return half
	}
	return probe
}

// setPrimaryHasSnapshots records where the last ingest batch went.
func (c *Client) setPrimaryHasSnapshots(v bool) {
	c.mu.Lock()
	c.primaryHasSnapshots = v
	c.mu.Unlock()
}

// dropped is the error of a batch no endpoint accepted.
func dropped(err error) error { return fmt.Errorf("ingest: batch dropped: %w", err) }

// send runs the failover state machine for one batch and reports which
// endpoint accepted it. The lock is never held across network I/O.
func (c *Client) send(ctx context.Context, path string, body *bodies) (target, error) {
	primary, fallback := c.primary(), c.fallback()
	hasFallback := fallback.URL != ""
	now := c.opt.Now()

	c.mu.Lock()
	pg, fg := &c.gates[primary.idx], &c.gates[fallback.idx]
	if hasFallback {
		switch {
		case pg.active && !c.inFallback:
			// The primary refuses this protocol version (its 426 raced
			// another send's state change): the fallback is the receiver.
			c.enterFallbackLocked(now)
		case !pg.active && c.inFallback && fg.closed(now, path):
			// The fallback refuses this protocol version: back to the
			// primary, which then gets its full retries again.
			c.inFallback = false
			c.gen++
		}
	}
	gen := c.gen
	inFallback := c.inFallback && hasFallback
	var pseq uint64
	pok, probe := true, false
	switch {
	case !inFallback:
		pseq, pok = pg.claim(now, path)
	case pg.active:
		// Only the upgrade-required backoff times these probes, and only
		// a heartbeat-only batch makes them.
		pseq, probe = pg.claim(now, path)
	case now.Sub(c.lastProbe) >= c.opt.RecoveryProbeInterval || now.Before(c.lastProbe):
		c.lastProbe = now
		pseq, probe = pg.seq, true
	}
	fClosed := hasFallback && fg.closed(now, path)
	c.mu.Unlock()

	if !inFallback {
		if !pok {
			return toNone, dropped(c.waitErr(primary))
		}
		perr := c.sendTo(ctx, primary, path, body.primary)
		c.settle(primary, pseq, perr)
		if perr == nil {
			return toPrimary, nil
		}
		if !hasFallback || ctx.Err() != nil {
			return toNone, dropped(perr)
		}
		switch {
		case fClosed:
			return toNone, dropped(errors.Join(perr, c.waitErr(fallback)))
		case IsUpgradeRequired(perr):
			// Logged by settle (rate limited).
			c.mu.Lock()
			if !c.inFallback {
				c.enterFallbackLocked(c.opt.Now())
			}
			c.mu.Unlock()
		case failsOver(perr):
			if c.enterFallback(gen) {
				c.log.Warn("ingest: primary unavailable, failing over", "primary", primary.URL, "fallback", fallback.URL, "error", perr)
			}
		default:
			return toNone, dropped(perr)
		}
		if ferr := c.sendFallback(ctx, fallback, path, body); ferr != nil {
			return toNone, dropped(errors.Join(perr, ferr))
		}
		return toFallback, nil
	}

	if fClosed && !probe {
		// Both endpoints refuse this protocol version, and neither takes
		// this batch (a backoff not over, or a collect batch): no request
		// at all.
		return toNone, dropped(errors.Join(c.waitErr(primary), c.waitErr(fallback)))
	}
	var probeErr error
	if probe {
		if probeErr = c.probePrimary(ctx, path, body.primary, pseq); probeErr == nil {
			return toPrimary, nil
		}
		if ctx.Err() != nil {
			return toNone, fmt.Errorf("ingest: primary probe: %w", ctx.Err())
		}
	}
	if fClosed {
		return toNone, dropped(errors.Join(probeErr, c.waitErr(fallback)))
	}
	ferr := c.sendFallback(ctx, fallback, path, body)
	if ferr == nil {
		return toFallback, nil
	}
	if probe || ctx.Err() != nil {
		return toNone, dropped(errors.Join(probeErr, ferr))
	}
	// The fallback failed and primary was not tried for this batch: give
	// primary one attempt before dropping, since it may have recovered since
	// the last probe. This restarts the probe clock so the other loop does
	// not probe at the same time. A primary in its upgrade-required backoff
	// gets nothing.
	c.mu.Lock()
	waiting := pg.active
	if !waiting {
		c.lastProbe = c.opt.Now()
		pseq = pg.seq
	}
	c.mu.Unlock()
	if waiting {
		return toNone, dropped(errors.Join(ferr, c.waitErr(primary)))
	}
	if perr := c.probePrimary(ctx, path, body.primary, pseq); perr != nil {
		return toNone, dropped(errors.Join(ferr, perr))
	}
	return toPrimary, nil
}

// sendFallback sends the batch, stamped for the fallback, to the fallback
// unless it waits out its upgrade-required backoff. While the primary
// refuses the agent's protocol version the stamp says so
// (failover_reason "upgrade_required"), so the fallback does not read the
// failover as the primary being unreachable.
func (c *Client) sendFallback(ctx context.Context, ep endpoint, path string, body *bodies) error {
	c.mu.Lock()
	var reason protocol.FailoverReason
	if c.gates[c.primary().idx].active {
		reason = protocol.FailoverReasonUpgradeRequired
	}
	seq, ok := c.gates[ep.idx].claim(c.opt.Now(), path)
	c.mu.Unlock()
	if !ok {
		return c.waitErr(ep)
	}
	fb, err := body.forFallback(failedOver(reason))
	if err != nil {
		return err
	}
	err = c.sendTo(ctx, ep, path, fb)
	c.settle(ep, seq, err)
	return err
}

// probePrimary makes one short attempt on primary (seq from claiming its
// gate). On success it switches the client back to Primary. A rejection
// (4xx) is logged like any other, so a rotated primary token is named rather
// than reported as an outage; a repeated 426 only at debug level.
func (c *Client) probePrimary(ctx context.Context, path string, body []byte, seq uint64) error {
	ep := c.primary()
	pctx, cancel := context.WithTimeout(ctx, c.opt.ProbeTimeout)
	err := c.opt.Transport.Post(pctx, ep.URL+path, ep.Token, body)
	cancel()
	c.settle(ep, seq, err)
	switch {
	case err == nil:
		c.leaveFallback()
		c.log.Info("ingest: primary recovered, switching back", "url", ep.URL)
		return nil
	case ctx.Err() != nil:
		return &EndpointError{Endpoint: ep.name, URL: ep.URL, Err: ctx.Err()}
	case IsUpgradeRequired(err):
	case !retryable(err):
		c.logRejected(ep, err)
	default:
		c.log.Info("ingest: primary still unavailable, staying on fallback", "url", ep.URL, "error", err)
	}
	return &EndpointError{Endpoint: ep.name, URL: ep.URL, Err: err}
}

// settle records an endpoint's answer in its upgrade-required gate: any 2xx
// clears it, a 426 upgrade_required sets it or doubles its backoff. seq is
// what claiming the gate returned before the request. Other answers leave
// the gate alone.
func (c *Client) settle(ep endpoint, seq uint64, err error) {
	var he *HTTPError
	switch {
	case err == nil:
		c.mu.Lock()
		was := c.gates[ep.idx].accept()
		stale := was && c.reported[ep.idx] && !c.staleRound
		if stale {
			c.staleRound = true
		}
		c.mu.Unlock()
		if was {
			c.log.Info("ingest: "+ep.name+" endpoint accepts this agent's protocol version again", "endpoint", ep.name, "url", ep.URL)
		}
		if stale {
			c.log.Info("ingest: dropping the batches of the collect round under way; it was gathered while the "+ep.name+" endpoint refused, and the next round is current", "endpoint", ep.name)
		}
	case errors.As(err, &he) && he.UpgradeRequired():
		jitter, now := c.opt.Jitter(), c.opt.Now()
		c.mu.Lock()
		g := &c.gates[ep.idx]
		changed, began, log := g.reject(now, seq, he.MinVersion, jitter)
		wait := g.wait
		c.mu.Unlock()
		switch {
		case log:
			attrs := []any{"endpoint", ep.name, "url", ep.URL, "agent_protocol", protocol.Version, "next_attempt_in", wait.Round(time.Second).String()}
			if he.MinVersion > 0 {
				attrs = append(attrs, "oldest_accepted", he.MinVersion)
			}
			c.log.Error("ingest: "+ep.name+" endpoint no longer accepts this agent's protocol version (426 upgrade_required); "+
				"upgrade zeroaggro-agent. It gets no request until the backoff ends", attrs...)
		case began:
			// Refused again within a day of the last ERROR (it flaps).
			c.log.Info("ingest: "+ep.name+" endpoint refuses this agent's protocol version again (426 upgrade_required); "+
				"logged at ERROR at most once a day", "endpoint", ep.name, "url", ep.URL, "next_attempt_in", wait.Round(time.Second).String())
		case changed:
			c.log.Debug("ingest: "+ep.name+" endpoint still requires a newer agent", "url", ep.URL, "next_attempt_in", wait.Round(time.Second).String())
		}
	}
}

// waitErr is the error of an endpoint skipped because it waits out its
// upgrade-required backoff.
func (c *Client) waitErr(ep endpoint) error {
	return &EndpointError{Endpoint: ep.name, URL: ep.URL, Err: errUpgradeWait}
}

// UpgradeStatus reports which endpoints refuse the agent's protocol version
// (their latest answer was 426 upgrade_required). It does no I/O.
//
// Each call starts a collect round: the protocol collector, the one caller,
// makes it once per round, before the round's batches are sent. When an
// endpoint this call reported as refusing accepts again (a heartbeat probe
// found it so) before the next call, SendIngest drops the batches sent
// until then without a request, since their "<host>/protocol" snapshot
// still names the refusal; the next round carries the current state. A
// client whose UpgradeStatus is never called (agent -once) drops none.
func (c *Client) UpgradeStatus() UpgradeStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := UpgradeStatus{HasFallback: c.opt.Fallback.URL != ""}
	c.staleRound = false
	for _, ep := range []endpoint{c.primary(), c.fallback()} {
		g := c.gates[ep.idx]
		c.reported[ep.idx] = g.active && ep.URL != ""
		if c.reported[ep.idx] {
			st.Rejecting = append(st.Rejecting, UpgradeRejection{Endpoint: ep.name, URL: ep.URL, MinVersion: g.minVer})
		}
	}
	return st
}

// enterFallback switches to Fallback unless the state changed since the
// caller read gen, and reports whether it switched. Entering Fallback starts
// the recovery-probe clock.
func (c *Client) enterFallback(gen uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inFallback || c.gen != gen {
		return false
	}
	c.enterFallbackLocked(c.opt.Now())
	return true
}

// enterFallbackLocked switches to Fallback; c.mu is held.
func (c *Client) enterFallbackLocked(now time.Time) {
	c.inFallback = true
	c.primaryHasSnapshots = false
	c.gen++
	c.lastProbe = now
}

// leaveFallback switches to Primary.
func (c *Client) leaveFallback() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inFallback {
		c.inFallback = false
		c.gen++
	}
}

type endpoint struct {
	name string // "primary" or "fallback"
	idx  int    // index into Client.gates
	Endpoint
}

func (c *Client) primary() endpoint {
	return endpoint{name: "primary", idx: 0, Endpoint: c.opt.Primary}
}
func (c *Client) fallback() endpoint {
	return endpoint{name: "fallback", idx: 1, Endpoint: c.opt.Fallback}
}

// EndpointError is a delivery failure on one endpoint after its retries.
type EndpointError struct {
	// Endpoint is "primary" or "fallback".
	Endpoint string
	URL      string
	Err      error
}

func (e *EndpointError) Error() string {
	return fmt.Sprintf("%s endpoint %s: %v", e.Endpoint, e.URL, e.Err)
}

func (e *EndpointError) Unwrap() error { return e.Err }

// sendTo posts body to one endpoint with up to attemptsPerEndpoint attempts.
func (c *Client) sendTo(ctx context.Context, ep endpoint, path string, body []byte) error {
	var err error
	for attempt := 0; attempt < attemptsPerEndpoint; attempt++ {
		err = c.opt.Transport.Post(ctx, ep.URL+path, ep.Token, body)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return &EndpointError{Endpoint: ep.name, URL: ep.URL, Err: ctx.Err()}
		}
		if !retryable(err) {
			if !IsUpgradeRequired(err) { // settle logs it, rate limited
				c.logRejected(ep, err)
			}
			return &EndpointError{Endpoint: ep.name, URL: ep.URL, Err: err}
		}
		if attempt == attemptsPerEndpoint-1 {
			break
		}
		delay := c.backoff(attempt, err)
		c.log.Debug("ingest: retrying", "endpoint", ep.name, "attempt", attempt+1, "delay", delay, "error", err)
		if serr := c.opt.Sleep(ctx, delay); serr != nil {
			return &EndpointError{Endpoint: ep.name, URL: ep.URL, Err: serr}
		}
	}
	c.log.Warn("ingest: endpoint failed after retries", "endpoint", ep.name, "url", ep.URL, "attempts", attemptsPerEndpoint, "error", err)
	return &EndpointError{Endpoint: ep.name, URL: ep.URL, Err: err}
}

// logRejected explains a non-retryable response.
func (c *Client) logRejected(ep endpoint, err error) {
	var he *HTTPError
	if !errors.As(err, &he) {
		c.log.Error("ingest: request failed", "endpoint", ep.name, "url", ep.URL, "error", err)
		return
	}
	switch he.Status {
	case http.StatusUnauthorized:
		c.log.Error("ingest: "+ep.name+" endpoint rejected the agent token; check "+ep.name+"_token",
			"endpoint", ep.name, "url", ep.URL, "status", he.Status)
	case http.StatusForbidden:
		c.log.Error("ingest: "+ep.name+" endpoint refused the batch; a source_id may belong to another agent "+
			"(e.g. two hosts with the same hostname) or use the reserved zeroaggro/ prefix: set hostname or the collector's source_id in the config",
			"endpoint", ep.name, "url", ep.URL, "status", he.Status, "body", he.Body)
	default:
		c.log.Error("ingest: "+ep.name+" endpoint rejected the batch", "endpoint", ep.name, "url", ep.URL, "status", he.Status, "body", he.Body)
	}
}

// backoff is the delay before retry number attempt+1: 1s, 2s, 4s with ±20%
// jitter, capped at 10s; a Retry-After on 429/503 replaces it, capped at 30s.
func (c *Client) backoff(attempt int, err error) time.Duration {
	var he *HTTPError
	if errors.As(err, &he) && he.RetryAfter > 0 &&
		(he.Status == http.StatusTooManyRequests || he.Status == http.StatusServiceUnavailable) {
		return min(he.RetryAfter, maxRetryAfter)
	}
	d := baseBackoff << attempt
	j := max(-1, min(1, c.opt.Jitter()))
	d = time.Duration(float64(d) * (1 + jitterFraction*j))
	return min(d, maxBackoff)
}

// retryable: 408, 429, 5xx and transport failures. Other statuses are final.
func retryable(err error) bool {
	var he *HTTPError
	if !errors.As(err, &he) {
		return true
	}
	return he.Status == http.StatusRequestTimeout || he.Status == http.StatusTooManyRequests || he.Status >= 500
}

// failsOver reports whether an exhausted primary error moves to the
// fallback: exactly the retryable class. 4xx (including 401) never does.
func failsOver(err error) bool { return retryable(err) }

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
