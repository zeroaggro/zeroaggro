// Package engine owns all zeroaggro-relay behaviour: ingest, reconciling,
// at-least-once delivery to the sinks (the legacy Telegram block and the
// sinks[] webhooks, email and Telegram chats, see sinks.go), Telegram
// message rotation, the
// Dead-Man's-Switch, the cloud-unreachable check (issue #127), the
// relay-local collectors (ADR 0006), pruning and the
// read queries. The HTTP layer and main
// only call into it.
//
// # Lifecycle
//
//	opts := engine.StoreOptions(cfg)          // routes + disabled sources
//	st, _ := store.Open(ctx, cfg.DBPath, cfg.ProjectID, opts)
//	e, _ := engine.New(engine.Options{Config: cfg, Store: st, Collectors: specs})
//	_ = e.Start(ctx)                           // startup steps, then loops
//	... serve HTTP (Ingest, read methods) ...
//	cancel(); e.Wait()                         // loops stopped
//
// Start runs the startup steps in this order before it returns: RetainSinks
// (the configured sinks and their targets), Reroute, SyncDisabledSources (config
// disabled_sources), EndUnboundSessions, the collector step (both sources
// of every configured collector exist, RetainCollectorStates drops the
// state of removed collectors), then it resolves the open issues of every
// disabled source, of every source (claimed or Dead-Man's-Switch) whose
// agent is no longer in the config, and of every agent-less receiver-owned
// source that is neither one of a configured collector's nor the relay's
// cloud-reachability source. That last step looks at what is still open, not
// at what the sync changed, so a resolve cut short by a crash is finished
// at the next start. Only then does it start the loops, so call it before
// serving ingest.
//
// # Concurrency
//
// Every reconcile round (reconciler.Process) of one scope (project +
// source) runs under that scope's mutex, so two batches never reconcile the
// same source at once; a batch with several snapshots processes its scopes
// in sorted order, one lock at a time. Sink calls (deliveries and
// refreshes) do not hold the lock: each claims its row under the lock
// (a store lease), calls the sink without it, and records the outcome under
// it again. A lease keeps every other sink call off the same (sink, issue),
// so a rotation never races a resolve; a reconcile round that changes a
// leased row is merged into the outcome at commit (store.CommitDelivery).
// So a slow or hanging Telegram call never blocks ingest, a Dead-Man's-Switch
// heartbeat or shutdown of its scope. Delivery never runs inside an ingest
// request: Ingest commits, then wakes the delivery loop.
//
// Loops (each runs one pass at start, then one per tick, until the context
// passed to Start is cancelled):
//
//   - delivery: on wake-up and every DeliveryPoll; DueScopes →
//     PendingDeliveries → ClaimDelivery → sink.Deliver → CommitDelivery /
//     FailDelivery, with capped exponential backoff and Telegram's
//     retry_after. A sink that times out, cannot be reached or answers
//     5xx/429 is paused for BackoffBase (or the retry_after), so one pass
//     makes at most one call to a sink that is down.
//   - refresh: every Config.RefreshInterval, only while a Telegram sink is
//     configured; sink.Refresh for every live Telegram message
//     (RefreshCandidates and RotationCandidates) through
//     ClaimRefresh → CommitRefresh. A sink that is down is paused the same
//     way.
//   - restore: only with a sink whose target can lose messages (Home
//     Assistant); on wake-up and every DeliveryPoll, sink.Refresh for the
//     messages it lost (restore.go). Next to it runs each such sink's Watch,
//     one long-lived connection.
//   - dms: every DMSCheckInterval; opens or resolves each agent's
//     Dead-Man's-Switch issue, then the cloud-unreachable issue (cloud.go).
//   - fleet: every FleetCheckInterval, on FeedChanged and after a heartbeat
//     that changed an agent's version, protocol or update status (or a
//     recorded refusal); reconciles each agent's version source (fleet.go).
//   - prune: every PruneInterval; store.Prune with the config's retention,
//     and expired browser sessions.
//   - collector:<id> (CollectorLoop), one per Options.Collectors entry:
//     every Spec.Interval; one Collect of the adapter, then reconcile its
//     source or count a failure (see collectors.go).
//
// The clock and the tickers are injected (Options.Now, Options.Ticker), so
// tests drive time without sleeping.
package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
	"github.com/zeroaggro/zeroaggro/internal/relay/config"
	"github.com/zeroaggro/zeroaggro/internal/relay/store"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/reconciler"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

