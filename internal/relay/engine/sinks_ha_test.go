package engine_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/engine"
	. "github.com/zeroaggro/zeroaggro/internal/relay/engine/enginetest"
	"github.com/zeroaggro/zeroaggro/internal/relay/haclient/haclienttest"
	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

// haEntry is a home_assistant sinks[] entry with its own connection to f
// (pinned to f's CA over TLS).
func haEntry(t *testing.T, f *haclienttest.Server, id, notify string, minSev protocol.Severity, tags ...string) map[string]any {
	return haEntryToken(t, f, haclienttest.Token, id, notify, minSev, tags...)
}

func haEntryToken(t *testing.T, f *haclienttest.Server, token, id, notify string, minSev protocol.Severity, tags ...string) map[string]any {
	block := map[string]any{"url": f.URL(), "token_file": writeFile(t, "ha-token", []byte(token+"\n"))}
	if f.CA != nil {
		block["ca_file"] = f.CA.File
	} else {
		block["allow_insecure_http"] = true
	}
	if notify != "" {
		block["notify_service"] = notify
	}
	return map[string]any{"id": id, "type": "home_assistant", "min_severity": string(minSev), "route_tags": tags, "home_assistant": block}
}

// haCall is one call_service the fake received: "domain.service id
// [title]".
func haCalls(t *testing.T, f *haclienttest.Server) []string {
	t.Helper()
	var out []string
	for _, c := range f.ServiceCalls() {
		var d map[string]string
		if err := json.Unmarshal(c.ServiceData, &d); err != nil {
			t.Fatal(err)
		}
		s := c.Domain + "." + c.Service
		if id := d["notification_id"]; id != "" {
			s += " " + id
		}
		if title := d["title"]; title != "" {
			s += " " + title
		}
		out = append(out, s)
	}
	return out
}

