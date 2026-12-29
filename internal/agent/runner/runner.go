// Package runner drives the agent: a heartbeat loop and a collect loop that
// run independently, so a slow collector never delays liveness.
package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/agent/collector"
	"github.com/zeroaggro/zeroaggro/internal/agent/ingest"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Sender delivers batches; *ingest.Client implements it. Both loops share
// one Sender, so it must be safe for concurrent use.
type Sender interface {
	SendHeartbeat(ctx context.Context, hb protocol.Heartbeat) error
	SendIngest(ctx context.Context, b protocol.Batch) error
}

// Options configures a Runner.
type Options struct {
	Sender     Sender
	Collectors []collector.Collector
	// Heartbeat is sent with every heartbeat and ingest batch; its
	// IntervalSec should equal HeartbeatInterval in seconds.
	Heartbeat protocol.Heartbeat
	// UpdateStatus, when set, is called for every heartbeat and every
	// collect round; its result is sent as Heartbeat.Update
	// (selfupdate.Manager.Status). It must be safe for concurrent use and
	// must not block.
	UpdateStatus      func() protocol.UpdateStatus
	HeartbeatInterval time.Duration
	CollectInterval   time.Duration
	// CollectTimeout bounds one collector per round (default
	// CollectInterval).
	CollectTimeout time.Duration
	Logger         *slog.Logger

	// Now and NewTicker are test seams (defaults: time.Now and a
	// time.Ticker).
	Now       func() time.Time
	NewTicker func(d time.Duration) (<-chan time.Time, func())
}

// Runner runs the heartbeat and collect loops.
type Runner struct {
	opt Options
	log *slog.Logger
}

// New returns a Runner. Sender and positive intervals are required.
func New(opt Options) (*Runner, error) {
	if opt.Sender == nil {
		return nil, errors.New("runner: sender is required")
	}
	if opt.HeartbeatInterval <= 0 || opt.CollectInterval <= 0 {
		return nil, errors.New("runner: intervals must be positive")
	}
	if opt.CollectTimeout <= 0 {
		opt.CollectTimeout = opt.CollectInterval
	}
	if opt.Logger == nil {
		opt.Logger = slog.Default()
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.NewTicker == nil {
		opt.NewTicker = func(d time.Duration) (<-chan time.Time, func()) {
			t := time.NewTicker(d)
			return t.C, t.Stop
		}
	}
	return &Runner{opt: opt, log: opt.Logger}, nil
}

// Run sends a heartbeat and a collect round immediately, then repeats each
// on its own interval until ctx is cancelled. It returns once both loops
// have stopped. Send failures are logged, never fatal.
func (r *Runner) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		r.loop(ctx, r.opt.HeartbeatInterval, func() {
			if err := r.Heartbeat(ctx); err != nil && ctx.Err() == nil {
				r.log.Log(ctx, sendFailureLevel(err), "heartbeat failed", "error", err)
			}
		})
	}()
	go func() {
		defer wg.Done()
		r.loop(ctx, r.opt.CollectInterval, func() {
			if err := r.CollectRound(ctx); err != nil && ctx.Err() == nil {
				r.log.Log(ctx, sendFailureLevel(err), "collect round incomplete", "error", err)
			}
		})
	}()
	wg.Wait()
}

// sendFailureLevel is the log level of a failed round: debug when every
// failure in it is a receiver requiring a newer agent, which the ingest
// client already logs at ERROR (rate limited) and which would otherwise
// warn every interval for as long as the agent is not upgraded; warn
// otherwise, also for a round that joins such a failure with any other.
func sendFailureLevel(err error) slog.Level {
	if ingest.OnlyUpgradeRequired(err) {
		return slog.LevelDebug
	}
	return slog.LevelWarn
}

// Once sends one heartbeat, then runs one collect round. It returns the
// joined send errors, so a one-shot run can exit non-zero.
func (r *Runner) Once(ctx context.Context) error {
	return errors.Join(r.Heartbeat(ctx), r.CollectRound(ctx))
}

