package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agentcollector "github.com/zeroaggro/zeroaggro/internal/agent/collector"
	agentconfig "github.com/zeroaggro/zeroaggro/internal/agent/config"
	"github.com/zeroaggro/zeroaggro/internal/binswap"
	"github.com/zeroaggro/zeroaggro/internal/relay/engine"
	. "github.com/zeroaggro/zeroaggro/internal/relay/engine/enginetest"
	"github.com/zeroaggro/zeroaggro/internal/selfupdate"
	"github.com/zeroaggro/zeroaggro/internal/updatestate"
	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/fleet"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/reconciler"
	"github.com/zeroaggro/zeroaggro/pkg/update"
	"github.com/zeroaggro/zeroaggro/pkg/update/updatetest"
)

// The fleet version check (issue #115 slice 3, fleet.go), end to end with
// a signed test feed: fleet.FeedCache verifies updatetest's manifests with
// its keys, exactly as production verifies the real feed.

// switchFeed is a FeedSource that can be turned off (every channel
// unknown), as when the cached manifest has expired or the feed was never
// reached.
type switchFeed struct {
	mu   sync.Mutex
	real engine.FeedSource
	off  bool
}

func (f *switchFeed) Snapshot() fleet.FeedSnapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.off {
		return fleet.FeedSnapshot{}
	}
	return f.real.Snapshot()
}

func (f *switchFeed) set(off bool) {
	f.mu.Lock()
	f.off = off
	f.mu.Unlock()
}

// fleetHarness is a relay harness whose engine judges versions against a
// signed test feed that publishes stable v1.4.0 (serial 1).
type fleetHarness struct {
	*Harness
	feed   *updatetest.Feed
	cache  *fleet.FeedCache
	source *switchFeed
}

func newFleetHarness(t *testing.T) *fleetHarness {
	t.Helper()
	return newFleetHarnessWith(t, nil)
}