// A Home Assistant sink gets the lifecycle through the real sink: a warn
// open creates a notification, a silent update replaces it, the
// escalation to critical replaces it and pushes once, the resolve
// dismisses it. A refresh pass calls nothing.
func TestHomeAssistantSinkDeliversLifecycle(t *testing.T) {
	f := haclienttest.New(t, true)
	clock := NewClock(T0)
	c := DefaultConfig(t, nil)
	c.Sinks = []map[string]any{haEntry(t, f, "ha", "notify.mobile_app_pixel", protocol.SeverityInfo, "home")}
	h := NewHarness(t, c, clock, nil)
	step := func(obs ...protocol.Observation) {
		clock.Advance(time.Minute)
		h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk", obs...)}, nil))
		h.Deliver()
	}
	step(Obs("var", protocol.SeverityWarn, "var full", "home"), Obs("ops", protocol.SeverityCritical, "not routed", "ops"))
	step(Obs("var", protocol.SeverityWarn, "var fuller", "home"), Obs("ops", protocol.SeverityCritical, "not routed", "ops"))
	if err := h.Engine.RefreshMessages(ctx); err != nil {
		t.Fatal(err)
	}
	step(Obs("var", protocol.SeverityCritical, "var full now", "home"), Obs("ops", protocol.SeverityCritical, "not routed", "ops"))
	step()

	got := haCalls(t, f)
	if len(got) != 5 {
		t.Fatalf("calls: %q", got)
	}
	id := strings.Fields(got[0])[1]
	want := []string{
		"persistent_notification.create " + id + " [WARN] var full",
		"persistent_notification.create " + id + " [WARN] var fuller",
		"persistent_notification.create " + id + " [CRITICAL] var full now",
		"notify.mobile_app_pixel [CRITICAL] var full now",
		"persistent_notification.dismiss " + id,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !strings.HasPrefix(id, "zeroaggro_") {
		t.Fatalf("notification_id %q", id)
	}
}

// A notify service that Home Assistant refuses for good (a removed mobile
// app: not_found while it runs) does not hide the issue: the notification
// is delivered and stored, the refusal is a WARN in the engine's log, and
// the resolve dismisses it.
func TestHomeAssistantSinkRefusedPushKeepsNotification(t *testing.T) {
	f := haclienttest.New(t, false)
	f.Update(func(b *haclienttest.Behavior) {
		b.ServiceErrors["notify.old_phone"] = "not_found"
		b.Results["get_config"] = map[string]any{"state": "RUNNING"}
	})
	clock := NewClock(T0)
	c := DefaultConfig(t, nil)
	c.Sinks = []map[string]any{haEntry(t, f, "ha", "notify.old_phone", protocol.SeverityInfo)}
	var logs bytes.Buffer
	h := NewHarnessWith(t, c, clock, nil, func(o *engine.Options) { o.Logger = slog.New(slog.NewTextHandler(&logs, nil)) })
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk", Obs("var", protocol.SeverityCritical, "var full"))}, nil))
	h.Deliver()
	clock.Advance(time.Minute)
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk")}, nil))
	h.Deliver()

	got := haCalls(t, f)
	if len(got) != 3 || got[0] != strings.Fields(got[0])[0]+" "+strings.Fields(got[0])[1]+" [CRITICAL] var full" ||
		got[1] != "notify.old_phone [CRITICAL] var full" || got[2] != "persistent_notification.dismiss "+strings.Fields(got[0])[1] {
		t.Fatalf("calls: %q", got)
	}
	if l := logs.String(); !strings.Contains(l, "level=WARN") || !strings.Contains(l, "sink=home_assistant:ha") || !strings.Contains(l, "kind=not_found") {
		t.Fatalf("log: %s", l)
	}
}

// A notify service that keeps raising an error (home_assistant_error, as
// mobile_app does for a disconnected local-push device) neither hides the
// critical notification nor pauses the sink: a warn issue of the same
// scope is delivered in the same pass, and nothing is pushed again (PR
// #181 review 2 P2-1).
func TestHomeAssistantSinkFailingPushDoesNotPause(t *testing.T) {
	f := haclienttest.New(t, false)
	f.Update(func(b *haclienttest.Behavior) { b.ServiceErrors["notify.phone"] = "home_assistant_error" })
	clock := NewClock(T0)
	c := DefaultConfig(t, nil)
	c.Sinks = []map[string]any{haEntry(t, f, "ha", "notify.phone", protocol.SeverityInfo)}
	var logs bytes.Buffer
	h := NewHarnessWith(t, c, clock, nil, func(o *engine.Options) { o.Logger = slog.New(slog.NewTextHandler(&logs, nil)) })
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk",
		Obs("a-var", protocol.SeverityCritical, "var full"), Obs("b-tmp", protocol.SeverityWarn, "tmp busy"))}, nil))
	h.Deliver()
	if n := len(haCalls(t, f)); n != 3 { // both creates and the push, in this one pass
		t.Fatalf("first pass: %q", haCalls(t, f))
	}
	for range 3 { // later passes: nothing left to do, no retry
		clock.Advance(10 * time.Minute)
		h.Deliver()
	}

	got := haCalls(t, f)
	var creates, pushes, dismisses []string
	for _, c := range got {
		switch f := strings.Fields(c); f[0] {
		case "persistent_notification.create":
			creates = append(creates, strings.Join(f[2:], " "))
		case "notify.phone":
			pushes = append(pushes, c)
		case "persistent_notification.dismiss":
			dismisses = append(dismisses, c)
		}
	}
	slices.Sort(creates)
	if fmt.Sprint(creates) != "[[CRITICAL] var full [WARN] tmp busy]" || len(pushes) != 1 || len(dismisses) != 0 || len(got) != 3 {
		t.Fatalf("calls: %q", got)
	}
	if l := logs.String(); !strings.Contains(l, "level=WARN") || !strings.Contains(l, "kind=server_error") || strings.Contains(l, "delivery failed") {
		t.Fatalf("log: %s", l)
	}
}

// A route-tag change withdraws the occurrence: the notification is
// dismissed while the issue stays open, and nothing is pushed.
func TestHomeAssistantSinkWithdrawal(t *testing.T) {
	f := haclienttest.New(t, false)
	clock := NewClock(T0)
	c := DefaultConfig(t, nil)
	c.Sinks = []map[string]any{haEntry(t, f, "ha", "notify.x", protocol.SeverityInfo, "home")}
	h := NewHarness(t, c, clock, nil)
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk", Obs("var", protocol.SeverityCritical, "var full", "home"))}, nil))
	h.Deliver()
	clock.Advance(time.Minute)
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk", Obs("var", protocol.SeverityCritical, "var full", "ops"))}, nil))
	h.Deliver()
	clock.Advance(time.Minute)
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk")}, nil))
	h.Deliver()

	got := haCalls(t, f)
	if len(got) != 3 || !strings.HasPrefix(got[0], "persistent_notification.create ") || got[1] != "notify.x [CRITICAL] var full" ||
		!strings.HasPrefix(got[2], "persistent_notification.dismiss ") || strings.Fields(got[0])[1] != strings.Fields(got[2])[1] {
		t.Fatalf("calls: %q", got)
	}
}