// Defaults of the loop intervals that the config does not set.
const (
	// DefaultDeliveryPoll is how often the delivery loop looks for
	// deliveries whose retry backoff has expired (it also runs on every
	// ingest that changed something).
	DefaultDeliveryPoll = 5 * time.Second
	// DefaultPruneInterval is how often history is pruned.
	DefaultPruneInterval = time.Hour
	// DefaultTelegramTimeout bounds each Bot API call when
	// Options.TelegramHTTPClient is nil. Calls run outside the scope lock
	// (store leases), so it bounds how long a pass waits on one sink, not
	// how long ingest of the scope waits.
	DefaultTelegramTimeout = 5 * time.Second
)

// Retry backoff of a failed delivery: BackoffBase doubled per failed
// attempt, capped at BackoffMax. A Telegram retry_after that is longer wins.
const (
	BackoffBase = 5 * time.Second
	BackoffMax  = 15 * time.Minute
)

// Loop names, passed to Options.Ticker.
const (
	LoopDelivery = "delivery"
	LoopRefresh  = "refresh"
	LoopDMS      = "dms"
	LoopPrune    = "prune"
)

// TickerFunc starts a periodic tick for the named loop and returns its
// channel and a stop function. The default wraps time.NewTicker.
type TickerFunc func(loop string, every time.Duration) (c <-chan time.Time, stop func())

func realTicker(_ string, every time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(every)
	return t.C, t.Stop
}

// Options configures an Engine.
type Options struct {
	// Config is the validated relay config. Required.
	Config *config.Config
	// Store is the relay store, opened with StoreOptions(Config). Required.
	Store *store.Store
	// Now is the clock; time.Now if nil.
	Now func() time.Time
	// Ticker starts the loop tickers; real tickers if nil.
	Ticker TickerFunc
	// Logger receives operational logs; slog.Default() if nil.
	Logger *slog.Logger
	// TelegramHTTPClient sends the Bot API requests; the telegram package
	// a client with DefaultTelegramTimeout if nil.
	TelegramHTTPClient *http.Client
	// DeliveryPoll overrides DefaultDeliveryPoll when > 0.
	DeliveryPoll time.Duration
	// PruneInterval overrides DefaultPruneInterval when > 0.
	PruneInterval time.Duration
	// Collectors are the relay-local collectors to run (ADR 0006). Each
	// must pass Spec.Validate, with unique IDs.
	Collectors []collector.Spec
	// SMTPDialContext dials the SMTP servers of email sinks; nil = a
	// net.Dialer. Tests point a configured host:port at a fake server.
	SMTPDialContext func(ctx context.Context, network, addr string) (net.Conn, error)
	// PushoverBaseURL replaces pushover.BaseURL for every Pushover sink,
	// for tests against a fake (http:// allowed); "" = the real API. The
	// relay command sets it only from ZEROAGGRO_UNSAFE_PUSHOVER_BASE_URL.
	PushoverBaseURL string
	// Feed is the verified release feed of the fleet version check
	// (fleet.go), usually a *fleet.FeedCache; nil (update_feed disabled)
	// leaves every channel unknown, so only the feed-independent rules
	// apply.
	Feed FeedSource
}

