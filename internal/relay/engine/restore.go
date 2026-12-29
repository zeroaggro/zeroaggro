package engine

import (
	"context"
	"sync"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/store"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

// LoopRestore is the loop that re-creates lost messages (RestoreLost).
const LoopRestore = "restore"

// lossySink is a sink whose target can lose messages on its own (Home
// Assistant's persistent notifications, at a restart) and that notices.
type lossySink interface {
	sink.Sink
	// Watch follows the target until ctx ends. standing returns the messages
	// that should be shown; onLost is called when some of them are lost.
	Watch(ctx context.Context, standing func(context.Context) ([]sink.MessageID, error), onLost func())
	// Lost returns the messages that are lost now and could be re-created:
	// Refresh of one re-creates it.
	Lost() []sink.MessageID
}

// restoreRetry backs off the restores of one sink that keep failing.
type restoreRetry struct {
	attempts int
	next     time.Time
}

// restorer is the engine's state of the restore loop.
type restorer struct {
	sinks map[string]lossySink // by sink ID
	wake  chan struct{}
	mu    sync.Mutex
	retry map[string]restoreRetry
}

func newRestorer(sinks map[string]sink.Sink) *restorer {
	r := &restorer{sinks: map[string]lossySink{}, wake: make(chan struct{}, 1), retry: map[string]restoreRetry{}}
	for id, s := range sinks {
		if l, ok := s.(lossySink); ok {
			r.sinks[id] = l
		}
	}
	return r
}

// startWatching starts each lossy sink's Watch and the restore loop.
func (e *Engine) startWatching(ctx context.Context) {
	if len(e.restore.sinks) == 0 {
		return
	}
	for id, s := range e.restore.sinks {
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			s.Watch(ctx, func(ctx context.Context) ([]sink.MessageID, error) { return e.standingMessages(ctx, id) }, func() {
				e.restore.settle(id, true, time.Time{}) // a new loss: no backoff left from an older one
				select {
				case e.restore.wake <- struct{}{}:
				default:
				}
			})
		}()
	}
	e.goLoop(ctx, LoopRestore, e.deliveryPoll, e.restore.wake, e.RestoreLost)
}

// standingMessages returns the live messages of open occurrences on sink id.
func (e *Engine) standingMessages(ctx context.Context, id string) ([]sink.MessageID, error) {
	cands, err := e.liveMessages(ctx, nil)
	if err != nil {
		return nil, err
	}
	var out []sink.MessageID
	for _, c := range cands {
		if c.Key.SinkID == id {
			out = append(out, c.MessageID)
		}
	}
	return out, nil
}

// RestoreLost makes one pass that re-creates the lost messages of open
// occurrences, through refresh leases like RefreshMessages, so it never
// races a delivery or a resolve of the same message. A sink that still has
// lost messages afterwards (it failed, or a delivery held the row) is tried
// again after backoff. The restore loop calls it; it is exported for tests
// and manual triggers.
func (e *Engine) RestoreLost(ctx context.Context) error {
	type message struct {
		sink string
		id   sink.MessageID
	}
	lost := map[message]bool{}
	var tried []string
	for id, s := range e.restore.sinks {
		msgs := s.Lost()
		if len(msgs) == 0 || !e.restore.due(id, e.clock()) {
			continue
		}
		tried = append(tried, id)
		for _, m := range msgs {
			lost[message{id, m}] = true
		}
	}
	if len(lost) == 0 {
		return nil
	}
	err := e.refreshLive(ctx, refreshPass{calls: true, want: func(c store.RefreshCandidate) bool {
		return lost[message{c.Key.SinkID, c.MessageID}]
	}})
	for _, id := range tried {
		e.restore.settle(id, len(e.restore.sinks[id].Lost()) == 0, e.clock())
	}
	return err
}

func (r *restorer) due(id string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !now.Before(r.retry[id].next)
}

// settle records a pass over sink id: done forgets its backoff, otherwise
// the next pass waits.
func (r *restorer) settle(id string, done bool, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if done {
		delete(r.retry, id)
		return
	}
	a := r.retry[id].attempts
	r.retry[id] = restoreRetry{attempts: a + 1, next: now.Add(backoff(a))}
}