// An occurrence that reached the threshold keeps its updates and resolve
// below it (sticky, like every kind).
func TestHomeAssistantSinkStickyBelowThreshold(t *testing.T) {
	f := haclienttest.New(t, false)
	clock := NewClock(T0)
	c := DefaultConfig(t, nil)
	c.Sinks = []map[string]any{haEntry(t, f, "ha", "", protocol.SeverityWarn)}
	h := NewHarness(t, c, clock, nil)
	step := func(obs ...protocol.Observation) {
		h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk", obs...)}, nil))
		h.Deliver()
		clock.Advance(time.Minute)
	}
	step(Obs("var", protocol.SeverityWarn, "var full"), Obs("tmp", protocol.SeverityInfo, "tmp busy"))
	step(Obs("var", protocol.SeverityInfo, "var almost full"), Obs("tmp", protocol.SeverityInfo, "tmp busy"))
	step()
	got := haCalls(t, f)
	if len(got) != 3 || !strings.HasSuffix(got[0], "[WARN] var full") || !strings.HasSuffix(got[1], "[INFO] var almost full") ||
		!strings.HasPrefix(got[2], "persistent_notification.dismiss ") {
		t.Fatalf("calls: %q", got)
	}
}

// A token rotation (and a new notify_service) keeps the delivery state; a
// changed URL under the same sink id is another Home Assistant: the old
// instance's notification is never touched again and the open issue is
// created afresh in the new one.
func TestHomeAssistantSinkTargetChange(t *testing.T) {
	a, b := haclienttest.New(t, false), haclienttest.New(t, false)
	clock := NewClock(T0)
	c := DefaultConfig(t, nil)
	c.Sinks = []map[string]any{haEntry(t, a, "ha", "", protocol.SeverityInfo)}
	start := func(h *Harness) {
		t.Helper()
		runCtx, stop := context.WithCancel(ctx)
		if err := h.Engine.Start(runCtx); err != nil {
			t.Fatal(err)
		}
		stop()
		h.Engine.Wait()
	}
	first := NewHarness(t, c, clock, nil)
	start(first)
	first.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk", Obs("var", protocol.SeverityWarn, "var full"))}, nil))
	first.Deliver()
	first.Store.Close()

	// Same URL, rotated token and a new notify_service: same target. The
	// resolve dismisses the notification created with the old token.
	const rotated = "eyJhbGciOiJIUzI1NiJ9.rotated-T0ken.c2ln"
	a.Update(func(b *haclienttest.Behavior) { b.Token = rotated })
	c.Sinks = []map[string]any{haEntryToken(t, a, rotated, "ha", "notify.x", protocol.SeverityInfo)}
	second := NewHarness(t, c, clock, nil)
	start(second)
	clock.Advance(time.Minute)
	second.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk")}, nil))
	second.Deliver()
	clock.Advance(time.Minute)
	second.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk", Obs("var", protocol.SeverityWarn, "var full"))}, nil))
	second.Deliver()
	second.Store.Close()
	if got := haCalls(t, a); len(got) != 3 || !strings.HasPrefix(got[1], "persistent_notification.dismiss "+strings.Fields(got[0])[1]) {
		t.Fatalf("instance A after a token rotation: %q", got)
	}

	c.Sinks = []map[string]any{haEntry(t, b, "ha", "", protocol.SeverityInfo)}
	clock.Advance(time.Minute)
	h := NewHarness(t, c, clock, nil)
	runCtx, stop := context.WithCancel(ctx)
	if err := h.Engine.Start(runCtx); err != nil {
		t.Fatal(err)
	}
	h.WaitDelivered("the open issue created in instance B", 1)
	stop()
	h.Engine.Wait()
	clock.Advance(time.Minute)
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk")}, nil))
	h.Deliver()

	if got := haCalls(t, a); len(got) != 3 {
		t.Fatalf("instance A touched after the target change: %q", got)
	}
	got := haCalls(t, b)
	if len(got) != 2 || !strings.HasPrefix(got[0], "persistent_notification.create ") || !strings.HasPrefix(got[1], "persistent_notification.dismiss ") {
		t.Fatalf("instance B: %q", got)
	}
}

