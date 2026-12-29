package engine_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	. "github.com/zeroaggro/zeroaggro/internal/relay/engine/enginetest"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/reconciler"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

// Tests of #35 slice 2: sink calls run outside the scope lock, through
// store leases. They synchronise on the fake Bot API (Hold) and on the
// engine's scope-lock hooks (SetScopeHooksForTest), never on sleeps.

var diskScope = reconciler.Scope{Project: ProjectID, Source: "nas/disk"}

// ingestAsync ingests b as agent id in a goroutine and reports its error.
func ingestAsync(h *Harness, id protocol.AgentID, b protocol.Batch) <-chan error {
	done := make(chan error, 1)
	agent := h.Agent(id)
	now := h.Clock.Now()
	go func() {
		_, err := h.Engine.Ingest(ctx, agent, b, now)
		done <- err
	}()
	return done
}

// deliverAsync runs one delivery pass with c in a goroutine.
func deliverAsync(h *Harness, c context.Context) <-chan error {
	done := make(chan error, 1)
	go func() { done <- h.Engine.DeliverPending(c) }()
	return done
}

func disk(title string) protocol.Batch {
	return Batch(T0, []protocol.Snapshot{Snap("nas/disk", Obs("x", protocol.SeverityWarn, title, "ops"))}, nil)
}

func TestIngestDoesNotBlockOnInFlightDelivery(t *testing.T) {
	h := newHarness(t, nil)
	h.Ingest("nas-01", disk("v1"))
	entered, release := h.TG.Hold("sendMessage")
	delivered := deliverAsync(h, ctx)
	await(t, "the send to reach the Bot API", entered)

	// The send of nas/disk is in flight; a batch for nas/disk goes through.
	if err := await(t, "ingest of the scope while its delivery is in flight", ingestAsync(h, "nas-01", disk("v2"))); err != nil {
		t.Fatal(err)
	}
	release()
	if err := await(t, "delivery", delivered); err != nil {
		t.Fatal(err)
	}
	// v1 was posted; the commit kept its ID and owes v2 as an edit.
	sends := h.TG.CallsOf("sendMessage")
	if len(sends) != 1 || !strings.Contains(sends[0].Text, "v1") {
		t.Fatalf("sends: %+v", sends)
	}
	h.Deliver()
	edits := h.TG.CallsOf("editMessageText")
	if len(edits) != 1 || edits[0].MessageID != sends[0].MessageID || !strings.Contains(edits[0].Text, "v2") {
		t.Fatalf("edits: %+v", edits)
	}
	if live := h.TG.Live(OpsChat); !slices.Equal(live, []int64{sends[0].MessageID}) {
		t.Fatalf("live: %v", live)
	}
}

func TestDMSHeartbeatDoesNotBlockOnInFlightDMSDelivery(t *testing.T) {
	h := newHarness(t, nil)
	h.Ingest("nas-01", Batch(T0, nil, nil)) // interval 60s
	h.Clock.Set(T0.Add(10 * time.Minute))
	if err := h.Engine.CheckDeadMansSwitch(ctx); err != nil {
		t.Fatal(err)
	}
	if len(dmsIssue(t, h)) != 1 {
		t.Fatal("setup: DMS not open")
	}
	entered, release := h.TG.Hold("sendMessage")
	delivered := deliverAsync(h, ctx)
	alert := await(t, "the DMS alert to reach the Bot API", entered)
	if alert.ChatID != OpsChat {
		t.Fatalf("alert: %+v", alert)
	}

	// The agent is back while its alert is in flight: the heartbeat
	// resolves the DMS without waiting for Telegram.
	if err := await(t, "heartbeat while the DMS alert is in flight", ingestAsync(h, "nas-01", Batch(h.Clock.Now(), nil, nil))); err != nil {
		t.Fatal(err)
	}
	if is := dmsIssue(t, h); len(is) != 0 {
		t.Fatalf("DMS still open after the heartbeat: %+v", is)
	}
	release()
	if err := await(t, "delivery", delivered); err != nil {
		t.Fatal(err)
	}
	// The alert landed after the resolve: its ID was kept, so the next
	// pass deletes it.
	posted := h.TG.CallsOf("sendMessage")
	if len(posted) != 1 {
		t.Fatalf("sends: %+v", posted)
	}
	h.Deliver()
	if dels := h.TG.CallsOf("deleteMessage"); len(dels) != 1 || dels[0].MessageID != posted[0].MessageID {
		t.Fatalf("the late alert was not deleted: %+v", h.TG.Calls())
	}
	if live := h.TG.Live(OpsChat); len(live) != 0 {
		t.Fatalf("live: %v", live)
	}
}

