package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/store"
	"github.com/zeroaggro/zeroaggro/pkg/reconciler"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

// DeliverPending makes one delivery pass: every due delivery of every scope,
// scope by scope. The delivery loop calls it (on wake-up and every
// DeliveryPoll); it is exported for tests and manual triggers.
//
// Each delivery is claimed under the scope lock (store.ClaimDelivery), sent
// to the sink without the lock, and recorded under the lock again
// (CommitDelivery, FailDelivery), so a slow or hanging sink call never
// blocks ingest, Dead-Man's-Switch heartbeats or shutdown of the scope. A
// row that changed while its call was in flight is merged at commit and,
// if it still owes a delivery, wakes the delivery loop again. A successful
// call is always recorded, on a context detached from ctx (bounded by
// commitTimeout), so a shutdown does not lose a posted message's ID.
//
// Delivery is at-least-once: the pending action stays in the store until
// it is committed, so a crash or restart retries it. A failed delivery is
// retried after backoff(attempts) (see BackoffBase, BackoffMax) or
// Telegram's retry_after, whichever is longer. A failure that says the
// sink itself is down (sinkDown) also pauses every delivery to that sink,
// in this scope and every later one, for BackoffBase or the retry_after
// (a refusal of one message does not, and neither does a local error in
// the relay, which is logged as a bug; see classifyFailure);
// so a pass makes at most one call to a dead sink. Once a delivery of a
// (sink, issue) fails or cannot be claimed, the rest of that (sink, issue)
// is skipped for the pass, so a newer occurrence is never shown before the
// old message is resolved (store.PendingDeliveries).
func (e *Engine) DeliverPending(ctx context.Context) error {
	scopes, err := e.st.DueScopes(ctx, e.clock())
	if err != nil {
		return err
	}
	var errs []error
	for _, sc := range scopes {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := e.deliverScope(ctx, sc); err != nil {
			errs = append(errs, fmt.Errorf("deliver %s: %w", sc.Source, err))
		}
	}
	return errors.Join(errs...)
}

// commitTimeout bounds the store write that records a finished sink call.
// It runs on a context detached from the pass, so it completes even after
// the engine's context is cancelled; it also bounds how long the loops take
// to stop after that cancel (an in-flight call is cancelled at once, but a
// sink may first spend up to its own rollback bound: a Home Assistant Open
// cancelled during its push dismisses its notification within
// hasink.RollbackTimeout, 5 s).
const commitTimeout = 5 * time.Second

// recordCtx returns the context for recording a sink call's outcome.
func recordCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
}

type sinkIssue struct{ sink, issue string }

