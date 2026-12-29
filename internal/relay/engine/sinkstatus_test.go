package engine_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/engine"
	. "github.com/zeroaggro/zeroaggro/internal/relay/engine/enginetest"
	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Sinks lists the legacy chats and sinks[] by ID with their routes, and
// follows deliveries: failed, held after a 429, delivered.
func TestSinksStatus(t *testing.T) {
	tg := NewTelegram(t)
	clock := NewClock(T0)
	c := DefaultConfig(t, tg)
	c.Sinks = []map[string]any{webhookEntry(t, "hook", "http://127.0.0.1:1/hook", protocol.SeverityWarn, "b", "a")}
	h := NewHarness(t, c, clock, tg)
	sinks := func() map[string]api.RelaySink {
		t.Helper()
		list, err := h.Engine.Sinks(ctx, string(ProjectID))
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]api.RelaySink{}
		last := ""
		for _, s := range list {
			if s.ID <= last {
				t.Fatalf("not sorted by ID: %+v", list)
			}
			last = s.ID
			out[s.ID] = s
		}
		return out
	}
	got := sinks()
	if len(got) != 3 {
		t.Fatalf("sinks %+v", got)
	}
	fallbacks := 0
	for id, s := range got {
		if s.Status != (api.SinkStatus{}) || s.RouteTags == nil {
			t.Fatalf("%s: %+v, want an empty status and tags", id, s)
		}
		if s.Fallback {
			fallbacks++
			if s.Type != "telegram" || len(s.RouteTags) != 0 {
				t.Fatalf("fallback %+v", s)
			}
		}
	}
	if s := got["webhook:hook"]; fallbacks != 1 || strings.Join(s.RouteTags, ",") != "a,b" || s.MinSeverity != protocol.SeverityWarn {
		t.Fatalf("sinks %+v", got)
	}

	opsID := ""
	for id, s := range got {
		if s.Type == "telegram" && len(s.RouteTags) == 1 && s.RouteTags[0] == "ops" {
			opsID = id
		}
	}
	tg.On("sendMessage", Flood(120))
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk", Obs("var", protocol.SeverityWarn, "var full", "ops"))}, nil))
	h.Deliver()
	s := sinks()[opsID].Status
	if s.LastDeliveredAt != nil || s.LastError == nil || s.LastError.Kind != api.SinkRateLimited || s.HeldUntil == nil ||
		!s.HeldUntil.Equal(T0.Add(120*time.Second)) {
		t.Fatalf("after a 429: %+v %+v", s, s.LastError)
	}
	clock.Advance(engine.BackoffMax)
	h.Deliver()
	s = sinks()[opsID].Status
	if s.LastDeliveredAt == nil || !s.LastDeliveredAt.Equal(clock.Now()) || s.HeldUntil != nil || s.LastError == nil {
		t.Fatalf("after the delivery: %+v", s)
	}

	// An unreachable target: its address is in the error, never in the list.
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk", Obs("var", protocol.SeverityWarn, "var full", "ops"),
		Obs("tmp", protocol.SeverityWarn, "tmp full", "a"))}, nil))
	h.Deliver()
	if e := sinks()["webhook:hook"].Status.LastError; e == nil || e.Kind != api.SinkUnreachable {
		t.Fatalf("webhook error %+v", e)
	}
	list, err := h.Engine.Sinks(ctx, string(ProjectID))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"127.0.0.1", "refused", "dial", BotToken} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("the list shows %q: %s", secret, raw)
		}
	}

	if _, err := h.Engine.Sinks(ctx, "other"); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("another project: %v", err)
	}
}