// scopeBarrier blocks the next reconcile round of sc (once armed) and
// reports callers that find sc locked.
type scopeBarrier struct {
	sc      reconciler.Scope
	armed   atomic.Bool
	inRound chan struct{}
	proceed chan struct{}
	waiting chan struct{}
}

func newScopeBarrier(t *testing.T, h *Harness, sc reconciler.Scope) *scopeBarrier {
	b := &scopeBarrier{sc: sc, inRound: make(chan struct{}, 1), proceed: make(chan struct{}), waiting: make(chan struct{}, 16)}
	h.Engine.SetScopeHooksForTest(
		func(s reconciler.Scope) {
			if s == b.sc {
				b.waiting <- struct{}{}
			}
		},
		func(s reconciler.Scope) {
			if s == b.sc && b.armed.CompareAndSwap(true, false) {
				b.inRound <- struct{}{}
				<-b.proceed
			}
		})
	t.Cleanup(b.open)
	return b
}

// open lets the blocked round continue (idempotent).
func (b *scopeBarrier) open() {
	select {
	case <-b.proceed:
	default:
		close(b.proceed)
	}
}

func TestReconcileRoundsOfSameScopeAreSerialized(t *testing.T) {
	h := newHarness(t, nil)
	b := newScopeBarrier(t, h, diskScope)
	b.armed.Store(true)
	first := ingestAsync(h, "nas-01", disk("v1"))
	await(t, "the first round to hold the scope", b.inRound)

	second := ingestAsync(h, "nas-01", disk("v2"))
	await(t, "the second round to wait for the scope", b.waiting)
	// Another scope is not blocked meanwhile.
	smart := Batch(T0, []protocol.Snapshot{Snap("nas/smart", Obs("sda", protocol.SeverityWarn, "sda", "ops"))}, nil)
	if err := await(t, "ingest of another scope", ingestAsync(h, "nas-01", smart)); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-second:
		t.Fatalf("the second round of nas/disk finished (err %v) inside the first", err)
	default:
	}
	b.open()
	for _, c := range []<-chan error{first, second} {
		if err := await(t, "ingest", c); err != nil {
			t.Fatal(err)
		}
	}
	var titles []string
	for _, is := range openIssues(t, h) {
		if is.SourceID == "nas/disk" {
			titles = append(titles, is.Title)
		}
	}
	if !slices.Equal(titles, []string{"v2"}) {
		t.Fatalf("the rounds did not run one after the other: %v", titles)
	}
}