// SendTest builds the sink and sends the fixed test notification and one
// push; a mistyped notify service fails as not_found, a starting Home
// Assistant as unreachable, and no error shows the token.
func TestSendTestHomeAssistant(t *testing.T) {
	f := haclienttest.New(t, true)
	c := DefaultConfig(t, nil)
	c.Sinks = []map[string]any{haEntry(t, f, "ha", "notify.mobile_app_pixel", protocol.SeverityInfo)}
	cfg := c.Parse(t)
	if err := engine.SendTest(ctx, cfg, "home_assistant:ha", engine.TestOptions{Timeout: 5 * time.Second}); err != nil {
		t.Fatal(err)
	}
	want := "[persistent_notification.create zeroaggro_test ZeroAggro test message notify.mobile_app_pixel ZeroAggro test message]"
	if got := fmt.Sprint(haCalls(t, f)); got != want {
		t.Fatalf("calls %s", got)
	}

	for _, tc := range []struct {
		state string
		kind  api.SinkErrorKind
	}{{"RUNNING", api.SinkNotFound}, {"STARTING", api.SinkUnreachable}} {
		f.Update(func(b *haclienttest.Behavior) {
			b.ServiceErrors["notify.mobile_app_pixel"] = "not_found"
			b.Results["get_config"] = map[string]any{"state": tc.state}
		})
		err := engine.SendTest(ctx, cfg, "home_assistant:ha", engine.TestOptions{Timeout: 5 * time.Second})
		if k := sink.ErrorKindOf(err); k != tc.kind {
			t.Fatalf("%s: kind %s (%v)", tc.state, k, err)
		}
		if strings.Contains(err.Error(), haclienttest.Token) || strings.Contains(err.Error(), "Failed:") {
			t.Fatalf("error leaks server text: %v", err)
		}
	}
}

// Issue #183, item 2: Home Assistant takes the create but its answer is
// lost, and the rollback's dismiss fails too, so the notification stays.
// If the issue resolves before the open is retried, the resolve must still
// dismiss that notification.
func TestHomeAssistantSinkFailedRollbackThenResolve(t *testing.T) {
	f := haclienttest.New(t, false)
	f.Update(func(b *haclienttest.Behavior) {
		b.LoseReply["persistent_notification.create"] = true
		b.ServiceErrors["persistent_notification.dismiss"] = "home_assistant_error"
	})
	clock := NewClock(T0)
	c := DefaultConfig(t, nil)
	c.Sinks = []map[string]any{haEntry(t, f, "ha", "", protocol.SeverityInfo)}
	h := NewHarness(t, c, clock, nil)
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk", Obs("var", protocol.SeverityWarn, "var full"))}, nil))
	h.Deliver()
	if got := f.Notifications(); len(got) != 1 {
		t.Fatalf("notifications after the failed open: %q, want the one that stayed", got)
	}

	f.Update(func(b *haclienttest.Behavior) {
		clear(b.LoseReply)
		clear(b.ServiceErrors)
	})
	// Still within the open's retry backoff: the resolve comes first.
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk")}, nil))
	clock.Advance(time.Minute)
	h.Deliver()
	if got := f.Notifications(); len(got) != 0 {
		t.Fatalf("notifications after the resolve: %q, want none (calls: %q)", got, haCalls(t, f))
	}
}

// haRestartHarness runs an engine whose loops deliver to f, with issues
// "var" (critical, pushed) and "tmp" standing there and the notifications
// watched. stop ends the engine.
func haRestartHarness(t *testing.T, f *haclienttest.Server) (h *Harness, stop func()) {
	t.Helper()
	clock := NewClock(T0)
	c := DefaultConfig(t, nil)
	c.Sinks = []map[string]any{haEntry(t, f, "ha", "notify.phone", protocol.SeverityInfo)}
	h = NewHarness(t, c, clock, nil)
	runCtx, cancel := context.WithCancel(ctx)
	if err := h.Engine.Start(runCtx); err != nil {
		t.Fatal(err)
	}
	stop = func() { cancel(); h.Engine.Wait() }
	t.Cleanup(stop)
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk",
		Obs("var", protocol.SeverityCritical, "var full"), Obs("tmp", protocol.SeverityWarn, "tmp busy"))}, nil))
	h.WaitDelivered("both notifications", 2)
	Eventually(t, "the subscription", func() bool { return f.Subscribers() == 1 })
	return h, stop
}

