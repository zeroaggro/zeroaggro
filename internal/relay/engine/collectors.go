package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Relay-local collectors (ADR 0006)
//
// Each collector.Spec in Options.Collectors gets two receiver-owned sources
// without an agent, created at Start: collector.SourceID(id) holds the
// adapter's issues, collector.HealthSourceID(id) the health issue. Its loop
// (CollectorLoop(id), one tick per Interval) runs one pass at a time:
//
//  1. Skip while a backoff is pending (collectorRunner.due).
//  2. Read the adapter's State from the store (no in-memory copy).
//  3. Collect under collector.Timeout(Interval), derived from the loop
//     context, so shutdown cancels it.
//  4. Check the result: nil issues become [], the snapshot must pass
//     protocol.Snapshot.Validate and State must be valid JSON of at most
//     collector.MaxStateBytes; otherwise the pass is a KindProtocol failure
//     (an adapter bug) and writes nothing.
//  5. Success, on a context that survives shutdown (collectorWriteTimeout):
//     reconcile the content source, save State if it changed, reset the
//     failure count and resolve an open health issue (also one left by an
//     earlier process).
//  6. Failure: keep the standing issues (no empty snapshot), count it, log
//     it once (the adapter keeps secrets out of its errors), open or keep
//     the health issue from collector.HealthFailures consecutive failures
//     on, and set the backoff (collector.Backoff).
//
// Adapter failures never go back to goLoop; only storage errors do.
// Failure counts live in memory: after a restart they start at zero, and an
// open health issue stays open until the next success (its detail then
// names the new first failure once HealthFailures is reached again). The
// backoff starts over too, so a relay that restarts in a loop re-checks at
// every start.

// collectorWriteTimeout bounds the writes after a Collect, which run on a
// context detached from shutdown so a finished check is not lost halfway.
const collectorWriteTimeout = 5 * time.Second

// CollectorLoop returns the loop name (passed to Options.Ticker) of the
// collector with id.
func CollectorLoop(id string) string { return "collector:" + id }

// collectorRunner is the per-collector schedule state. passMu makes passes
// exclusive (the loop and CollectNow); mu guards the counters.
type collectorRunner struct {
	spec collector.Spec

	passMu sync.Mutex

	mu           sync.Mutex
	ok           bool // the last finished check succeeded
	failures     int
	firstFailure time.Time
	// openKind is the kind of the failure that reached HealthFailures; the
	// health issue names it for the whole outage, so it does not change
	// when later failures are of another kind.
	openKind    collector.FailureKind
	nextAttempt time.Time // zero: no backoff
}

// failureState is what failure returns.
type failureState struct {
	failures     int
	firstFailure time.Time
	openKind     collector.FailureKind // set once failures >= HealthFailures
	nextAttempt  time.Time
}

// failure records a failure of kind at now.
func (r *collectorRunner) failure(kind collector.FailureKind, now time.Time) failureState {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ok = false
	r.failures++
	if r.failures == 1 {
		r.firstFailure = now
	}
	if r.failures == collector.HealthFailures {
		r.openKind = kind
	}
	r.nextAttempt = time.Time{}
	if d := collector.Backoff(kind, r.failures, r.spec.Interval); d > 0 {
		r.nextAttempt = now.Add(d)
	}
	return failureState{r.failures, r.firstFailure, r.openKind, r.nextAttempt}
}

// success resets the failure state and returns the failures it cleared.
func (r *collectorRunner) success() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := r.failures
	r.ok = true
	r.failures, r.firstFailure, r.openKind, r.nextAttempt = 0, time.Time{}, "", time.Time{}
	return n
}