// newFleetHarnessWith is newFleetHarness with edit applied to the default
// config first.
func newFleetHarnessWith(t *testing.T, edit func(*Config)) *fleetHarness {
	t.Helper()
	tf := updatetest.New(t)
	clock := NewClock(T0)
	tf.Publish(updatetest.Manifest(update.ChannelStable, "v1.4.0", 1, T0))
	tf.Publish(updatetest.Manifest(update.ChannelEdge, "v1.5.0-edge.7.gabcdef0", 1, T0)) // a missing channel makes every refresh retry
	cache, err := fleet.NewFeedCache(fleet.FeedOptions{
		FeedBaseURL: tf.BaseURL(), Keys: tf.Keys(), HTTPClient: tf.HTTPClient(), Now: clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	cache.Refresh(ctx)
	if _, ok := cache.Snapshot().Manifest(update.ChannelStable); !ok {
		t.Fatal("test feed: no verified stable manifest")
	}
	src := &switchFeed{real: cache}
	tg := NewTelegram(t)
	c := DefaultConfig(t, tg)
	if edit != nil {
		edit(&c)
	}
	h := NewHarnessWith(t, c, clock, tg, func(o *engine.Options) { o.Feed = src })
	return &fleetHarness{Harness: h, feed: tf, cache: cache, source: src}
}

// heartbeat ingests a heartbeat-only batch of agent with version and update
// at the harness clock, stamped endpoint.
func (h *fleetHarness) heartbeat(agent protocol.AgentID, version string, u *protocol.UpdateStatus, endpoint protocol.ActiveEndpoint) {
	h.T.Helper()
	b := Batch(h.Clock.Now(), nil, nil)
	b.Heartbeat.AgentVersion, b.Heartbeat.Update, b.Heartbeat.ActiveEndpoint = version, u, endpoint
	h.Ingest(agent, b)
}

// dataBatch ingests a batch with data (a snapshot of nas/disk) stamped
// endpoint, as an agent's collect round.
func (h *fleetHarness) dataBatch(agent protocol.AgentID, version string, endpoint protocol.ActiveEndpoint) {
	h.T.Helper()
	b := Batch(h.Clock.Now(), []protocol.Snapshot{Snap("nas/disk")}, nil)
	b.Heartbeat.AgentVersion, b.Heartbeat.ActiveEndpoint = version, endpoint
	h.Ingest(agent, b)
}

func (h *fleetHarness) check() {
	h.T.Helper()
	if err := h.Engine.CheckFleet(ctx); err != nil {
		h.T.Fatalf("CheckFleet: %v", err)
	}
}

// versionIssues returns the issues of agent's version source with status
// ("" = both).
func versionIssues(t *testing.T, h *Harness, agent protocol.AgentID, status protocol.Status) []protocol.Issue {
	t.Helper()
	res, err := h.Engine.Issues(ctx, string(ProjectID), api.IssueQuery{Status: status, ResolvedLimit: api.MaxResolvedLimit})
	if err != nil {
		t.Fatal(err)
	}
	var out []protocol.Issue
	for _, is := range res.Issues {
		if is.SourceID == protocol.VersionSourceID(string(agent)) {
			out = append(out, is)
		}
	}
	slices.SortFunc(out, func(a, b protocol.Issue) int {
		if a.StableKey != b.StableKey {
			if a.StableKey < b.StableKey {
				return -1
			}
			return 1
		}
		return a.FirstSeenAt.Compare(b.FirstSeenAt)
	})
	return out
}

func TestFleetOutdatedEscalatesAndResolves(t *testing.T) {
	h := newFleetHarness(t)
	h.heartbeat("nas-01", "v1.1.0", nil, "")
	if !h.Engine.TakeFleetWakeForTest() {
		t.Fatal("the first heartbeat did not wake the fleet loop")
	}
	h.check()
	open := versionIssues(t, h.Harness, "nas-01", protocol.StatusOpen)
	if len(open) != 1 || open[0].StableKey != fleet.KeyOutdated || open[0].Severity != protocol.SeverityWarn ||
		open[0].Title != "NAS is on v1.1.0, current is v1.4.0" {
		t.Fatalf("open = %+v, want one warn version:outdated", open)
	}
	first := open[0].FirstSeenAt
	// The source is receiver-owned and bound to the agent, like its DMS
	// source, and the node counts the issue.
	var found bool
	for _, s := range mustSources(t, h.Harness) {
		if s.ID == protocol.VersionSourceID("nas-01") {
			found = s.ReceiverOwned && s.AgentID == "nas-01"
		}
	}
	if !found {
		t.Fatal("version source missing, not receiver-owned or not bound to nas-01")
	}
	if n := nodeStatus(t, h.Harness, "nas-01"); n.OpenIssues != 1 || n.WorstSeverity == nil || *n.WorstSeverity != protocol.SeverityWarn {
		t.Fatalf("node = %d open, worst %v; want 1 warn", n.OpenIssues, n.WorstSeverity)
	}
	// The same heartbeat again neither wakes the loop nor changes the issue.
	h.Clock.Advance(time.Minute)
	h.heartbeat("nas-01", "v1.1.0", nil, "")
	if h.Engine.TakeFleetWakeForTest() {
		t.Fatal("an unchanged heartbeat woke the fleet loop")
	}

	// A security release escalates the same occurrence to critical.
	h.feed.Publish(func() update.Manifest {
		m := updatetest.Manifest(update.ChannelStable, "v1.4.1", 2, T0)
		m.SecurityForced = true
		return m
	}())
	h.cache.Refresh(ctx)
	h.check()
	open = versionIssues(t, h.Harness, "nas-01", protocol.StatusOpen)
	if len(open) != 1 || open[0].Severity != protocol.SeverityCritical || !open[0].FirstSeenAt.Equal(first) ||
		open[0].Title != "NAS is on v1.1.0, security update v1.4.1 required" {
		t.Fatalf("open = %+v, want the same occurrence escalated to critical", open)
	}

	// An updated heartbeat resolves it.
	h.Clock.Advance(time.Minute)
	h.heartbeat("nas-01", "v1.4.1", nil, "")
	if !h.Engine.TakeFleetWakeForTest() {
		t.Fatal("a new agent_version did not wake the fleet loop")
	}
	h.check()
	if open := versionIssues(t, h.Harness, "nas-01", protocol.StatusOpen); len(open) != 0 {
		t.Fatalf("open after the update = %+v", open)
	}
	if all := versionIssues(t, h.Harness, "nas-01", ""); len(all) != 1 {
		t.Fatalf("occurrences = %+v, want exactly one (resolved)", all)
	}
}

func mustSources(t *testing.T, h *Harness) []api.Source {
	t.Helper()
	res, err := h.Engine.Sources(ctx, string(ProjectID))
	if err != nil {
		t.Fatal(err)
	}
	return res.Sources
}

// TestFleetUnknownChannelKeepsIssue: decision 7. With no verified manifest
// (expired, never fetched) the feed neither opens nor resolves the issue,
// even when the agent reports a new version.
func TestFleetUnknownChannelKeepsIssue(t *testing.T) {
	h := newFleetHarness(t)
	h.heartbeat("nas-01", "v1.1.0", nil, "")
	h.check()
	before := versionIssues(t, h.Harness, "nas-01", protocol.StatusOpen)
	if len(before) != 1 {
		t.Fatalf("open = %+v", before)
	}
	h.source.set(true)
	h.Clock.Advance(time.Minute)
	h.heartbeat("nas-01", "v1.1.1", nil, "") // still outdated, but the feed cannot say
	h.check()
	after := versionIssues(t, h.Harness, "nas-01", protocol.StatusOpen)
	if len(after) != 1 || after[0].ID != before[0].ID || !after[0].FirstSeenAt.Equal(before[0].FirstSeenAt) ||
		after[0].Title != before[0].Title || after[0].Severity != before[0].Severity {
		t.Fatalf("unknown channel changed the issue: %+v, was %+v", after, before[0])
	}
	// pi-02 with an unknown channel opens nothing.
	h.heartbeat("pi-02", "v1.0.0", nil, "")
	h.check()
	if open := versionIssues(t, h.Harness, "pi-02", protocol.StatusOpen); len(open) != 0 {
		t.Fatalf("an unknown channel opened %+v", open)
	}
}

// TestFleetHostUpdater: the host updater's heartbeat raises the managed
// service's issue and the updater binary's issue separately.
func TestFleetHostUpdater(t *testing.T) {
	h := newFleetHarness(t)
	u := &protocol.UpdateStatus{Component: "relay", CurrentVersion: "v1.1.0", Mode: protocol.UpdateModeAuto,
		Channel: protocol.UpdateChannelStable, State: protocol.UpdateStateIdle}
	h.heartbeat("pi-02", "v1.0.0", u, "")
	h.check()
	open := versionIssues(t, h.Harness, "pi-02", protocol.StatusOpen)
	if len(open) != 2 || open[0].StableKey != fleet.KeyOutdated || open[0].Title != "Relay (pi-02) is on v1.1.0, current is v1.4.0" ||
		open[1].StableKey != fleet.KeyUpdaterOutdated || open[1].Title != "Updater (pi-02) is on v1.0.0, current is v1.4.0" {
		t.Fatalf("open = %+v, want the service and the updater issue", open)
	}
	// The service updates; the updater binary stays behind.
	u2 := *u
	u2.CurrentVersion = "v1.4.0"
	h.Clock.Advance(time.Minute)
	h.heartbeat("pi-02", "v1.0.0", &u2, "")
	h.check()
	open = versionIssues(t, h.Harness, "pi-02", protocol.StatusOpen)
	if len(open) != 1 || open[0].StableKey != fleet.KeyUpdaterOutdated {
		t.Fatalf("open = %+v, want only the updater issue", open)
	}
	if n := nodeStatus(t, h.Harness, "pi-02"); n.Update == nil || n.Update.CurrentVersion != "v1.4.0" || n.Update.Component != "relay" {
		t.Fatalf("Node.Update = %+v", n.Update)
	}
}

// TestFleetMirrorSuppression: the relay judges an agent's version only
// while it holds the agent's data: as its primary (no active_endpoint) or
// during a fallback run (a data batch stamped "fallback"). An agent on the
// cloud mirrors its heartbeats to the relay stamped "fallback" until the
// cloud has accepted its data, then "primary": neither stamp alone is a
// failover, so the relay opens nothing (found by e2e scenario 7: the start
// blip opened and resolved a warn on the relay).
func TestFleetMirrorSuppression(t *testing.T) {
	h := newFleetHarness(t)
	for _, ep := range []protocol.ActiveEndpoint{protocol.ActiveEndpointFallback, protocol.ActiveEndpointPrimary, protocol.ActiveEndpointFallback} {
		h.Clock.Advance(time.Second)
		h.heartbeat("nas-01", "v1.1.0", nil, ep)
		h.check()
		if all := versionIssues(t, h.Harness, "nas-01", ""); len(all) != 0 {
			t.Fatalf("heartbeat mirror stamped %q: %+v, want nothing", ep, all)
		}
	}
	// Failed over: the first data batch stamped "fallback" starts the run
	// and wakes the check, without a new stamp.
	h.Engine.TakeFleetWakeForTest()
	h.Clock.Advance(time.Minute)
	h.dataBatch("nas-01", "v1.1.0", protocol.ActiveEndpointFallback)
	if !h.Engine.TakeFleetWakeForTest() {
		t.Fatal("the start of a fallback run did not wake the fleet loop")
	}
	h.check()
	if open := versionIssues(t, h.Harness, "nas-01", protocol.StatusOpen); len(open) != 1 {
		t.Fatalf("failed over: open = %+v, want the warn", open)
	}
	// A heartbeat mid-run keeps it.
	h.Clock.Advance(time.Second)
	h.heartbeat("nas-01", "v1.1.0", nil, protocol.ActiveEndpointFallback)
	h.check()
	if open := versionIssues(t, h.Harness, "nas-01", protocol.StatusOpen); len(open) != 1 {
		t.Fatalf("mid-run heartbeat: open = %+v, want the warn", open)
	}
	// Back on the primary: the relay resolves its copy.
	h.Clock.Advance(time.Minute)
	h.heartbeat("nas-01", "v1.1.0", nil, protocol.ActiveEndpointPrimary)
	h.check()
	if open := versionIssues(t, h.Harness, "nas-01", protocol.StatusOpen); len(open) != 0 {
		t.Fatalf("back on primary: open = %+v", open)
	}
	// The relay as the agent's primary (no stamp) judges every round.
	h.Clock.Advance(time.Minute)
	h.heartbeat("nas-01", "v1.1.0", nil, "")
	h.check()
	if open := versionIssues(t, h.Harness, "nas-01", protocol.StatusOpen); len(open) != 1 {
		t.Fatalf("relay as primary: open = %+v, want the warn", open)
	}
}

// TestFleetRefusalRoutesLikeTheDMS: the refusal issue stands in for the
// agent's Dead-Man's-Switch page, so it carries the agent's dms_route_tags
// and reaches the same chats (review P2-1). With Telegram routes and no
// default chat, an untagged refusal issue would reach no chat at all.
func TestFleetRefusalRoutesLikeTheDMS(t *testing.T) {
	h := newFleetHarnessWith(t, func(c *Config) { c.Telegram.DefaultChatID = 0 })
	agent := h.Agent("nas-01") // dms_route_tags ["ops"]
	h.heartbeat("nas-01", "v1.4.0", nil, "")
	h.Clock.Advance(time.Minute)
	if err := h.Engine.RecordRefusal(ctx, agent, 1, 2, h.Clock.Now()); err != nil {
		t.Fatal(err)
	}
	h.check()
	open := versionIssues(t, h.Harness, "nas-01", protocol.StatusOpen)
	if len(open) != 1 || open[0].StableKey != fleet.KeyProtocolRefused || !slices.Equal(open[0].RouteTags, []string{"ops"}) {
		t.Fatalf("open = %+v, want the refusal issue tagged ops", open)
	}
	h.Deliver()
	sends := h.TG.CallsOf("sendMessage")
	if len(sends) != 1 || sends[0].ChatID != OpsChat || !strings.Contains(sends[0].Text, "NAS uses protocol v1, this receiver needs v2 or later") {
		t.Fatalf("refusal sends = %+v, want one to the ops chat", sends)
	}

	// The page it replaces goes to the same chat: accepted again, then
	// silent, the DMS pages ops.
	h.heartbeat("nas-01", "v1.4.0", nil, "")
	h.check()
	h.Clock.Advance(2 * time.Hour)
	if err := h.Engine.CheckDeadMansSwitch(ctx); err != nil {
		t.Fatal(err)
	}
	h.Deliver()
	var dms []Call
	for _, c := range h.TG.CallsOf("sendMessage") {
		if strings.Contains(c.Text, "NAS") && !strings.Contains(c.Text, "protocol") {
			dms = append(dms, c)
		}
	}
	if len(dms) != 1 || dms[0].ChatID != OpsChat {
		t.Fatalf("DMS sends = %+v, want one to the ops chat", dms)
	}
}

// TestFleetRefusal: decision 8 on the relay. A recorded refusal raises the
// critical version issue, the Dead-Man's-Switch does not page, an accepted
// batch clears both; a refusal of an agent the relay never heard from
// writes nothing, and repeated refusals write at most once a minute.
func TestFleetRefusal(t *testing.T) {
	h := newFleetHarness(t)
	agent := h.Agent("nas-01")
	// Never seen: no row is created.
	if err := h.Engine.RecordRefusal(ctx, agent, 1, 2, h.Clock.Now()); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := h.Store.AgentState(ctx, "nas-01"); ok {
		t.Fatal("a refusal created the agent's row")
	}
	if h.Engine.TakeFleetWakeForTest() {
		t.Fatal("a refusal that wrote nothing woke the fleet loop")
	}

	h.heartbeat("nas-01", "v1.4.0", nil, "")
	before, _, _ := h.Store.AgentState(ctx, "nas-01")
	h.Engine.TakeFleetWakeForTest()
	h.Clock.Advance(10 * time.Second)
	if err := h.Engine.RecordRefusal(ctx, agent, 1, 2, h.Clock.Now()); err != nil {
		t.Fatal(err)
	}
	if !h.Engine.TakeFleetWakeForTest() {
		t.Fatal("a recorded refusal did not wake the fleet loop")
	}
	st, _, _ := h.Store.AgentState(ctx, "nas-01")
	if !st.Refusal.Refused() || st.Refusal.ProtocolVersion != 1 || st.Refusal.MinProtocol != 2 || !st.Refusal.At.Equal(h.Clock.Now()) {
		t.Fatalf("refusal = %+v", st.Refusal)
	}
	if !st.LastSeenAt.Equal(before.LastSeenAt) || st.AgentVersion != before.AgentVersion || st.IntervalSec != before.IntervalSec {
		t.Fatalf("the refusal touched liveness: %+v, was %+v", st, before)
	}
	// Bounded: within a minute nothing is written again.
	at := st.Refusal.At
	h.Clock.Advance(30 * time.Second)
	if err := h.Engine.RecordRefusal(ctx, agent, 1, 2, h.Clock.Now()); err != nil {
		t.Fatal(err)
	}
	if st, _, _ := h.Store.AgentState(ctx, "nas-01"); !st.Refusal.At.Equal(at) || h.Engine.TakeFleetWakeForTest() {
		t.Fatalf("a refusal inside a minute was written: %+v", st.Refusal)
	}
	h.Clock.Advance(31 * time.Second)
	if err := h.Engine.RecordRefusal(ctx, agent, 1, 2, h.Clock.Now()); err != nil {
		t.Fatal(err)
	}
	if st, _, _ := h.Store.AgentState(ctx, "nas-01"); !st.Refusal.At.Equal(h.Clock.Now()) {
		t.Fatalf("a refusal after a minute was not written: %+v", st.Refusal)
	}

	h.check()
	open := versionIssues(t, h.Harness, "nas-01", protocol.StatusOpen)
	if len(open) != 1 || open[0].StableKey != fleet.KeyProtocolRefused || open[0].Severity != protocol.SeverityCritical ||
		open[0].Title != "NAS uses protocol v1, this receiver needs v2 or later" {
		t.Fatalf("open = %+v, want the critical refusal", open)
	}
	// The feed does not matter for it.
	h.source.set(true)
	h.check()
	if open := versionIssues(t, h.Harness, "nas-01", protocol.StatusOpen); len(open) != 1 {
		t.Fatalf("unknown channel dropped the refusal: %+v", open)
	}
	h.source.set(false)
	// Long past the Dead-Man's-Switch threshold (and the startup grace),
	// the relay does not page the refused agent.
	h.Clock.Advance(time.Hour)
	if err := h.Engine.CheckDeadMansSwitch(ctx); err != nil {
		t.Fatal(err)
	}
	for _, is := range openIssues(t, h.Harness) {
		if is.SourceID == protocol.DeadMansSwitchSourceID("nas-01") {
			t.Fatalf("the Dead-Man's-Switch paged a refused agent: %+v", is)
		}
	}
	// An accepted batch clears the refusal and its issue.
	h.heartbeat("nas-01", "v1.4.0", nil, "")
	if !h.Engine.TakeFleetWakeForTest() {
		t.Fatal("clearing a refusal did not wake the fleet loop")
	}
	if st, _, _ := h.Store.AgentState(ctx, "nas-01"); st.Refusal.Refused() {
		t.Fatalf("an accepted batch kept the refusal: %+v", st.Refusal)
	}
	h.check()
	if open := versionIssues(t, h.Harness, "nas-01", protocol.StatusOpen); len(open) != 0 {
		t.Fatalf("open after the accepted batch = %+v", open)
	}
	// Silent again: now the Dead-Man's-Switch pages as usual.
	h.Clock.Advance(time.Hour)
	if err := h.Engine.CheckDeadMansSwitch(ctx); err != nil {
		t.Fatal(err)
	}
	var paged bool
	for _, is := range openIssues(t, h.Harness) {
		paged = paged || is.SourceID == protocol.DeadMansSwitchSourceID("nas-01")
	}
	if !paged {
		t.Fatal("the Dead-Man's-Switch did not page once the refusal was cleared")
	}
}

// TestFleetRefusalMirrored: a refusal stays judged while the agent mirrors.
func TestFleetRefusalMirrored(t *testing.T) {
	h := newFleetHarness(t)
	h.heartbeat("nas-01", "v1.1.0", nil, protocol.ActiveEndpointPrimary)
	h.Clock.Advance(time.Minute)
	if err := h.Engine.RecordRefusal(ctx, h.Agent("nas-01"), 1, 2, h.Clock.Now()); err != nil {
		t.Fatal(err)
	}
	h.check()
	open := versionIssues(t, h.Harness, "nas-01", protocol.StatusOpen)
	if len(open) != 1 || open[0].StableKey != fleet.KeyProtocolRefused {
		t.Fatalf("mirrored and refused: open = %+v, want only the refusal", open)
	}
}

// TestFleetConcurrentRoundsNeverReopen: decision 7's concurrency rule,
// interleaved deterministically through the engine's test hooks. Round A
// (the feed unknown: it carries the open issue) has just read the open
// issues, before Evaluate and the reconcile, when round B starts (the feed
// known again and the agent updated: it resolves the issue). B must wait
// for A's lock and read the issues after A, so it resolves the issue and
// nothing reopens it. Were the read outside the lock (no lock, or the lock
// taken only after the read and Evaluate), B would run to the end in that
// gap and A carry the stale issue back: resolved, then reopened.
func TestFleetConcurrentRoundsNeverReopen(t *testing.T) {
	h := newFleetHarness(t)
	h.heartbeat("nas-01", "v1.1.0", nil, "")
	h.check()
	h.Clock.Advance(time.Minute)
	h.heartbeat("nas-01", "v1.4.0", nil, "") // stored; no round has judged it yet
	h.source.set(true)                       // round A sees no verified manifest

	ver := reconciler.Scope{Project: ProjectID, Source: protocol.VersionSourceID("nas-01")}
	var armed atomic.Bool
	armed.Store(true)
	bWaiting := make(chan struct{}, 1)
	bDone := make(chan error, 1)
	bFinished := make(chan struct{})
	h.Engine.SetScopeHooksForTest(func(sc reconciler.Scope) {
		if sc == ver {
			bWaiting <- struct{}{}
		}
	}, nil)
	h.Engine.SetVersionReadHookForTest(func(sc reconciler.Scope) {
		if sc != ver || !armed.CompareAndSwap(true, false) {
			return
		}
		// Round A has read the open issues: start round B with the feed
		// back and wait until it blocks on the lock (or, were A's read
		// outside the lock, until it finishes).
		h.source.set(false)
		go func() {
			bDone <- h.Engine.CheckFleet(context.Background())
			close(bFinished)
		}()
		select {
		case <-bWaiting:
		case <-bFinished:
		}
	})
	h.check() // round A
	if err := <-bDone; err != nil {
		t.Fatal(err)
	}
	all := versionIssues(t, h.Harness, "nas-01", "")
	if len(all) != 1 || all[0].Status != protocol.StatusResolved {
		t.Fatalf("occurrences = %+v, want one, resolved", all)
	}
	// A later round, with either feed state, keeps it resolved.
	h.Engine.SetScopeHooksForTest(nil, nil)
	h.Engine.SetVersionReadHookForTest(nil)
	h.source.set(true)
	h.check()
	if all := versionIssues(t, h.Harness, "nas-01", ""); len(all) != 1 || all[0].Status != protocol.StatusResolved {
		t.Fatalf("occurrences after an unknown-feed round = %+v", all)
	}
}

// TestFleetStaleSourceResolvedOnStart: the version source of an agent that
// left the config is resolved at the next start, like its DMS source.
func TestFleetStaleSourceResolvedOnStart(t *testing.T) {
	h := newFleetHarness(t)
	h.heartbeat("pi-02", "v1.1.0", nil, "")
	h.check()
	if open := versionIssues(t, h.Harness, "pi-02", protocol.StatusOpen); len(open) != 1 {
		t.Fatalf("open = %+v", open)
	}
	c := DefaultConfig(t, nil)
	c.DBPath = h.Config.DBPath
	c.Agents = c.Agents[:1] // pi-02 leaves the config
	h.Store.Close()
	h2 := NewHarness(t, c, h.Clock, nil)
	if err := h2.Engine.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if open := versionIssues(t, h2, "pi-02", protocol.StatusOpen); len(open) != 0 {
		t.Fatalf("stale version source kept %+v", open)
	}
}

// TestFleetLeavesUpdaterFaultsToTheAgent: decision 1 of #115. A failed
// self-update is the agent's own issue (its update collector's
// update:* key on "<host>/update"); the receiver's version check never
// adds a second one for it. A real selfupdate.Manager settles a pending
// update that kept failing to start: once with the previous binary there
// (Status rolled_back, issue update:rollback) and once without it (Status
// error, issue update:rollback_failed). Its heartbeat and its collector's
// snapshot reach the relay; the agent runs the feed's current version.
func TestFleetLeavesUpdaterFaultsToTheAgent(t *testing.T) {
	for name, tc := range map[string]struct {
		havePrev bool
		state    protocol.UpdateState
		key      protocol.StableKey
	}{
		"rolled_back":     {havePrev: true, state: protocol.UpdateStateRolledBack, key: "update:rollback"},
		"rollback_failed": {havePrev: false, state: protocol.UpdateStateError, key: "update:rollback_failed"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFleetHarness(t)
			dir := t.TempDir()
			exe := filepath.Join(dir, "zeroaggro-agent")
			stateDir := filepath.Join(dir, "state")
			if err := os.WriteFile(exe, []byte("v1.4.0"), 0o755); err != nil {
				t.Fatal(err)
			}
			if tc.havePrev {
				if err := os.WriteFile(binswap.For(exe).Prev, []byte("v1.3.0"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := updatestate.MkDir(stateDir); err != nil {
				t.Fatal(err)
			}
			pending, err := json.Marshal(map[string]any{
				"schema_version": 1, "from": "v1.3.0", "to": "v1.4.0", "attempts": 3,
				"started_at": T0.Add(-10 * time.Minute), "deadline": T0.Add(10 * time.Minute),
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(stateDir, "pending.json"), pending, 0o600); err != nil {
				t.Fatal(err)
			}
			m, err := selfupdate.New(selfupdate.Options{
				Component: update.ComponentAgent,
				Config: agentconfig.Update{Mode: protocol.UpdateModeNotify, Channel: update.ChannelStable,
					FeedURL: h.feed.BaseURL(), StateDir: stateDir},
				Version: "v1.4.0", Executable: exe, Keys: h.feed.Keys(), HTTPClient: h.feed.HTTPClient(), Now: h.Clock.Now,
			})
			if err != nil {
				t.Fatal(err)
			}
			err = m.Preflight(ctx)
			if tc.havePrev != errors.Is(err, selfupdate.ErrRestart) || (!tc.havePrev && err == nil) {
				t.Fatalf("Preflight = %v (status %+v)", err, m.Status())
			}
			status := m.Status()
			if status.State != tc.state {
				t.Fatalf("Status = %+v, want state %s", status, tc.state)
			}
			res, err := agentcollector.NewUpdate("nas/update", m.Issues).Collect(ctx, h.Clock.Now())
			if err != nil || res.Snapshot == nil {
				t.Fatalf("collect: %v %+v", err, res)
			}

			b := Batch(h.Clock.Now(), []protocol.Snapshot{*res.Snapshot}, nil)
			b.Heartbeat.AgentVersion, b.Heartbeat.Update = "v1.4.0", &status
			h.Ingest("nas-01", b)
			h.check()

			var warnOrWorse []protocol.Issue
			for _, is := range openIssues(t, h.Harness) {
				if is.Severity.Rank() >= protocol.SeverityWarn.Rank() {
					warnOrWorse = append(warnOrWorse, is)
				}
			}
			if len(warnOrWorse) != 1 || warnOrWorse[0].SourceID != "nas/update" || warnOrWorse[0].StableKey != tc.key {
				t.Fatalf("open warn+ issues = %+v, want only the agent's %s", warnOrWorse, tc.key)
			}
			if all := versionIssues(t, h.Harness, "nas-01", ""); len(all) != 0 {
				t.Fatalf("version source holds %+v, want nothing", all)
			}
		})
	}
}