func (e *Engine) deliverScope(ctx context.Context, sc reconciler.Scope) error {
	var ds []store.Delivery
	err := e.withScope(sc, func() (err error) {
		ds, err = e.st.PendingDeliveries(ctx, sc, e.clock())
		return err
	})
	if err != nil {
		return err
	}
	failed := map[sinkIssue]bool{}
	for _, d := range ds {
		k := sinkIssue{d.Key.SinkID, d.Key.IssueID}
		if failed[k] {
			continue
		}
		s := e.sinks[d.Key.SinkID]
		if s == nil {
			// Start's RetainSinks drops rows of unconfigured sinks and Commit
			// only routes to configured ones, so this is a bug; keep the row.
			e.log.Error("delivery for an unknown sink", "sink", d.Key.SinkID, "issue", d.Key.IssueID)
			failed[k] = true
			continue
		}
		if e.isPaused(d.Key.SinkID) {
			failed[k] = true // flood control: try again once the pause ends
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		var l store.DeliveryLease
		var ok bool
		err := e.withScope(sc, func() (err error) {
			l, ok, err = e.st.ClaimDelivery(ctx, d.Key, e.clock())
			return err
		})
		if err != nil {
			return err
		}
		if !ok {
			// Delivered, resolved or leased (a refresh, another pass)
			// since the listing: the next pass sees the current state.
			failed[k] = true
			continue
		}
		delivered, err := e.deliver(ctx, sc, s, l)
		if err != nil {
			return err
		}
		if !delivered {
			failed[k] = true
		}
	}
	return nil
}

// deliver makes the sink call of lease l without the scope lock and then
// records its outcome under the lock. It reports whether the call
// succeeded; an error means the outcome could not be recorded or ctx was
// cancelled.
func (e *Engine) deliver(ctx context.Context, sc reconciler.Scope, s sink.Sink, l store.DeliveryLease) (bool, error) {
	msg, callErr := sink.Deliver(ctx, s, l.Event(), l.MessageID)
	rctx, cancel := recordCtx(ctx)
	defer cancel()
	if callErr != nil && ctx.Err() != nil {
		// Shutting down: not the sink's fault, and nothing to count.
		if err := e.withScope(sc, func() error { return e.st.ReleaseDelivery(rctx, l, msg, e.clock()) }); err != nil {
			e.log.Warn("release of a cancelled delivery failed", "sink", l.Key.SinkID, "issue", l.Key.IssueID, "err", err)
		}
		return false, ctx.Err()
	}
	if callErr != nil {
		now := e.clock()
		e.recordFailure(rctx, l.Key.SinkID, callErr, now)
		delay := backoff(l.Attempts)
		if ra, ok := sink.RetryAfter(callErr); ok {
			delay = max(delay, ra)
		}
		if e.onSinkError(l.Key.SinkID, l.Key.IssueID, callErr, now) != localFailure {
			e.log.Warn("delivery failed", "sink", l.Key.SinkID, "issue", l.Key.IssueID, "action", l.Action,
				"attempt", l.Attempts+1, "retry_in", delay, "kind", sink.ErrorKindOf(callErr), "err", callErr)
		}
		return false, e.withScope(sc, func() error {
			return e.st.FailDelivery(rctx, l, msg, now, now.Add(delay), callErr.Error())
		})
	}
	e.recordSuccess(rctx, l.Key.SinkID, e.clock())
	var res store.CommitResult
	err := e.withScope(sc, func() (err error) {
		res, err = e.st.CommitDelivery(rctx, l, msg, e.clock())
		return err
	})
	if err != nil {
		e.log.Error("delivered, but the outcome could not be stored; it is delivered again",
			"sink", l.Key.SinkID, "issue", l.Key.IssueID, "action", l.Action, "message", msg, "err", err)
		return true, err
	}
	if res.Pending {
		e.wakeDelivery() // the row changed in flight and owes another delivery
	}
	return true, nil
}

// backoff is the retry delay after attempts earlier failures (this one not
// counted): BackoffBase · 2^attempts, capped at BackoffMax.
func backoff(attempts int) time.Duration {
	d := BackoffBase
	for i := 0; i < attempts && d < BackoffMax; i++ {
		d *= 2
	}
	return min(d, BackoffMax)
}

// sinkFailure is what a failed sink call says about the sink. Whatever the
// kind, the row stays pending and backs off; the kind only decides the
// pause and the log level.
type sinkFailure int

const (
	// sinkRefused: the target refused this one call (sink.IsPermanent, e.g.
	// a genuine Telegram Bot API 4xx such as "chat not found"). The sink
	// itself works: no pause.
	sinkRefused sinkFailure = iota
	// sinkDown: the sink, or the way to it, failed (transport, DNS, timeout,
	// 429, 5xx, a reply that is not a Bot API answer). The outcome is
	// unknown and the next call would likely fail too: pause the sink.
	sinkDown
	// localFailure: the call failed in the relay itself, before or apart
	// from Telegram (e.g. a request that cannot be encoded, an unexpected
	// cancellation). It says nothing about the sink, so no pause; it is a
	// bug, so it is logged as an error.
	localFailure
)

// classifyFailure classifies err, a failed sink call's error, with the
// shared sink classification: sink.IsPermanent is a refusal,
// sink.IsUnavailable a sink that is down, anything else a local failure.
func classifyFailure(err error) sinkFailure {
	switch {
	case sink.IsPermanent(err):
		return sinkRefused
	case sink.IsUnavailable(err):
		return sinkDown
	}
	return localFailure
}

// onSinkError handles a failed call to sinkID for issue and returns its
// kind: a sink that is down is paused for BackoffBase, or the sink's
// RetryAfter (e.g. Telegram's retry_after) if longer; a local failure is logged as an error (a bug).
// Refusals and sink failures are left to the caller to report.
func (e *Engine) onSinkError(sinkID, issue string, err error, now time.Time) sinkFailure {
	kind := classifyFailure(err)
	switch kind {
	case sinkDown:
		e.pause(sinkID, now.Add(pauseFor(err)))
	case localFailure:
		e.log.Error("sink call failed in the relay itself, not at the sink (bug); retrying with backoff",
			"sink", sinkID, "issue", issue, "err", err)
	}
	return kind
}

// pauseFor is how long a sink that failed with err is paused: BackoffBase,
// or the sink's RetryAfter if longer.
func pauseFor(err error) time.Duration {
	d := BackoffBase
	if ra, ok := sink.RetryAfter(err); ok {
		d = max(d, ra)
	}
	return d
}

func (e *Engine) pause(sinkID string, until time.Time) {
	e.pauseMu.Lock()
	defer e.pauseMu.Unlock()
	if until.After(e.paused[sinkID]) {
		e.paused[sinkID] = until
	}
}

func (e *Engine) isPaused(sinkID string) bool {
	e.pauseMu.Lock()
	defer e.pauseMu.Unlock()
	until, ok := e.paused[sinkID]
	if !ok {
		return false
	}
	if !e.clock().Before(until) {
		delete(e.paused, sinkID)
		return false
	}
	return true
}

// RefreshMessages makes one refresh pass over every live message of an open
// occurrence: sink.Refresh, which rotates a Telegram message once it is 44
// hours old, through a refresh lease (store.ClaimRefresh, CommitRefresh)
// that keeps delivery off the row meanwhile; the call itself runs without
// the scope lock, like a delivery. It covers the rows with nothing pending
// (store.RefreshCandidates) and the rows stuck with a pending update
// (store.RotationCandidates), whose message would otherwise pass Telegram's
// 48-hour delete limit while the update keeps failing. The refresh loop
// calls it; it is exported for tests and manual triggers.
func (e *Engine) RefreshMessages(ctx context.Context) error {
	return e.refreshLive(ctx, refreshPass{want: func(c store.RefreshCandidate) bool { return e.refreshed[c.Key.SinkID] }})
}

// refreshPass says what a pass over the live messages refreshes.
type refreshPass struct {
	want func(store.RefreshCandidate) bool
	// calls: every wanted refresh calls the sink, so its success shows that
	// the sink works. Otherwise only a new message ID proves a call.
	calls bool
}

// refreshLive refreshes the live messages p wants, scope by scope.
func (e *Engine) refreshLive(ctx context.Context, p refreshPass) error {
	cands, err := e.liveMessages(ctx, nil)
	if err != nil {
		return err
	}
	seen := map[reconciler.Scope]bool{}
	var scopes []reconciler.Scope
	for _, c := range cands {
		if p.want(c) && !seen[c.Scope] {
			seen[c.Scope] = true
			scopes = append(scopes, c.Scope)
		}
	}
	slices.SortFunc(scopes, func(a, b reconciler.Scope) int { return strings.Compare(string(a.Source), string(b.Source)) })
	var errs []error
	for _, sc := range scopes {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := e.refreshScope(ctx, sc, p); err != nil {
			errs = append(errs, fmt.Errorf("refresh %s: %w", sc.Source, err))
		}
	}
	return errors.Join(errs...)
}

// liveMessages returns the refresh and rotation candidates of scope (nil:
// every scope).
func (e *Engine) liveMessages(ctx context.Context, sc *reconciler.Scope) ([]store.RefreshCandidate, error) {
	idle, err := e.st.RefreshCandidates(ctx, sc)
	if err != nil {
		return nil, err
	}
	stuck, err := e.st.RotationCandidates(ctx, sc)
	if err != nil {
		return nil, err
	}
	return append(idle, stuck...), nil
}

// refreshScope refreshes the live messages of sc that p wants. Each candidate is
// claimed under the scope lock, which re-reads it, so a message resolved
// in between is never refreshed.
func (e *Engine) refreshScope(ctx context.Context, sc reconciler.Scope, p refreshPass) error {
	var cands []store.RefreshCandidate
	err := e.withScope(sc, func() (err error) {
		cands, err = e.liveMessages(ctx, &sc)
		return err
	})
	if err != nil {
		return err
	}
	var errs []error
	for _, c := range cands {
		s := e.sinks[c.Key.SinkID]
		if s == nil || !p.want(c) || e.isPaused(c.Key.SinkID) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		var l store.RefreshLease
		var ok bool
		err := e.withScope(sc, func() (err error) {
			l, ok, err = e.st.ClaimRefresh(ctx, c.Key)
			return err
		})
		if err != nil {
			return err
		}
		if !ok {
			continue // resolved, or a delivery holds it: the next pass retries
		}
		if err := e.refresh(ctx, sc, s, l, p.calls); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// refresh makes the sink.Refresh call of lease l without the scope lock and
// records its outcome under the lock. calls is refreshPass.calls.
func (e *Engine) refresh(ctx context.Context, sc reconciler.Scope, s sink.Sink, l store.RefreshLease, calls bool) error {
	id, callErr := sink.Refresh(ctx, s, l.MessageID, l.PostedAt, l.Issue)
	rctx, cancel := recordCtx(ctx)
	defer cancel()
	if callErr != nil {
		_ = e.withScope(sc, func() error { return e.st.ReleaseRefresh(l) })
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// A delivery pass may have skipped the row while the refresh held
		// it; without a wake-up it would wait for the next poll.
		e.wakeDelivery()
		now := e.clock()
		e.recordFailure(rctx, l.Key.SinkID, callErr, now)
		e.onSinkError(l.Key.SinkID, l.Key.IssueID, callErr, now)
		return fmt.Errorf("%s on %s (kind %s): %w", l.Key.IssueID, l.Key.SinkID, sink.ErrorKindOf(callErr), callErr)
	}
	if calls || (id != "" && id != l.MessageID) {
		e.recordSuccess(rctx, l.Key.SinkID, e.clock())
	}
	var res store.RefreshResult
	err := e.withScope(sc, func() (err error) {
		res, err = e.st.CommitRefresh(rctx, l, id, e.clock())
		return err
	})
	if err != nil {
		e.log.Error("refresh: the new message could not be stored", "sink", l.Key.SinkID, "issue", l.Key.IssueID, "new_message", id, "err", err)
		return err
	}
	if res.Pending {
		e.wakeDelivery() // a delivery skipped the row while it was leased
	}
	switch {
	case id == l.MessageID || id == "":
	case !res.Swapped:
		// Cannot happen while the lease is held; the new message is
		// untracked, so say so.
		e.log.Error("refresh: stored message changed during rotation", "sink", l.Key.SinkID, "issue", l.Key.IssueID, "new_message", id)
	default:
		e.log.Debug("message rotated", "sink", l.Key.SinkID, "issue", l.Key.IssueID)
	}
	return nil
}