// CollectorHealth counts the collectors by Spec.Kind and the result of their
// last checks, sorted by kind; nil without any. A collector counts as
// failing once its health issue is due (collector.HealthFailures). It is all
// the relay tells the cloud about its collectors (issue #150).
func (e *Engine) CollectorHealth() []protocol.CollectorHealth {
	byKind := map[protocol.CollectorKind]protocol.CollectorHealth{}
	for _, r := range e.collectors {
		if r.spec.Kind == "" {
			continue
		}
		h := byKind[r.spec.Kind]
		h.Kind = r.spec.Kind
		h.Total++
		r.mu.Lock()
		switch {
		case r.ok:
			h.OK++
		case r.failures >= collector.HealthFailures:
			h.Failing++
		}
		r.mu.Unlock()
		byKind[h.Kind] = h
	}
	var out []protocol.CollectorHealth
	for _, k := range slices.Sorted(maps.Keys(byKind)) {
		out = append(out, byKind[k])
	}
	return out
}

// due reports whether a pass at now may check the source. A backoff ends
// dueSlack(interval) early, so the loop tick that lands just before the end
// of the backoff runs the check instead of waiting a whole extra interval.
func (r *collectorRunner) due(now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.nextAttempt.IsZero() || !now.Before(r.nextAttempt.Add(-dueSlack(r.spec.Interval)))
}

// dueSlack is how early a backoff ends: half an interval, at most a minute.
// Ticks may come a little early, but never a whole minute; a larger slack
// would let a backoff capped at collector.MaxBackoff end at the very next
// tick of a long interval (e.g. 1 h after a failure with a 45 min interval
// would run at 45 min).
func dueSlack(interval time.Duration) time.Duration {
	return min(interval/2, time.Minute)
}

// newCollectorRunners validates specs and builds their runners.
func newCollectorRunners(specs []collector.Spec) (map[string]*collectorRunner, []string, error) {
	runners := make(map[string]*collectorRunner, len(specs))
	ids := make([]string, 0, len(specs))
	for _, s := range specs {
		if err := s.Validate(); err != nil {
			return nil, nil, err
		}
		if runners[s.ID] != nil {
			return nil, nil, fmt.Errorf("collector %s: duplicate ID", s.ID)
		}
		s.RouteTags = append([]string(nil), s.RouteTags...)
		runners[s.ID] = &collectorRunner{spec: s}
		ids = append(ids, s.ID)
	}
	return runners, ids, nil
}

// startCollectors is the collectors' startup step: it creates both sources
// of every configured collector and drops the state of removed ones.
func (e *Engine) startCollectors(ctx context.Context, now time.Time) error {
	for _, id := range e.collectorIDs {
		for _, src := range []protocol.SourceID{collector.SourceID(id), collector.HealthSourceID(id)} {
			if err := e.st.EnsureRelaySource(ctx, src, now); err != nil {
				return err
			}
		}
	}
	n, err := e.st.RetainCollectorStates(ctx, e.collectorIDs)
	if err != nil {
		return err
	}
	if n > 0 {
		e.log.Info("dropped state of removed collectors", "collectors", n)
	}
	return nil
}

// isCollectorSource reports whether src is a source of a configured
// collector.
func (e *Engine) isCollectorSource(src protocol.SourceID) bool {
	for _, id := range e.collectorIDs {
		if src == collector.SourceID(id) || src == collector.HealthSourceID(id) {
			return true
		}
	}
	return false
}

// CollectNow runs one pass of the collector with id, as its loop does (a
// pending backoff skips it). It is exported for tests and manual triggers.
// It returns only storage errors and ctx's error; adapter failures are
// handled (and logged) by the pass.
func (e *Engine) CollectNow(ctx context.Context, id string) error {
	r := e.collectors[id]
	if r == nil {
		return fmt.Errorf("engine: unknown collector %q", id)
	}
	return e.collect(ctx, r)
}

func (e *Engine) collect(ctx context.Context, r *collectorRunner) error {
	r.passMu.Lock()
	defer r.passMu.Unlock()
	id := r.spec.ID
	now := e.clock()
	if !r.due(now) {
		return nil
	}
	prev, _, err := e.st.CollectorState(ctx, id)
	if err != nil {
		return err
	}
	res, err := e.runCollect(ctx, r, now, prev)
	if err != nil && ctx.Err() != nil {
		return ctx.Err() // shutdown, not a failure of the source
	}
	var issues []protocol.Observation
	if err == nil {
		issues, err = checkResult(collector.SourceID(id), now, res)
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), collectorWriteTimeout)
	defer cancel()
	if err != nil {
		return e.collectorFailed(wctx, r, now, err)
	}
	return e.collectorSucceeded(wctx, r, now, issues, res.State, prev)
}

