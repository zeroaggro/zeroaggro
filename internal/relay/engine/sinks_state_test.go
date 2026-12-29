package engine_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/engine"
	. "github.com/zeroaggro/zeroaggro/internal/relay/engine/enginetest"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// A sinks[] Telegram entry whose chat changes under the same id forgets
// its messages at the next start: no edit or delete ever uses the old
// chat's message IDs, the old message stays as it is, and the open issue is
// posted afresh in the new chat (review 1 P2-1, PR #165).
func TestSinkTargetChangeForgetsMessages(t *testing.T) {
	const chatA, chatB = int64(-400), int64(-500)
	tg := NewTelegram(t)
	clock := NewClock(T0)
	c := DefaultConfig(t, nil)
	c.Sinks = []map[string]any{telegramEntry(t, "family", chatA, tg.Srv.URL)}
	first := NewHarness(t, c, clock, tg)
	startStop := func(h *Harness) { // runs the startup steps, which record the sink's target
		t.Helper()
		runCtx, stop := context.WithCancel(ctx)
		if err := h.Engine.Start(runCtx); err != nil {
			t.Fatal(err)
		}
		stop()
		h.Engine.Wait()
	}
	startStop(first)
	first.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk", Obs("var", protocol.SeverityWarn, "var full"))}, nil))
	first.Deliver()
	oldIDs := tg.Live(chatA)
	if len(oldIDs) != 1 {
		t.Fatalf("setup: chat A %v", oldIDs)
	}
	first.Store.Close()

	c.Sinks = []map[string]any{telegramEntry(t, "family", chatB, tg.Srv.URL)}
	clock.Advance(time.Minute)
	h := NewHarness(t, c, clock, tg)
	runCtx, stop := context.WithCancel(ctx)
	if err := h.Engine.Start(runCtx); err != nil {
		t.Fatal(err)
	}
	h.WaitDelivered("the open issue posted in chat B", 1)
	stop()
	h.Engine.Wait()
	if live := tg.Live(chatB); len(live) != 1 {
		t.Fatalf("chat B after the target change: %v, want one message", live)
	}

	// The issue changes and then resolves: the new chat's message is
	// edited and deleted, the old one never touched.
	clock.Advance(time.Minute)
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk", Obs("var", protocol.SeverityWarn, "var fuller"))}, nil))
	h.Deliver()
	clock.Advance(time.Minute)
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk")}, nil))
	h.Deliver()
	for _, call := range tg.Calls() {
		if call.Method != "sendMessage" && slices.Contains(oldIDs, call.MessageID) {
			t.Fatalf("call with chat A's message ID: %+v", call)
		}
	}
	if !slices.Equal(tg.Live(chatA), oldIDs) {
		t.Fatalf("chat A's message changed: %v", tg.Live(chatA))
	}
	if live := tg.Live(chatB); len(live) != 0 {
		t.Fatalf("chat B's message was not resolved: %v", live)
	}
	if n := len(tg.CallsOf("editMessageText")); n != 1 {
		t.Fatalf("edits: %d, want the one in chat B", n)
	}
}

// SendTest builds only the requested sink, so one sink that cannot be
// built does not block testing another, and its own build error wraps
// ErrSinkConfig (review 1 P3-3, PR #165).
func TestSendTestBuildsOnlyTheRequestedSink(t *testing.T) {
	clock := NewClock(time.Now())
	recv := &hookReceiver{t: t, clock: clock}
	srv := httptest.NewServer(recv)
	defer srv.Close()
	c := DefaultConfig(t, nil)
	c.Sinks = []map[string]any{webhookEntry(t, "bad", srv.URL, protocol.SeverityInfo), webhookEntry(t, "good", srv.URL, protocol.SeverityInfo)}
	cfg := c.Parse(t)
	bad, ok := cfg.Sink("webhook:bad")
	if !ok {
		t.Fatal("webhook:bad not parsed")
	}
	bad.Webhook.URL = "ftp://broken.example" // what config.Parse would reject; build fails
	if err := engine.SendTest(ctx, cfg, "webhook:good", engine.TestOptions{Timeout: 5 * time.Second}); err != nil {
		t.Fatalf("good sink blocked by the bad one: %v", err)
	}
	if err := engine.SendTest(ctx, cfg, "webhook:bad", engine.TestOptions{Timeout: 5 * time.Second}); !errors.Is(err, engine.ErrSinkConfig) {
		t.Fatalf("bad sink: %v, want ErrSinkConfig", err)
	}
}