func countCalls(t *testing.T, f *haclienttest.Server, prefix string) int {
	t.Helper()
	n := 0
	for _, c := range haCalls(t, f) {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// Issue #183, item 1: a Home Assistant restart loses its notifications.
// The relay re-creates those of the open issues by itself, once each,
// under the same IDs and without a push; the resolve then dismisses them.
func TestHomeAssistantRestartRestoresNotifications(t *testing.T) {
	f := haclienttest.New(t, false)
	h, stop := haRestartHarness(t, f)
	before := f.Notifications()
	f.Notify("someone_elses")
	f.Restart()
	Eventually(t, "the notifications to come back", func() bool { return slices.Equal(f.Notifications(), before) })
	// The network failing changes nothing, and neither do more passes.
	f.DropConnections()
	Eventually(t, "the next subscription", func() bool { return f.Subscribers() == 1 })
	for range 3 {
		if err := h.Engine.RestoreLost(ctx); err != nil {
			t.Fatal(err)
		}
	}
	stop()
	if n, p := countCalls(t, f, "persistent_notification.create"), countCalls(t, f, "notify."); n != 4 || p != 1 {
		t.Fatalf("%d creates and %d pushes, want 4 and 1: %q", n, p, haCalls(t, f))
	}
	h.Clock.Advance(time.Minute)
	h.Ingest("nas-01", Batch(h.Clock.Now(), []protocol.Snapshot{Snap("nas/disk")}, nil))
	h.Deliver()
	if got := f.Notifications(); len(got) != 0 {
		t.Fatalf("notifications after the resolve: %q", got)
	}
}

// A restore that fails is retried after its backoff, and shows in the
// sink's status.
func TestHomeAssistantRestoreRetries(t *testing.T) {
	f := haclienttest.New(t, false)
	h, _ := haRestartHarness(t, f)
	before := f.Notifications()
	f.Update(func(b *haclienttest.Behavior) {
		b.ServiceErrors["persistent_notification.create"] = "home_assistant_error"
	})
	f.Restart()
	status := func() api.SinkStatus {
		sinks, err := h.Engine.Sinks(ctx, string(ProjectID))
		if err != nil || len(sinks) != 1 {
			t.Fatalf("sinks %+v %v", sinks, err)
		}
		return sinks[0].Status
	}
	Eventually(t, "the failure in the status", func() bool { e := status().LastError; return e != nil && e.Kind == api.SinkServerError })
	f.Update(func(b *haclienttest.Behavior) { clear(b.ServiceErrors) })
	h.Clock.Advance(engine.BackoffMax)
	Eventually(t, "the notifications to come back", func() bool {
		if err := h.Engine.RestoreLost(ctx); err != nil {
			t.Fatal(err)
		}
		return slices.Equal(f.Notifications(), before)
	})
	Eventually(t, "the success in the status", func() bool {
		st := status()
		return st.LastDeliveredAt != nil && st.LastDeliveredAt.After(st.LastError.At)
	})
}

// An issue that resolves while Home Assistant is down is not re-created.
func TestHomeAssistantResolvedDuringRestart(t *testing.T) {
	f := haclienttest.New(t, false)
	h, _ := haRestartHarness(t, f)
	f.Update(func(b *haclienttest.Behavior) { b.UpgradeStatus = 503 })
	f.Restart()
	h.Ingest("nas-01", Batch(h.Clock.Now(), []protocol.Snapshot{Snap("nas/disk", Obs("tmp", protocol.SeverityWarn, "tmp busy"))}, nil))
	f.Update(func(b *haclienttest.Behavior) { b.UpgradeStatus = 0 })
	h.Clock.Advance(engine.BackoffMax)
	Eventually(t, "the open issue's notification", func() bool { return len(f.Notifications()) == 1 })
	h.Deliver()
	h.WaitDelivered("the resolve", 1)
	if n := countCalls(t, f, "persistent_notification.create"); n != 3 || len(f.Notifications()) != 1 {
		t.Fatalf("%d creates, shown %q: %q", n, f.Notifications(), haCalls(t, f))
	}
}