// runCollect calls the adapter under its timeout. A panic and a call cut
// short by the timeout are failures like any other.
func (e *Engine) runCollect(ctx context.Context, r *collectorRunner, now time.Time, prev collector.State) (res collector.Result, err error) {
	cctx, cancel := context.WithTimeout(ctx, collector.Timeout(r.spec.Interval))
	defer cancel()
	defer func() {
		if p := recover(); p != nil {
			e.log.Error("collector panicked", "collector", r.spec.ID, "panic", p, "stack", string(debug.Stack()))
			res, err = collector.Result{}, collector.Errorf(collector.KindProtocol, "collector panicked: %v", p)
		}
	}()
	res, err = r.spec.Collector.Collect(cctx, now, prev)
	if err != nil && errors.Is(cctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		err = &collector.Error{Kind: collector.KindUnreachable, Err: fmt.Errorf("timed out after %s: %w", collector.Timeout(r.spec.Interval), err)}
	}
	return res, err
}

// checkResult returns the issues of res as a valid snapshot of src, or a
// KindProtocol error if the adapter broke the contract.
func checkResult(src protocol.SourceID, now time.Time, res collector.Result) ([]protocol.Observation, error) {
	issues := res.Issues
	if issues == nil {
		issues = []protocol.Observation{}
	}
	if err := (protocol.Snapshot{SourceID: src, ObservedAt: now, Issues: issues}).Validate(); err != nil {
		return nil, collector.Errorf(collector.KindProtocol, "invalid result: %w", err)
	}
	if res.State != nil {
		if len(res.State) > collector.MaxStateBytes {
			return nil, collector.Errorf(collector.KindProtocol, "invalid result: state is %d bytes, above %d", len(res.State), collector.MaxStateBytes)
		}
		if !json.Valid(res.State) {
			return nil, collector.Errorf(collector.KindProtocol, "invalid result: state is not valid JSON")
		}
	}
	return issues, nil
}

func (e *Engine) collectorSucceeded(ctx context.Context, r *collectorRunner, now time.Time, issues []protocol.Observation, state, prev collector.State) error {
	id := r.spec.ID
	if _, err := e.reconcile(ctx, collector.SourceID(id), issues, now); err != nil {
		return fmt.Errorf("collector %s: %w", id, err)
	}
	if state != nil && !bytes.Equal(state, prev) {
		if err := e.st.SaveCollectorState(ctx, id, state, now); err != nil {
			return fmt.Errorf("collector %s: %w", id, err)
		}
	}
	if n := r.success(); n > 0 {
		e.log.Info("collector recovered", "collector", id, "failures", n)
	}
	sc := e.scope(collector.HealthSourceID(id))
	unlock := e.lockScope(sc)
	defer unlock()
	standing, err := e.st.Standing(ctx, sc)
	if err != nil || len(standing) == 0 {
		return err
	}
	if _, err := e.reconcileLocked(ctx, sc, nil, now); err != nil {
		return fmt.Errorf("collector %s: resolve health: %w", id, err)
	}
	return nil
}

func (e *Engine) collectorFailed(ctx context.Context, r *collectorRunner, now time.Time, cause error) error {
	id := r.spec.ID
	kind := collector.Classify(cause)
	fs := r.failure(kind, now)
	attrs := []any{"collector", id, "kind", kind, "failures", fs.failures, "err", cause.Error()}
	if !fs.nextAttempt.IsZero() {
		attrs = append(attrs, "next_attempt", fs.nextAttempt)
	}
	e.log.Warn("collector cannot check its source", attrs...)
	if fs.failures < collector.HealthFailures {
		return nil
	}
	o := collector.HealthObservation(r.spec, fs.openKind, fs.firstFailure)
	if _, err := e.reconcile(ctx, collector.HealthSourceID(id), []protocol.Observation{o}, now); err != nil {
		return fmt.Errorf("collector %s: open health: %w", id, err)
	}
	return nil
}
