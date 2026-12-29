package collector

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// maxDiskReadWait caps how long a round waits for one mount's read. A
// healthy stat/statfs returns in milliseconds; one that takes longer than
// this is treated as not responding (a hung NFS or failing disk).
const maxDiskReadWait = 10 * time.Second

// diskReadWait is how long a round with ctx waits for its mount reads:
// maxDiskReadWait, but at most half the time left before ctx's deadline, so
// a stuck mount is reported in this round's snapshot with time to spare for
// building and validating it (the runner abandons a collector at the
// deadline, and with it the whole disk snapshot).
func diskReadWait(ctx context.Context) time.Duration {
	wait := maxDiskReadWait
	if dl, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(dl)/2)
	}
	return max(wait, 0)
}

// mountRead is what one guarded read found.
type mountRead struct {
	// target is the path whose usage was read: the explicit mount, or the
	// first directory of a discovered filesystem's mount points. It is ""
	// when all of them are files (bind-mounted into a container); usage is
	// then not read.
	target string
	usage  Usage
}

// readOutcome is the result of one path in a batch: either the read
// finished (read, err) or it is stuck since startedAt.
type readOutcome struct {
	read      mountRead
	err       error
	stuck     bool
	startedAt time.Time
}

// diskReadGuard runs mount reads so that a hung mount costs one goroutine,
// not one per round: there is at most one read in flight per path. It lives
// as long as the disk collector.
//
// A read that has not returned when the round stops waiting is stuck. While
// it is, no new read of that path starts and every round reports the path
// as stuck at once. When it finally returns, its result is discarded and
// the path is free again: the next round reads it afresh.
type diskReadGuard struct {
	log *slog.Logger

	mu       sync.Mutex
	inFlight map[string]*pendingRead
}

type pendingRead struct {
	startedAt time.Time // the round time it was started in
	done      chan struct{}
	read      mountRead // set before done is closed
	err       error
	stuck     bool // guarded by diskReadGuard.mu
}

func newDiskReadGuard(log *slog.Logger) *diskReadGuard {
	return &diskReadGuard{log: log, inFlight: map[string]*pendingRead{}}
}

// readAll reads every path in paths with read, concurrently, and waits for
// them until the wall-clock time waitUntil (or ctx ends). now is the
// round's time, recorded as the start of reads started here. A repeated
// path is read once.
//
// It returns one outcome per path. It returns ctx.Err() only when ctx ends
// before waitUntil.
func (g *diskReadGuard) readAll(ctx context.Context, now, waitUntil time.Time,
	paths []string, read func(ctx context.Context, path string) (mountRead, error)) (map[string]readOutcome, error) {
	timer := time.NewTimer(time.Until(waitUntil))
	defer timer.Stop()
	expired := false
	out := make(map[string]readOutcome, len(paths))
	waiting := make(map[string]*pendingRead, len(paths))
	g.mu.Lock()
	for _, p := range paths {
		if _, dup := out[p]; dup || waiting[p] != nil {
			continue
		}
		if pr, ok := g.inFlight[p]; ok {
			// Still stuck from an earlier round: report it, start nothing.
			out[p] = readOutcome{stuck: true, startedAt: pr.startedAt}
			continue
		}
		pr := &pendingRead{startedAt: now, done: make(chan struct{})}
		g.inFlight[p] = pr
		waiting[p] = pr
		go g.run(ctx, p, pr, read)
	}
	g.mu.Unlock()

	for p, pr := range waiting {
		if !expired {
			select {
			case <-pr.done:
			case <-timer.C:
				expired = true
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if g.markStuck(p, pr) {
			out[p] = readOutcome{stuck: true, startedAt: pr.startedAt}
			continue
		}
		<-pr.done // returned: run closes done right after freeing the slot
		out[p] = readOutcome{read: pr.read, err: pr.err}
	}
	return out, nil
}

// run performs one read and frees the path's slot when it returns.
func (g *diskReadGuard) run(ctx context.Context, path string, pr *pendingRead,
	read func(context.Context, string) (mountRead, error)) {
	pr.read, pr.err = read(ctx, path)
	g.mu.Lock()
	delete(g.inFlight, path)
	stuck := pr.stuck
	g.mu.Unlock()
	close(pr.done)
	if stuck {
		g.log.Info("disk read returned; the mount is read again from the next round",
			"mount", path, "started", pr.startedAt.Format(time.RFC3339))
	}
}

// markStuck marks pr stuck and logs the transition, unless pr has already
// returned (freed its slot); it reports whether pr is stuck.
func (g *diskReadGuard) markStuck(path string, pr *pendingRead) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.inFlight[path] != pr {
		return false
	}
	pr.stuck = true
	g.log.Warn("disk read not responding; skipping the mount until it returns",
		"mount", path, "started", pr.startedAt.Format(time.RFC3339))
	return true
}