// Engine is the relay's behaviour. Create it with New; it is safe for
// concurrent use.
type Engine struct {
	cfg *config.Config
	st  *store.Store
	// binding is cfg.SessionBinding: sessions of another admin token are
	// invalid.
	binding store.SessionBinding
	now     func() time.Time
	ticker  TickerFunc
	log     *slog.Logger

	sinks       map[string]sink.Sink
	sinkTargets []store.SinkTarget // sorted by ID
	// refreshed are the sinks whose messages the refresh loop keeps alive
	// (Telegram's rotation); the others need no refresh.
	refreshed map[string]bool

	restore *restorer // messages a sink's target lost (restore.go)

	deliveryPoll  time.Duration
	pruneInterval time.Duration

	// startedAt starts the Dead-Man's-Switch grace (see dms.go).
	startedAt time.Time

	locks scopeLocks
	hooks scopeHooks
	wake  chan struct{}

	// feed is Options.Feed (noFeed if nil); fleetWake wakes the fleet loop.
	feed      FeedSource
	fleetWake chan struct{}

	pauseMu sync.Mutex
	paused  map[string]time.Time // sink ID → end of a pause (sink down or flood control)

	ensuredMu sync.Mutex
	ensured   map[protocol.SourceID]bool // receiver-owned sources known to exist

	collectors   map[string]*collectorRunner // by collector ID
	collectorIDs []string                    // in Options order
	// noCollectorLoops makes Start skip the collector loops, so tests run
	// every pass with CollectNow (export_test.go).
	noCollectorLoops bool

	startOnce sync.Once
	wg        sync.WaitGroup
}

// New builds an Engine and its sinks from opts. It does no I/O; call Start.
func New(opts Options) (*Engine, error) {
	if opts.Config == nil || opts.Store == nil {
		return nil, errors.New("engine: Config and Store are required")
	}
	collectors, collectorIDs, err := newCollectorRunners(opts.Collectors)
	if err != nil {
		return nil, fmt.Errorf("engine: %w", err)
	}
	e := &Engine{
		cfg:           opts.Config,
		st:            opts.Store,
		binding:       store.SessionBinding(opts.Config.SessionBinding()),
		now:           opts.Now,
		ticker:        opts.Ticker,
		log:           opts.Logger,
		deliveryPoll:  DefaultDeliveryPoll,
		pruneInterval: DefaultPruneInterval,
		locks:         scopeLocks{m: map[reconciler.Scope]*scopeLock{}},
		wake:          make(chan struct{}, 1),
		feed:          opts.Feed,
		fleetWake:     make(chan struct{}, 1),
		paused:        map[string]time.Time{},
		ensured:       map[protocol.SourceID]bool{},
		collectors:    collectors,
		collectorIDs:  collectorIDs,
	}
	if e.now == nil {
		e.now = time.Now
	}
	if e.feed == nil {
		e.feed = noFeed{}
	}
	if e.ticker == nil {
		e.ticker = realTicker
	}
	if e.log == nil {
		e.log = slog.Default()
	}
	if opts.DeliveryPoll > 0 {
		e.deliveryPoll = opts.DeliveryPoll
	}
	if opts.PruneInterval > 0 {
		e.pruneInterval = opts.PruneInterval
	}
	built, err := buildSinks(opts.Config, sinkDeps{
		now: e.now, telegramHTTP: opts.TelegramHTTPClient, smtpDial: opts.SMTPDialContext, pushoverBaseURL: opts.PushoverBaseURL,
		log: e.log,
	})
	if err != nil {
		return nil, fmt.Errorf("engine: %w", err)
	}
	e.sinks, e.sinkTargets, e.refreshed = built.byID, built.targets, built.refresh
	e.restore = newRestorer(e.sinks)
	e.startedAt = e.clock()
	return e, nil
}

// clock returns now in UTC at microsecond precision, the precision the
// store keeps.
func (e *Engine) clock() time.Time { return e.now().UTC().Truncate(time.Microsecond) }

// Start runs the startup steps (see the package doc) and then starts the
// loops, which run until ctx is cancelled; Wait waits for them. The
// Dead-Man's-Switch grace starts here. Start may be called once; a startup
// error starts no loop.
func (e *Engine) Start(ctx context.Context) error {
	err := errors.New("engine: already started")
	e.startOnce.Do(func() { err = e.start(ctx) })
	return err
}