// A send that Telegram answers while the engine is shutting down is still
// recorded: its commit runs on a detached context.
func TestSuccessfulSendIsCommittedAfterCancel(t *testing.T) {
	h := newHarness(t, nil)
	h.Ingest("nas-01", disk("v1"))
	b := newScopeBarrier(t, h, diskScope)
	entered, release := h.TG.Hold("sendMessage")
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	delivered := deliverAsync(h, runCtx)
	await(t, "the send to reach the Bot API", entered)

	// Hold the scope lock with a round that changes nothing, so the
	// delivery has to wait for it to record the send.
	b.armed.Store(true)
	ingested := ingestAsync(h, "nas-01", disk("v1"))
	await(t, "the round to hold the scope", b.inRound)
	release() // Telegram answers
	await(t, "the delivery to wait for the scope to record the send", b.waiting)
	cancel() // shutdown
	b.open()
	if err := await(t, "ingest", ingested); err != nil {
		t.Fatal(err)
	}
	if err := await(t, "delivery", delivered); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	sends := h.TG.CallsOf("sendMessage")
	cands, err := h.Store.RefreshCandidates(ctx, &diskScope)
	if err != nil {
		t.Fatal(err)
	}
	if len(sends) != 1 || len(cands) != 1 || cands[0].MessageID != sink.MessageID(strconv.FormatInt(sends[0].MessageID, 10)) {
		t.Fatalf("the posted message was not recorded: sends %+v, stored %+v", sends, cands)
	}
}

// Shutdown cancels a hung send: the loops stop, and the row stays pending
// without a counted attempt, for the next start.
func TestShutdownReleasesAHungDelivery(t *testing.T) {
	h := newHarness(t, nil)
	runCtx, stop := context.WithCancel(ctx)
	if err := h.Engine.Start(runCtx); err != nil {
		t.Fatal(err)
	}
	entered, release := h.TG.Hold("sendMessage") // answers only after the shutdown
	h.Ingest("nas-01", disk("v1"))
	await(t, "the send to reach the Bot API", entered)
	stop()
	done := make(chan struct{})
	go func() { h.Engine.Wait(); close(done) }()
	await(t, "the loops to stop with a send in flight", done)
	await(t, "the fake Bot API to drop the cancelled send", h.TG.GaveUp("sendMessage"))
	got := pendingAttempts(t, h, "nas/disk")
	if len(got) != 1 {
		t.Fatalf("pending after shutdown: %v", got)
	}
	for id, n := range got {
		if n != 0 {
			t.Fatalf("%s: a cancelled send counted as attempt %d", id, n)
		}
	}
	// The lease is gone: a new pass claims and delivers the row.
	release()
	h.Deliver()
	if live := h.TG.Live(OpsChat); len(live) != 1 {
		t.Fatalf("redelivery after shutdown: %+v", h.TG.Calls())
	}
}

// A commit that finds the row changed in flight wakes the delivery loop,
// so the owed edit does not wait for the next poll.
func TestChangedInFlightDeliveryWakesTheLoop(t *testing.T) {
	h := newHarness(t, nil)
	h.Ingest("nas-01", disk("v1"))
	h.Engine.TakeWakeForTest()
	entered, release := h.TG.Hold("sendMessage")
	delivered := deliverAsync(h, ctx)
	await(t, "the send to reach the Bot API", entered)
	if err := await(t, "ingest", ingestAsync(h, "nas-01", disk("v2"))); err != nil {
		t.Fatal(err)
	}
	if !h.Engine.TakeWakeForTest() {
		t.Fatal("setup: the ingest did not wake delivery")
	}
	release()
	if err := await(t, "delivery", delivered); err != nil {
		t.Fatal(err)
	}
	if !h.Engine.TakeWakeForTest() {
		t.Fatal("the commit owes an edit but did not wake delivery")
	}
}

// A failed rotation wakes the delivery loop: a pass may have skipped the
// row while the refresh held it.
func TestFailedRotationWakesTheLoop(t *testing.T) {
	h := newHarness(t, nil)
	h.Ingest("nas-01", disk("v1"))
	h.Deliver()
	h.Clock.Advance(44 * time.Hour)
	h.Engine.TakeWakeForTest()
	h.TG.On("sendMessage", ServerError())
	if err := h.Engine.RefreshMessages(ctx); err == nil {
		t.Fatal("setup: the rotation did not fail")
	}
	if !h.Engine.TakeWakeForTest() {
		t.Fatal("a failed rotation did not wake delivery")
	}
}
