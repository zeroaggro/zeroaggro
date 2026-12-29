package fleet

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// Feed polling defaults.
const (
	// DefaultFeedInterval is how often FeedCache.Run polls the feed when
	// FeedOptions.Interval is 0.
	DefaultFeedInterval = time.Hour
	// MinFeedInterval is the shortest FeedOptions.Interval allowed.
	MinFeedInterval = 5 * time.Minute
	// feedWarnEvery is the most often a channel's failing fetch is logged at
	// warn level; repeats in between go to debug.
	feedWarnEvery = 24 * time.Hour
)

// channels are the channels a FeedCache follows, in a fixed order.
var channels = [...]update.Channel{update.ChannelStable, update.ChannelEdge}

// FeedOptions configures a FeedCache.
type FeedOptions struct {
	// FeedBaseURL is the https base of the feed; empty means
	// update.DefaultFeedBaseURL.
	FeedBaseURL string
	// Interval is the poll interval of Run: 0 means DefaultFeedInterval,
	// anything else must be at least MinFeedInterval.
	Interval time.Duration
	// Keys are the trusted signing keys; nil means update.TrustedKeys(),
	// the keys compiled into the binary (production always leaves it nil).
	// With no key at all the cache is idle (see NewFeedCache).
	Keys []update.PublicKey
	// HTTPClient is used for every request; nil means update's default
	// client with timeouts.
	HTTPClient *http.Client
	// Now is the clock for verification and expiry; nil means time.Now.
	Now func() time.Time
	// Logger receives fetch failures (warn at most once per 24 h per
	// channel while it keeps failing; a recovery, logged at info, re-arms
	// the warning) and recoveries; nil discards.
	Logger *slog.Logger
	// OnChange, when set, is called after a Refresh accepted a manifest
	// with a new serial on any channel (also when the Refresh was then
	// cancelled), so the caller can re-evaluate its agents at once. It runs
	// on the refreshing goroutine after the refresh is done, so it may call
	// Snapshot or even Refresh, but it should return quickly: Run waits for
	// it. Run and a manual Refresh can call it at the same time, so it must
	// be safe to run concurrently with itself (for example a non-blocking
	// send on a channel with a buffer of one).
	OnChange func()
}

// FeedCache holds the latest verified manifest of the stable and edge
// channels in memory. Run polls the feed; Snapshot reads the cache.
//
// Every manifest passes update.Verify with the trusted keys and the
// channel's previous update.State (signature, replay, downgrade and expiry
// rules), so there is no second trust path. A failed fetch keeps the last
// verified manifest until it expires, so the cache works on with the feed
// unreachable; Snapshot never returns an expired manifest. The state lives
// only as long as the process.
//
// It is safe for concurrent use. Snapshot never waits for the network.
type FeedCache struct {
	clients  []*update.Client // one per channels entry; nil when idle
	interval time.Duration
	now      func() time.Time
	log      *slog.Logger
	onChange func()

	refreshMu sync.Mutex // serialises Refresh

	mu    sync.RWMutex
	state [len(channels)]channelState
}

// channelState is what the cache knows about one channel.
type channelState struct {
	verify   update.State
	manifest update.Manifest // valid when have
	have     bool
	failing  bool
	lastWarn time.Time
}

// NewFeedCache validates opts and returns a cache. With no trusted key
// (TrustedKeys is empty until release keys are committed) it logs that
// once and returns an idle cache: Run and Refresh make no request and
// Snapshot stays empty, so every channel stays unknown to Evaluate.
func NewFeedCache(opts FeedOptions) (*FeedCache, error) {
	interval := opts.Interval
	switch {
	case interval == 0:
		interval = DefaultFeedInterval
	case interval < MinFeedInterval:
		return nil, fmt.Errorf("fleet: feed interval %s is shorter than %s", interval, MinFeedInterval)
	}
	base := opts.FeedBaseURL
	if base == "" {
		base = update.DefaultFeedBaseURL
	}
	if err := update.ValidateFeedBaseURL(base); err != nil {
		return nil, fmt.Errorf("fleet: feed base URL: %w", err)
	}
	c := &FeedCache{interval: interval, now: opts.Now, log: opts.Logger, onChange: opts.OnChange}
	if c.now == nil {
		c.now = time.Now
	}
	if c.log == nil {
		c.log = slog.New(slog.DiscardHandler)
	}
	c.log = c.log.With("component", "fleet")
	keys := opts.Keys
	if keys == nil {
		keys = update.TrustedKeys()
	}
	if len(keys) == 0 {
		c.log.Warn("release feed checks are idle: this build trusts no release signing key")
		return c, nil
	}
	for _, ch := range channels {
		cl, err := update.NewClient(update.Options{
			FeedBaseURL: base,
			Channel:     ch,
			Keys:        keys,
			HTTPClient:  opts.HTTPClient,
			Now:         c.now,
		})
		if err != nil {
			return nil, fmt.Errorf("fleet: %w", err)
		}
		c.clients = append(c.clients, cl)
	}
	return c, nil
}