func (e *Engine) start(ctx context.Context) error {
	now := e.clock()
	e.startedAt = now
	retained, err := e.st.RetainSinks(ctx, e.sinkTargets)
	if err != nil {
		return fmt.Errorf("engine: startup: %w", err)
	}
	if retained.Removed > 0 {
		e.log.Info("dropped delivery state of removed sinks", "rows", retained.Removed)
	}
	for _, r := range retained.Retargeted {
		// The sink ID only: the target may be private (a chat, a URL).
		e.log.Info("sink target changed, its messages are forgotten and open issues posted afresh",
			"sink", r.ID, "rows", r.Rows)
	}
	rr, err := e.st.Reroute(ctx)
	if err != nil {
		return fmt.Errorf("engine: startup: %w", err)
	}
	if rr.Opened+rr.Retired > 0 {
		e.log.Info("re-applied routes", "opened", rr.Opened, "retired", rr.Retired)
	}
	synced, err := e.st.SyncDisabledSources(ctx, e.cfg.DisabledSources)
	if err != nil {
		return fmt.Errorf("engine: startup: %w", err)
	}
	if len(synced.Disabled)+len(synced.Enabled) > 0 {
		e.log.Info("synced disabled sources", "disabled", synced.Disabled, "enabled", synced.Enabled)
	}
	if n, err := e.st.EndUnboundSessions(ctx, e.binding); err != nil {
		return fmt.Errorf("engine: startup: %w", err)
	} else if n > 0 {
		e.log.Info("admin token changed, sessions ended", "sessions", n)
	}
	if err := e.startCollectors(ctx, now); err != nil {
		return fmt.Errorf("engine: startup: %w", err)
	}
	stale, err := e.staleSources(ctx)
	if err != nil {
		return fmt.Errorf("engine: startup: %w", err)
	}
	for _, src := range stale {
		if _, err := e.reconcile(ctx, src, nil, now); err != nil {
			return fmt.Errorf("engine: startup: resolve %s: %w", src, err)
		}
	}
	if len(stale) > 0 {
		e.log.Info("resolved issues of disabled or orphaned sources", "sources", stale)
	}

	e.goLoop(ctx, LoopDelivery, e.deliveryPoll, e.wake, e.DeliverPending)
	if len(e.refreshed) > 0 {
		e.goLoop(ctx, LoopRefresh, e.cfg.RefreshInterval(), nil, e.RefreshMessages)
	}
	e.startWatching(ctx)
	e.goLoop(ctx, LoopDMS, e.cfg.DMSCheckInterval, nil, func(ctx context.Context) error {
		return errors.Join(e.CheckDeadMansSwitch(ctx), e.CheckCloudReachability(ctx))
	})
	e.goLoop(ctx, LoopFleet, FleetCheckInterval, e.fleetWake, e.CheckFleet)
	e.goLoop(ctx, LoopPrune, e.pruneInterval, nil, e.Prune)
	for _, id := range e.collectorIDs {
		if e.noCollectorLoops {
			break
		}
		r := e.collectors[id]
		e.goLoop(ctx, CollectorLoop(id), r.spec.Interval, nil, func(ctx context.Context) error { return e.collect(ctx, r) })
	}
	return nil
}

// Wait blocks until every loop started by Start has returned (after the
// Start context is cancelled). It returns at once if Start was not called.
func (e *Engine) Wait() { e.wg.Wait() }

// goLoop runs pass once, then on every tick of the named loop and on every
// wake-up (wake may be nil), until ctx is done.
func (e *Engine) goLoop(ctx context.Context, name string, every time.Duration, wake <-chan struct{}, pass func(context.Context) error) {
	c, stop := e.ticker(name, every)
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer stop()
		for {
			if err := pass(ctx); err != nil && ctx.Err() == nil {
				e.log.Warn("loop pass failed", "loop", name, "err", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-c:
			case <-wake:
			}
		}
	}()
}

