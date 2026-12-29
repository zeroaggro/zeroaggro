package fleet_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/fleet"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
	"github.com/zeroaggro/zeroaggro/pkg/update/updatetest"
)

// clock is a settable test clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// logRecord is one captured log line.
type logRecord struct {
	level   slog.Level
	msg     string
	channel string
}

// logSink captures every record, debug included.
type logSink struct {
	mu      sync.Mutex
	records []logRecord
}

func (s *logSink) Enabled(context.Context, slog.Level) bool { return true }
func (s *logSink) WithAttrs([]slog.Attr) slog.Handler       { return s }
func (s *logSink) WithGroup(string) slog.Handler            { return s }
func (s *logSink) Handle(_ context.Context, r slog.Record) error {
	rec := logRecord{level: r.Level, msg: r.Message}
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "channel" {
			rec.channel = a.Value.String()
		}
		return true
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = append(s.records, rec)
	return nil
}

// count returns how many records of level mention channel ("" = any).
func (s *logSink) count(level slog.Level, channel string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.records {
		if r.level == level && (channel == "" || r.channel == channel) {
			n++
		}
	}
	return n
}

// countingTransport counts requests and can hold them until released.
type countingTransport struct {
	next     http.RoundTripper
	requests atomic.Int64
	hold     chan struct{} // nil: no hold
	holdPath string        // hold only requests whose path contains it
	started  chan struct{} // receives once per held request
}