func (r *Runner) loop(ctx context.Context, every time.Duration, round func()) {
	if ctx.Err() != nil {
		return
	}
	round()
	tick, stop := r.opt.NewTicker(every)
	defer stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick:
			if ctx.Err() != nil {
				return
			}
			round()
		}
	}
}

// Heartbeat sends one heartbeat.
func (r *Runner) Heartbeat(ctx context.Context) error {
	return r.opt.Sender.SendHeartbeat(ctx, r.heartbeat())
}

// heartbeat is the configured heartbeat with the current update status.
func (r *Runner) heartbeat() protocol.Heartbeat {
	hb := r.opt.Heartbeat
	if r.opt.UpdateStatus != nil {
		st := r.opt.UpdateStatus()
		hb.Update = &st
	}
	return hb
}

// CollectRound runs every collector concurrently, each bounded by
// CollectTimeout, packs the successful results and sends them. A collector
// that fails, overruns or returns invalid data is logged and omitted; the
// others are still sent. With no results nothing is sent. The returned error
// covers packing and sending only.
func (r *Runner) CollectRound(ctx context.Context) error {
	if len(r.opt.Collectors) == 0 {
		return nil
	}
	now := r.opt.Now().UTC()
	results := make([]*collector.Result, len(r.opt.Collectors))
	var wg sync.WaitGroup
	for i, c := range r.opt.Collectors {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = r.collectOne(ctx, c, now)
		}()
	}
	wg.Wait()

	var snaps []protocol.Snapshot
	var metrics []protocol.MetricSample
	for _, res := range results {
		if res == nil {
			continue
		}
		if res.Snapshot != nil {
			snaps = append(snaps, *res.Snapshot)
		}
		metrics = append(metrics, res.Metrics...)
	}
	batches, err := ingest.PackBatches(r.heartbeat(), r.opt.Now(), snaps, metrics)
	if err != nil {
		return err
	}
	var errs []error
	for i, b := range batches {
		if err := r.opt.Sender.SendIngest(ctx, b); err != nil {
			errs = append(errs, fmt.Errorf("batch %d/%d: %w", i+1, len(batches), err))
		}
	}
	return errors.Join(errs...)
}

// collectOne runs one collector under the round timeout and validates its
// output. It returns nil when the collector's output must be omitted. A
// collector that ignores ctx is abandoned at the deadline (its goroutine
// finishes in the background and its late result is discarded).
func (r *Runner) collectOne(ctx context.Context, c collector.Collector, now time.Time) *collector.Result {
	cctx, cancel := context.WithTimeout(ctx, r.opt.CollectTimeout)
	defer cancel()
	type outcome struct {
		res collector.Result
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- outcome{err: fmt.Errorf("panic: %v", p)}
			}
		}()
		res, err := c.Collect(cctx, now)
		done <- outcome{res, err}
	}()
	var o outcome
	select {
	case o = <-done:
	case <-cctx.Done():
		o.err = fmt.Errorf("timed out after %s", r.opt.CollectTimeout)
		if ctx.Err() != nil {
			o.err = ctx.Err()
		}
	}
	if o.err != nil {
		if ctx.Err() == nil {
			r.log.Warn("collector failed; omitting its snapshot", "collector", c.Name(), "error", o.err)
		}
		return nil
	}
	if s := o.res.Snapshot; s != nil {
		if err := s.Validate(); err != nil {
			r.log.Error("collector returned an invalid snapshot; omitting it", "collector", c.Name(), "error", err)
			return nil
		}
	}
	for _, m := range o.res.Metrics {
		if err := m.Validate(); err != nil {
			r.log.Error("collector returned an invalid metric; omitting its output", "collector", c.Name(), "error", err)
			return nil
		}
	}
	return &o.res
}