// Run refreshes the cache at once and then every interval until ctx is
// done. It returns at once for an idle cache.
func (c *FeedCache) Run(ctx context.Context) {
	if c.clients == nil {
		return
	}
	t := time.NewTicker(c.interval)
	defer t.Stop()
	for {
		c.Refresh(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Refresh fetches and verifies every channel once (each fetch is bounded
// by update.Client's own timeout). A failure keeps the channel's last
// verified manifest and is logged; it is never returned, because the
// cache's readers cannot act on it.
func (c *FeedCache) Refresh(ctx context.Context) {
	if c.clients == nil {
		return
	}
	if c.refresh(ctx) && c.onChange != nil {
		c.onChange() // outside refreshMu, so it may call Refresh
	}
}

// refresh does Refresh's work under refreshMu and reports whether any
// channel accepted a manifest with a new serial.
func (c *FeedCache) refresh(ctx context.Context) (changed bool) {
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	for i, cl := range c.clients {
		c.mu.RLock()
		prev := c.state[i].verify
		c.mu.RUnlock()
		m, st, err := cl.Check(ctx, prev) // the only network I/O; no lock held
		if err != nil && ctx.Err() != nil {
			break // cancelled: not a feed problem; keep what earlier channels earned
		}
		now := c.now()

		c.mu.Lock()
		s := &c.state[i]
		if err == nil {
			changed = changed || !s.have || s.manifest.Serial != m.Serial
			s.verify, s.manifest, s.have = st, m, true
		}
		logRecovered, logWarn := s.record(err, now)
		c.mu.Unlock()

		ch := channels[i]
		switch {
		case logRecovered:
			c.log.Info("release feed is reachable again", "channel", ch, "version", m.Version, "serial", m.Serial)
		case logWarn:
			c.log.Warn("release feed check failed; keeping the last verified manifest until it expires",
				"channel", ch, "error", err)
		case err != nil:
			c.log.Debug("release feed check failed", "channel", ch, "error", err)
		}
	}
	return changed
}

// record updates the failure bookkeeping after a check and reports whether
// to log a recovery or a warning. Consecutive failures warn at most once
// per feedWarnEvery; a success re-arms the warning, so a new outage after a
// logged recovery warns at once.
func (s *channelState) record(err error, now time.Time) (recovered, warn bool) {
	if err == nil {
		recovered, s.failing, s.lastWarn = s.failing, false, time.Time{}
		return recovered, false
	}
	s.failing = true
	if s.lastWarn.IsZero() || now.Sub(s.lastWarn) >= feedWarnEvery {
		s.lastWarn = now
		return false, true
	}
	return false, false
}

// Snapshot returns the verified manifests that have not expired at the
// cache's clock. It never blocks on a fetch in progress.
func (c *FeedCache) Snapshot() FeedSnapshot {
	now := c.now()
	c.mu.RLock()
	defer c.mu.RUnlock()
	var fs FeedSnapshot
	for i, ch := range channels {
		s := c.state[i]
		if s.have && !s.manifest.Expired(now) {
			fs.set(ch, s.manifest)
		}
	}
	return fs
}

// FeedSnapshot is the set of verified, unexpired manifests Evaluate checks
// against. The zero value has none. FeedCache.Snapshot builds it; tests
// fill the fields directly.
type FeedSnapshot struct {
	// Stable and Edge are the channels' manifests; a zero Manifest (Serial
	// 0, which no valid manifest has) means none. They share their slices
	// with the cache: read them, never modify them.
	Stable, Edge update.Manifest
}

// Manifest returns the manifest of channel, if there is one.
func (s FeedSnapshot) Manifest(channel update.Channel) (update.Manifest, bool) {
	var m update.Manifest
	switch channel {
	case update.ChannelStable:
		m = s.Stable
	case update.ChannelEdge:
		m = s.Edge
	}
	return m, m.Serial != 0
}

func (s *FeedSnapshot) set(channel update.Channel, m update.Manifest) {
	switch channel {
	case update.ChannelStable:
		s.Stable = m
	case update.ChannelEdge:
		s.Edge = m
	}
}