func (t *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	t.requests.Add(1)
	if t.hold != nil && strings.Contains(r.URL.Path, t.holdPath) {
		t.started <- struct{}{}
		select {
		case <-t.hold:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
	return t.next.RoundTrip(r)
}

type fixture struct {
	feed      *updatetest.Feed
	clock     *clock
	logs      *logSink
	transport *countingTransport
	changes   atomic.Int64
	cache     *fleet.FeedCache
}

func newFixture(t *testing.T, edit ...func(*fleet.FeedOptions)) *fixture {
	t.Helper()
	f := &fixture{feed: updatetest.New(t), clock: &clock{t: issued}, logs: &logSink{}}
	base := f.feed.HTTPClient()
	f.transport = &countingTransport{next: base.Transport}
	hc := *base
	hc.Transport = f.transport
	opts := fleet.FeedOptions{
		FeedBaseURL: f.feed.BaseURL(),
		Keys:        f.feed.Keys(),
		HTTPClient:  &hc,
		Now:         f.clock.Now,
		Logger:      slog.New(f.logs),
		OnChange:    func() { f.changes.Add(1) },
	}
	for _, e := range edit {
		e(&opts)
	}
	c, err := fleet.NewFeedCache(opts)
	if err != nil {
		t.Fatal(err)
	}
	f.cache = c
	return f
}

func (f *fixture) publish(channel update.Channel, version string, serial uint64) update.Manifest {
	m := updatetest.Manifest(channel, version, serial, f.clock.Now())
	f.feed.Publish(m)
	return m
}

func checkVersions(t *testing.T, s fleet.FeedSnapshot, stableV, edgeV string) {
	t.Helper()
	for _, c := range []struct {
		ch   update.Channel
		want string
	}{{update.ChannelStable, stableV}, {update.ChannelEdge, edgeV}} {
		m, ok := s.Manifest(c.ch)
		if got := map[bool]string{true: m.Version, false: ""}[ok]; got != c.want {
			t.Errorf("%s: version %q, want %q", c.ch, got, c.want)
		}
	}
}

func TestFeedCacheFetchesBothChannels(t *testing.T) {
	f := newFixture(t)
	checkVersions(t, f.cache.Snapshot(), "", "")
	f.publish(update.ChannelStable, "v1.4.0", 1)
	f.publish(update.ChannelEdge, "v1.4.1-edge.5.gaaaaaaa", 1)
	f.cache.Refresh(context.Background())
	checkVersions(t, f.cache.Snapshot(), "v1.4.0", "v1.4.1-edge.5.gaaaaaaa")
	if n := f.changes.Load(); n != 1 {
		t.Fatalf("OnChange called %d times, want 1", n)
	}

	// A re-poll of the same payloads changes nothing.
	f.cache.Refresh(context.Background())
	if n := f.changes.Load(); n != 1 {
		t.Fatalf("OnChange called %d times after a re-poll, want 1", n)
	}

	// A new release on one channel.
	f.clock.Add(time.Hour)
	f.publish(update.ChannelStable, "v1.5.0", 2)
	f.cache.Refresh(context.Background())
	checkVersions(t, f.cache.Snapshot(), "v1.5.0", "v1.4.1-edge.5.gaaaaaaa")
	if n := f.changes.Load(); n != 2 {
		t.Fatalf("OnChange called %d times after a new release, want 2", n)
	}
	if n := f.logs.count(slog.LevelWarn, ""); n != 0 {
		t.Fatalf("%d warnings on a healthy feed", n)
	}
}

// The cache keeps the trust rules of update.Verify: a replayed, downgraded
// or untrusted manifest never replaces the verified one.
func TestFeedCacheKeepsVerifiedManifest(t *testing.T) {
	f := newFixture(t)
	f.publish(update.ChannelStable, "v1.4.0", 5)
	f.publish(update.ChannelEdge, "v1.4.1-edge.5.gaaaaaaa", 5)
	f.cache.Refresh(context.Background())

	f.clock.Add(time.Hour)
	f.publish(update.ChannelStable, "v1.5.0", 4)               // replay: lower serial
	f.publish(update.ChannelEdge, "v1.4.1-edge.4.gbbbbbbb", 6) // downgrade
	f.cache.Refresh(context.Background())
	checkVersions(t, f.cache.Snapshot(), "v1.4.0", "v1.4.1-edge.5.gaaaaaaa")

	other := updatetest.New(t) // signed by a key the cache does not trust
	m := updatetest.Manifest(update.ChannelStable, "v1.6.0", 9, f.clock.Now())
	other.Publish(m)
	f.feed.PublishRaw(update.ChannelStable, fetchRaw(t, other, update.ChannelStable))
	f.feed.PublishRaw(update.ChannelEdge, []byte("not an envelope"))
	f.cache.Refresh(context.Background())
	checkVersions(t, f.cache.Snapshot(), "v1.4.0", "v1.4.1-edge.5.gaaaaaaa")
	if n := f.changes.Load(); n != 1 {
		t.Fatalf("OnChange called %d times, want 1", n)
	}
}

func fetchRaw(t *testing.T, feed *updatetest.Feed, ch update.Channel) []byte {
	t.Helper()
	resp, err := feed.HTTPClient().Get(feed.BaseURL() + "/" + string(ch) + ".json")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestFeedCacheUntrustedFeedStaysEmpty(t *testing.T) {
	other := updatetest.New(t)
	f := newFixture(t, func(o *fleet.FeedOptions) { o.Keys = other.Keys() })
	f.publish(update.ChannelStable, "v1.4.0", 1)
	f.publish(update.ChannelEdge, "v1.4.1-edge.5.gaaaaaaa", 1)
	f.cache.Refresh(context.Background())
	checkVersions(t, f.cache.Snapshot(), "", "")
	if n := f.changes.Load(); n != 0 {
		t.Fatalf("OnChange called %d times", n)
	}
}

// An expired manifest is dropped from the snapshot (Verify's expiry rule:
// expires_at plus 10 minutes), also while the feed is unreachable.
func TestFeedCacheDropsExpiredManifest(t *testing.T) {
	f := newFixture(t)
	m := f.publish(update.ChannelStable, "v1.4.0", 1)
	f.feed.PublishRaw(update.ChannelEdge, []byte("down")) // answers at once, unlike a 404
	f.cache.Refresh(context.Background())
	f.feed.PublishRaw(update.ChannelStable, []byte("down"))

	f.clock.Add(m.ExpiresAt.Add(10 * time.Minute).Sub(f.clock.Now()))
	checkVersions(t, f.cache.Snapshot(), "v1.4.0", "")
	f.clock.Add(time.Second)
	checkVersions(t, f.cache.Snapshot(), "", "")
	f.cache.Refresh(context.Background())
	checkVersions(t, f.cache.Snapshot(), "", "")

	// A fresh signature brings it back.
	f.publish(update.ChannelStable, "v1.4.0", 2)
	f.cache.Refresh(context.Background())
	checkVersions(t, f.cache.Snapshot(), "v1.4.0", "")
}

// Fetch failures warn at most once per 24 h per channel; repeats go to
// debug, and a recovery is logged once.
func TestFeedCacheRateLimitsWarnings(t *testing.T) {
	f := newFixture(t)
	f.publish(update.ChannelStable, "v1.4.0", 1)
	// The edge channel serves no envelope: every edge fetch fails. (A 404
	// would fail too, after update.Client's 2 s retry.)
	f.feed.PublishRaw(update.ChannelEdge, []byte("down"))
	f.cache.Refresh(context.Background())
	if got := f.logs.count(slog.LevelWarn, "edge"); got != 1 {
		t.Fatalf("edge warnings after the first failure: %d, want 1", got)
	}
	for range 5 {
		f.clock.Add(time.Hour)
		f.cache.Refresh(context.Background())
	}
	if got := f.logs.count(slog.LevelWarn, "edge"); got != 1 {
		t.Fatalf("edge warnings after 6 failures within 24 h: %d, want 1", got)
	}
	if got := f.logs.count(slog.LevelDebug, "edge"); got != 5 {
		t.Fatalf("edge debug lines: %d, want 5", got)
	}
	if got := f.logs.count(slog.LevelWarn, "stable"); got != 0 {
		t.Fatalf("stable warnings: %d, want 0", got)
	}

	f.clock.Add(19 * time.Hour) // 24 h after the first warning
	f.cache.Refresh(context.Background())
	if got := f.logs.count(slog.LevelWarn, "edge"); got != 2 {
		t.Fatalf("edge warnings after 24 h: %d, want 2", got)
	}

	f.publish(update.ChannelEdge, "v1.4.1-edge.5.gaaaaaaa", 1)
	f.cache.Refresh(context.Background())
	f.cache.Refresh(context.Background())
	if got := f.logs.count(slog.LevelInfo, "edge"); got != 1 {
		t.Fatalf("edge recovery lines: %d, want 1", got)
	}
	checkVersions(t, f.cache.Snapshot(), "v1.4.0", "v1.4.1-edge.5.gaaaaaaa")

	// A new outage soon after the recovery warns at once: the recovery
	// re-armed the warning.
	f.clock.Add(time.Hour)
	f.feed.PublishRaw(update.ChannelEdge, []byte("down"))
	f.cache.Refresh(context.Background())
	if got := f.logs.count(slog.LevelWarn, "edge"); got != 3 {
		t.Fatalf("edge warnings after a new outage: %d, want 3", got)
	}
	f.cache.Refresh(context.Background())
	if got := f.logs.count(slog.LevelWarn, "edge"); got != 3 {
		t.Fatalf("edge warnings on the second failure of the new outage: %d, want 3", got)
	}
}

// A Refresh cancelled on a later channel still reports the new manifest an
// earlier channel accepted.
func TestFeedCacheCancelledRefreshKeepsOnChange(t *testing.T) {
	f := newFixture(t)
	f.publish(update.ChannelStable, "v1.4.0", 1)
	f.publish(update.ChannelEdge, "v1.4.1-edge.5.gaaaaaaa", 1)
	f.transport.hold, f.transport.holdPath, f.transport.started = make(chan struct{}), "/edge.json", make(chan struct{}, 4)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		f.cache.Refresh(ctx)
		close(done)
	}()
	<-f.transport.started // stable is in, edge hangs
	cancel()
	<-done
	checkVersions(t, f.cache.Snapshot(), "v1.4.0", "")
	if n := f.changes.Load(); n != 1 {
		t.Fatalf("OnChange called %d times after a cancelled refresh, want 1", n)
	}
	if got := f.logs.count(slog.LevelWarn, ""); got != 0 {
		t.Fatalf("warnings after a cancelled refresh: %d", got)
	}
}

// OnChange runs after the refresh is done, so it may call Refresh itself.
func TestFeedCacheOnChangeMayRefresh(t *testing.T) {
	var cache *fleet.FeedCache
	var calls atomic.Int64
	f := newFixture(t, func(o *fleet.FeedOptions) {
		o.OnChange = func() {
			calls.Add(1)
			cache.Refresh(context.Background()) // same serials: no further OnChange
		}
	})
	cache = f.cache
	f.publish(update.ChannelStable, "v1.4.0", 1)
	f.publish(update.ChannelEdge, "v1.4.1-edge.5.gaaaaaaa", 1)
	done := make(chan struct{})
	go func() {
		cache.Refresh(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Refresh from OnChange deadlocked")
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("OnChange called %d times, want 1", n)
	}
}

// Decision 7 end to end: an empty or expired cache leaves an open issue as
// it is; once a verified manifest lands, the result is decisive again.
func TestFeedCacheUnknownChannelKeepsIssues(t *testing.T) {
	f := newFixture(t)
	agent := fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.2.0"}
	open := []protocol.Observation{openWarn}
	evaluate := func() []protocol.Observation {
		return fleet.Evaluate(agent, standing(open...), f.cache.Snapshot(), protocol.Version)
	}

	// Before the first fetch (a receiver restart).
	if got := evaluate(); !reflect.DeepEqual(got, open) {
		t.Fatalf("empty cache: %+v, want the open issue unchanged", got)
	}

	// The fetch lands: decisive. v1.2.0 is fine against v1.3.0, so the
	// issue resolves.
	m := f.publish(update.ChannelStable, "v1.3.0", 1)
	f.feed.PublishRaw(update.ChannelEdge, []byte("down"))
	f.cache.Refresh(context.Background())
	if got := evaluate(); len(got) != 0 {
		t.Fatalf("after the fetch: %+v, want []", got)
	}

	// The feed goes down and the manifest expires: the issue opened under
	// a later manifest stays as it is.
	f.clock.Add(time.Hour)
	f.publish(update.ChannelStable, "v1.4.0", 2)
	f.cache.Refresh(context.Background())
	open = evaluate()
	if len(open) != 1 || open[0].Title != "nas is on v1.2.0, current is v1.4.0" {
		t.Fatalf("after v1.4.0: %+v", open)
	}
	f.feed.PublishRaw(update.ChannelStable, []byte("down"))
	f.clock.Add(m.ExpiresAt.Sub(m.IssuedAt) + time.Hour)
	f.cache.Refresh(context.Background())
	if _, ok := f.cache.Snapshot().Manifest(update.ChannelStable); ok {
		t.Fatal("manifest still in the snapshot after expiry")
	}
	if got := evaluate(); !reflect.DeepEqual(got, open) {
		t.Fatalf("expired: %+v, want the open issue unchanged", got)
	}

	// A fresh signature makes it decisive again.
	f.publish(update.ChannelStable, "v1.4.0", 3)
	f.cache.Refresh(context.Background())
	agent.AgentVersion = "v1.4.0"
	if got := evaluate(); len(got) != 0 {
		t.Fatalf("fresh manifest, agent updated: %+v, want []", got)
	}
}

// An idle cache (no trusted keys) never resolves an issue either.
func TestFeedCacheIdleKeepsIssues(t *testing.T) {
	f := newFixture(t, func(o *fleet.FeedOptions) { o.Keys = []update.PublicKey{} })
	f.cache.Refresh(context.Background())
	open := []protocol.Observation{openWarn}
	got := fleet.Evaluate(fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.2.0"}, standing(open...), f.cache.Snapshot(), protocol.Version)
	if !reflect.DeepEqual(got, open) {
		t.Fatalf("idle cache: %+v, want the open issue unchanged", got)
	}
}

// With no trusted key the cache is idle: one warning, no request, an empty
// snapshot, and Run returns at once.
func TestFeedCacheIdleWithoutKeys(t *testing.T) {
	f := newFixture(t, func(o *fleet.FeedOptions) { o.Keys = []update.PublicKey{} })
	f.publish(update.ChannelStable, "v1.4.0", 1)
	f.cache.Refresh(context.Background())
	done := make(chan struct{})
	go func() {
		f.cache.Run(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run of an idle cache did not return")
	}
	if n := f.transport.requests.Load(); n != 0 {
		t.Fatalf("idle cache made %d requests", n)
	}
	checkVersions(t, f.cache.Snapshot(), "", "")
	if got := f.logs.count(slog.LevelWarn, ""); got != 1 {
		t.Fatalf("warnings: %d, want 1", got)
	}
}

// The compiled-in keys are empty until release keys are committed; a
// cache with Keys nil then is idle too.
func TestFeedCacheDefaultKeys(t *testing.T) {
	f := newFixture(t, func(o *fleet.FeedOptions) { o.Keys = nil })
	f.publish(update.ChannelStable, "v1.4.0", 1)
	f.cache.Refresh(context.Background())
	idle := len(update.TrustedKeys()) == 0
	if got := f.transport.requests.Load() == 0; got != idle {
		t.Fatalf("no requests = %v, want %v (trusted keys: %d)", got, idle, len(update.TrustedKeys()))
	}
	checkVersions(t, f.cache.Snapshot(), "", "")
}

// Snapshot answers while a fetch hangs, with the last verified manifest.
func TestFeedCacheSnapshotDoesNotBlock(t *testing.T) {
	f := newFixture(t)
	f.publish(update.ChannelStable, "v1.4.0", 1)
	f.publish(update.ChannelEdge, "v1.4.1-edge.5.gaaaaaaa", 1)
	f.cache.Refresh(context.Background())

	f.transport.hold, f.transport.started = make(chan struct{}), make(chan struct{}, 4)
	ctx, cancel := context.WithCancel(context.Background())
	refreshed := make(chan struct{})
	go func() {
		f.cache.Refresh(ctx)
		close(refreshed)
	}()
	<-f.transport.started
	got := make(chan fleet.FeedSnapshot, 1)
	go func() { got <- f.cache.Snapshot() }()
	select {
	case s := <-got:
		checkVersions(t, s, "v1.4.0", "v1.4.1-edge.5.gaaaaaaa")
	case <-time.After(5 * time.Second):
		t.Fatal("Snapshot blocked on a hanging fetch")
	}
	cancel()
	<-refreshed
	// Cancelling is a shutdown, not a feed failure.
	if got := f.logs.count(slog.LevelWarn, ""); got != 0 {
		t.Fatalf("warnings after a cancelled refresh: %d", got)
	}
	checkVersions(t, f.cache.Snapshot(), "v1.4.0", "v1.4.1-edge.5.gaaaaaaa")
}

func TestFeedCacheRunFetchesAtOnceAndStops(t *testing.T) {
	f := newFixture(t)
	f.publish(update.ChannelStable, "v1.4.0", 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		f.cache.Run(ctx)
		close(done)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, ok := f.cache.Snapshot().Manifest(update.ChannelStable); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Run did not fetch at start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}

func TestNewFeedCacheRejectsBadOptions(t *testing.T) {
	for name, opts := range map[string]fleet.FeedOptions{
		"short interval": {Interval: fleet.MinFeedInterval - time.Second},
		"negative":       {Interval: -time.Hour},
		"http URL":       {FeedBaseURL: "http://feed.example/v1"},
		"query":          {FeedBaseURL: "https://feed.example/v1?x=1"},
	} {
		if _, err := fleet.NewFeedCache(opts); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	for name, opts := range map[string]fleet.FeedOptions{
		"defaults":     {},
		"min interval": {Interval: fleet.MinFeedInterval},
		"no keys":      {Keys: []update.PublicKey{}, FeedBaseURL: "https://feed.example/v1"},
	} {
		if _, err := fleet.NewFeedCache(opts); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