// wakeDelivery asks the delivery loop for a pass without blocking.
func (e *Engine) wakeDelivery() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// scope returns the relay project's scope of src.
func (e *Engine) scope(src protocol.SourceID) reconciler.Scope {
	return reconciler.Scope{Project: e.cfg.ProjectID, Source: src}
}

// reconcile runs one reconcile round for src under its scope lock and wakes
// the delivery loop if it produced events.
func (e *Engine) reconcile(ctx context.Context, src protocol.SourceID, observed []protocol.Observation, now time.Time) (reconciler.Result, error) {
	sc := e.scope(src)
	unlock := e.lockScope(sc)
	defer unlock()
	return e.reconcileLocked(ctx, sc, observed, now)
}

func (e *Engine) reconcileLocked(ctx context.Context, sc reconciler.Scope, observed []protocol.Observation, now time.Time) (reconciler.Result, error) {
	if e.hooks.onReconcile != nil {
		e.hooks.onReconcile(sc)
	}
	res, err := reconciler.Process(ctx, e.st, sc, observed, now)
	if err != nil {
		return res, err
	}
	if len(res.Events) > 0 {
		e.wakeDelivery()
	}
	return res, nil
}

// Prune deletes history older than the config's retention. The prune loop
// calls it; it is exported for tests and manual triggers.
func (e *Engine) Prune(ctx context.Context) error {
	now := e.clock()
	res, err := e.st.Prune(ctx, e.clock, now.Add(-e.cfg.Retention.Resolved), now.Add(-e.cfg.Retention.Metrics))
	if err != nil {
		return err
	}
	sessions, err := e.st.PruneSessions(ctx, now)
	if err != nil {
		return err
	}
	unbound, err := e.st.EndUnboundSessions(ctx, e.binding)
	if err != nil {
		return err
	}
	sessions += unbound
	if res.Issues+res.Metrics+sessions > 0 {
		e.log.Debug("pruned history", "issues", res.Issues, "metrics", res.Metrics, "sessions", sessions)
	}
	return nil
}

// scopeLocks is a set of per-scope mutexes. Entries are reference-counted
// and removed when unused, so the map does not grow with every source ever
// seen.
type scopeLocks struct {
	mu sync.Mutex
	m  map[reconciler.Scope]*scopeLock
}

type scopeLock struct {
	mu   sync.Mutex
	refs int
}

// lock locks sc and returns its unlock function. If sc is locked already,
// onWait (if not nil) is called before blocking.
func (l *scopeLocks) lock(sc reconciler.Scope, onWait func(reconciler.Scope)) (unlock func()) {
	l.mu.Lock()
	sl := l.m[sc]
	if sl == nil {
		sl = &scopeLock{}
		l.m[sc] = sl
	}
	sl.refs++
	l.mu.Unlock()
	if !sl.mu.TryLock() {
		if onWait != nil {
			onWait(sc)
		}
		sl.mu.Lock()
	}
	return func() {
		sl.mu.Unlock()
		l.mu.Lock()
		sl.refs--
		if sl.refs == 0 {
			delete(l.m, sc)
		}
		l.mu.Unlock()
	}
}

// scopeHooks let tests observe the scope lock (export_test.go). All are
// nil in production and set before the engine is used concurrently.
type scopeHooks struct {
	// onWait is called when a caller finds the scope locked, right before
	// it blocks.
	onWait func(reconciler.Scope)
	// onReconcile is called inside every reconcile round, under the lock.
	onReconcile func(reconciler.Scope)
	// onVersionRead is called by the fleet check right after it read a
	// version source's open issues, before Evaluate and the reconcile.
	onVersionRead func(reconciler.Scope)
}

// lockScope locks sc and returns its unlock function.
func (e *Engine) lockScope(sc reconciler.Scope) (unlock func()) {
	return e.locks.lock(sc, e.hooks.onWait)
}

// withScope runs fn under sc's lock.
func (e *Engine) withScope(sc reconciler.Scope, fn func() error) error {
	unlock := e.lockScope(sc)
	defer unlock()
	return fn()
}
