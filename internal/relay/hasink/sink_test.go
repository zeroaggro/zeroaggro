package hasink_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector/collectortest"
	"github.com/zeroaggro/zeroaggro/internal/relay/haclient"
	"github.com/zeroaggro/zeroaggro/internal/relay/haclient/haclienttest"
	"github.com/zeroaggro/zeroaggro/internal/relay/hasink"
	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/reconciler"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
	"github.com/zeroaggro/zeroaggro/pkg/sink/push"
)

var ctx = context.Background()

const token = haclienttest.Token

// serverTexts are texts the fake sends (error messages, bodies) that must
// never reach an error or a printed value.
var serverTexts = []string{token, "Failed:", "upstream says", "Invalid access token"}

func conn(t *testing.T, f *haclienttest.Server) *haclient.Settings {
	t.Helper()
	s, err := f.Config().Compile(collectortest.Secret(token))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func newSink(t *testing.T, f *haclienttest.Server, notify string) *hasink.Sink {
	t.Helper()
	return newSinkLog(t, f, notify, &bytes.Buffer{})
}

// newSinkLog is newSink with its log in logs (text handler).
func newSinkLog(t *testing.T, f *haclienttest.Server, notify string, logs *bytes.Buffer) *hasink.Sink {
	t.Helper()
	s, err := hasink.New(hasink.Options{
		ID: "ha", Conn: conn(t, f), NotifyService: notify, Timeout: 5 * time.Second,
		Logger: slog.New(slog.NewTextHandler(logs, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// live returns the notification IDs the fake would still show: created
// and not dismissed since, in call order.
func live(t *testing.T, f *haclienttest.Server) []string {
	t.Helper()
	var out []string
	for _, c := range calls(t, f) {
		id := c.Data["notification_id"]
		switch c.Service {
		case "persistent_notification.create":
			if !slices.Contains(out, id) {
				out = append(out, id)
			}
		case "persistent_notification.dismiss":
			out = slices.DeleteFunc(out, func(x string) bool { return x == id })
		}
	}
	return out
}

// okResult is call_service's successful result, for handlers.
var okResult = haclienttest.Response{Result: map[string]any{"context": map[string]any{"id": "01JTEST", "parent_id": nil, "user_id": nil}, "response": nil}}

func issue(sev protocol.Severity) protocol.Issue {
	return protocol.Issue{
		ID: "p:src:disk", ProjectID: "p", SourceID: "src", StableKey: "disk", Severity: sev,
		Title: "Disk / is 97% full", Detail: "3 GB left", Status: protocol.StatusOpen, RouteTags: []string{"home"},
		FirstSeenAt: time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC), LastSeenAt: time.Date(2026, 12, 13, 9, 5, 0, 0, time.UTC),
	}
}

func resolved() protocol.Issue {
	is := issue(protocol.SeverityWarn)
	is.Status = protocol.StatusResolved
	return is
}

// call is a call_service command, decoded.
type call struct {
	Service string
	Data    map[string]string
}

func calls(t *testing.T, f *haclienttest.Server) []call {
	t.Helper()
	var out []call
	for _, c := range f.ServiceCalls() {
		var d map[string]string
		if err := json.Unmarshal(c.ServiceData, &d); err != nil {
			t.Fatalf("service data %s: %v", c.ServiceData, err)
		}
		out = append(out, call{Service: c.Domain + "." + c.Service, Data: d})
	}
	return out
}

func services(cs []call) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Service)
	}
	return out
}

var idRE = regexp.MustCompile(`^zeroaggro_[a-z2-7]{22}$`)

func TestOpenQuiet(t *testing.T) {
	for _, tc := range []struct {
		name   string
		sev    protocol.Severity
		notify bool
	}{
		{"warn loud", protocol.SeverityWarn, true},
		{"info loud", protocol.SeverityInfo, true},
		{"critical silent", protocol.SeverityCritical, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := haclienttest.New(t, true)
			s := newSink(t, f, "notify.mobile_app_pixel")
			msg, err := s.Open(ctx, issue(tc.sev), tc.notify)
			if err != nil {
				t.Fatal(err)
			}
			id, ok := strings.CutPrefix(string(msg), "ha:")
			if !ok || !idRE.MatchString(id) {
				t.Fatalf("msg = %q", msg)
			}
			cs := calls(t, f)
			if len(cs) != 1 || cs[0].Service != "persistent_notification.create" {
				t.Fatalf("calls = %v", services(cs))
			}
			d := cs[0].Data
			if d["notification_id"] != id || !strings.HasPrefix(d["title"], "["+strings.ToUpper(string(tc.sev))+"] Disk") ||
				!strings.Contains(d["message"], "Source: src") || len(d) != 3 {
				t.Fatalf("data = %v", d)
			}
		})
	}
}

func TestOpenLoudCritical(t *testing.T) {
	f := haclienttest.New(t, true)
	s := newSink(t, f, "notify.mobile_app_pixel")
	msg, err := s.Open(ctx, issue(protocol.SeverityCritical), true)
	if err != nil {
		t.Fatal(err)
	}
	cs := calls(t, f)
	if got := services(cs); fmt.Sprint(got) != "[persistent_notification.create notify.mobile_app_pixel]" {
		t.Fatalf("calls = %v", got)
	}
	if cs[0].Data["notification_id"] != strings.TrimPrefix(string(msg), "ha:") {
		t.Fatalf("create %v", cs[0].Data)
	}
	if d := cs[1].Data; len(d) != 2 || d["title"] != "[CRITICAL] Disk / is 97% full" || !strings.Contains(d["message"], "3 GB left") {
		t.Fatalf("notify data = %v", d)
	}
	// One connection: auth once, ids 1 and 2.
	if cmds := f.Commands(); len(cmds) != 2 || cmds[1].ID != 2 {
		t.Fatalf("commands = %+v", cmds)
	}
}

func TestOpenWithoutNotifyService(t *testing.T) {
	f := haclienttest.New(t, false)
	s := newSink(t, f, "")
	if _, err := s.Open(ctx, issue(protocol.SeverityCritical), true); err != nil {
		t.Fatal(err)
	}
	if got := services(calls(t, f)); fmt.Sprint(got) != "[persistent_notification.create]" {
		t.Fatalf("calls = %v", got)
	}
}

// TestNotificationIDs: the ID is a pinned function of the sink and the
// occurrence, never holds the raw key, and changes with any of its parts.
func TestNotificationIDs(t *testing.T) {
	f := haclienttest.New(t, false)
	open := func(s *hasink.Sink, is protocol.Issue) string {
		t.Helper()
		msg, err := s.Open(ctx, is, false)
		if err != nil {
			t.Fatal(err)
		}
		id, ok := strings.CutPrefix(string(msg), "ha:")
		if !ok || !idRE.MatchString(id) {
			t.Fatalf("msg = %q", msg)
		}
		return id
	}
	s := newSink(t, f, "")
	base := open(s, issue(protocol.SeverityWarn))
	if want := "zeroaggro_dpofclo4b5g3f7yi5taygu"; base != want {
		t.Fatalf("ID = %s, want %s (pinned: a change orphans live notifications)", base, want)
	}
	// The same occurrence keeps its ID, whatever its state.
	later := issue(protocol.SeverityCritical)
	later.Title, later.LastSeenAt = "other", later.LastSeenAt.Add(time.Hour)
	if id := open(s, later); id != base {
		t.Fatalf("same occurrence: %s != %s", id, base)
	}
	// first_seen_at counts in UTC.
	local := issue(protocol.SeverityWarn)
	local.FirstSeenAt = local.FirstSeenAt.In(time.FixedZone("CET", 3600))
	if id := open(s, local); id != base {
		t.Fatalf("time zone changed the ID: %s", id)
	}
	other := newSink(t, f, "")
	o2, err := hasink.New(hasink.Options{ID: "ha2", Conn: conn(t, f)})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{"base": base}
	for name, tc := range map[string]struct {
		s  *hasink.Sink
		is func(*protocol.Issue)
	}{
		"next occurrence": {other, func(is *protocol.Issue) { is.FirstSeenAt = is.FirstSeenAt.Add(time.Nanosecond) }},
		"stable key":      {other, func(is *protocol.Issue) { is.StableKey = "disk2" }},
		"source":          {other, func(is *protocol.Issue) { is.SourceID = "src2" }},
		"project":         {other, func(is *protocol.Issue) { is.ProjectID = "p2" }},
		"sink":            {o2, func(*protocol.Issue) {}},
	} {
		is := issue(protocol.SeverityWarn)
		tc.is(&is)
		id := open(tc.s, is)
		for prev, v := range seen {
			if v == id {
				t.Fatalf("%s: same ID as %s", name, prev)
			}
		}
		seen[name] = id
	}
	for _, c := range calls(t, f) {
		if strings.Contains(c.Data["notification_id"], "disk") || strings.Contains(c.Data["notification_id"], "src") {
			t.Fatalf("raw key in %s", c.Data["notification_id"])
		}
	}
}

// TestOpenPushRefusedKeepsNotification (PR #181 reviews 1 P2-1, 2 P2-1):
// once the create succeeded, any push error Home Assistant answered keeps
// the notification (the primary message): one push attempt, no dismiss,
// success, and a WARN with the sink ID, op and kind only.
func TestOpenPushRefusedKeepsNotification(t *testing.T) {
	for _, tc := range []struct {
		code  string
		state string
		kind  api.SinkErrorKind
	}{
		{"service_validation_error", "RUNNING", api.SinkRejected},
		{"invalid_format", "RUNNING", api.SinkRejected},
		{"not_found", "RUNNING", api.SinkNotFound},
		{"not_found", "STARTING", api.SinkNotFound}, // answered too: not retried
		{"unauthorized", "RUNNING", api.SinkAuthFailed},
		{"home_assistant_error", "RUNNING", api.SinkServerError},
		{"unknown_error", "RUNNING", api.SinkServerError},
		{"timeout", "RUNNING", api.SinkTimeout},
		{"some_new_code", "RUNNING", api.SinkRejected},
		{"Garbled Code", "RUNNING", api.SinkServerError}, // haclient: code "invalid"
	} {
		t.Run(tc.code+" "+tc.state, func(t *testing.T) {
			f := haclienttest.New(t, true)
			f.Update(func(b *haclienttest.Behavior) {
				b.ServiceErrors["notify.mobile_app_pixel"] = tc.code
				b.Results["get_config"] = map[string]any{"state": tc.state}
			})
			var logs bytes.Buffer
			s := newSinkLog(t, f, "notify.mobile_app_pixel", &logs)
			msg, err := s.Open(ctx, issue(protocol.SeverityCritical), true)
			if err != nil || msg == "" {
				t.Fatalf("Open = %q, %v", msg, err)
			}
			if got := services(calls(t, f)); fmt.Sprint(got) != "[persistent_notification.create notify.mobile_app_pixel]" {
				t.Fatalf("calls = %v (want one push attempt, no dismiss)", got)
			}
			if got := live(t, f); len(got) != 1 || "ha:"+got[0] != string(msg) {
				t.Fatalf("live = %v, msg %s", got, msg)
			}
			l := logs.String()
			if !strings.Contains(l, "level=WARN") || !strings.Contains(l, "sink=ha") || !strings.Contains(l, "kind="+string(tc.kind)) || !strings.Contains(l, "op=open") {
				t.Fatalf("log = %s", l)
			}
			for _, bad := range append(serverTexts, "mobile_app_pixel", "Disk") {
				if strings.Contains(l, bad) {
					t.Fatalf("log leaks %q: %s", bad, l)
				}
			}
		})
	}
}

// TestOpenPushTransportFailureRollsBack: a push that nobody answered (the
// connection dropped, a reply that is not a result) fails the Open, and
// its notification is dismissed first.
func TestOpenPushTransportFailureRollsBack(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind api.SinkErrorKind
		resp haclienttest.Response
	}{
		{"drop", api.SinkUnreachable, haclienttest.Response{Drop: true}},
		{"not a result", api.SinkServerError, haclienttest.Response{Raw: `{"id":%d,"type":"event"}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := haclienttest.New(t, true)
			f.Update(func(b *haclienttest.Behavior) {
				b.Handlers["call_service"] = func(c haclienttest.Command) haclienttest.Response {
					if c.Domain == "notify" {
						return tc.resp
					}
					return okResult
				}
			})
			var logs bytes.Buffer
			s := newSinkLog(t, f, "notify.mobile_app_pixel", &logs)
			msg, err := s.Open(ctx, issue(protocol.SeverityCritical), true)
			if err == nil || msg != "" || sink.IsPermanent(err) {
				t.Fatalf("Open = %q, %v", msg, err)
			}
			checkErr(t, err, tc.kind)
			cs := calls(t, f)
			if n := len(cs); n != 3 || cs[2].Service != "persistent_notification.dismiss" || cs[2].Data["notification_id"] != cs[0].Data["notification_id"] {
				t.Fatalf("calls = %+v", cs)
			}
			if got := live(t, f); len(got) != 0 {
				t.Fatalf("live = %v", got)
			}
		})
	}
}

// TestOpenRollbackDetachedFromCancel (PR #181 review 2 P3-3): the Open's
// ctx is cancelled (an engine shutdown) while the push is in flight; the
// rollback still reaches Home Assistant.
func TestOpenRollbackDetachedFromCancel(t *testing.T) {
	f := haclienttest.New(t, true)
	f.Update(func(b *haclienttest.Behavior) {
		b.Handlers["call_service"] = func(c haclienttest.Command) haclienttest.Response {
			if c.Domain == "notify" {
				time.Sleep(700 * time.Millisecond)
			}
			return okResult
		}
	})
	s := newSink(t, f, "notify.mobile_app_pixel")
	c, cancel := context.WithCancel(ctx)
	defer cancel()
	time.AfterFunc(150*time.Millisecond, cancel)
	if _, err := s.Open(c, issue(protocol.SeverityCritical), true); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if got := services(calls(t, f)); fmt.Sprint(got) != "[persistent_notification.create notify.mobile_app_pixel persistent_notification.dismiss]" {
		t.Fatalf("calls = %v", got)
	}
	if got := live(t, f); len(got) != 0 {
		t.Fatalf("live = %v", got)
	}
}

// TestOpenRefusedCreateNoRollback: a create Home Assistant answered with
// an error created nothing, so there is nothing to dismiss.
func TestOpenRefusedCreateNoRollback(t *testing.T) {
	for _, code := range []string{"invalid_format", "home_assistant_error", "unauthorized"} {
		t.Run(code, func(t *testing.T) {
			f := haclienttest.New(t, false)
			f.Update(func(b *haclienttest.Behavior) { b.ServiceErrors["persistent_notification.create"] = code })
			if _, err := newSink(t, f, "notify.x").Open(ctx, issue(protocol.SeverityCritical), true); err == nil {
				t.Fatal("err = nil")
			}
			if got := services(calls(t, f)); fmt.Sprint(got) != "[persistent_notification.create]" {
				t.Fatalf("calls = %v", got)
			}
		})
	}
}

// TestOpenRetryAfterLostPush (PR #181 review 1 P1-1): the push stalls
// past the call's deadline or the connection drops after the create. The
// rollback still reaches Home Assistant (fresh context, new connection),
// a retried Open uses the same ID, and at most one notification is live.
func TestOpenRetryAfterLostPush(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind api.SinkErrorKind
		fail func(haclienttest.Command) haclienttest.Response
	}{
		{"stall", api.SinkTimeout, func(haclienttest.Command) haclienttest.Response {
			time.Sleep(700 * time.Millisecond)
			return okResult
		}},
		{"drop", api.SinkUnreachable, func(haclienttest.Command) haclienttest.Response {
			return haclienttest.Response{Drop: true}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := haclienttest.New(t, true)
			var failing atomic.Bool
			failing.Store(true)
			f.Update(func(b *haclienttest.Behavior) {
				b.Handlers["call_service"] = func(c haclienttest.Command) haclienttest.Response {
					if c.Domain == "notify" && failing.Load() {
						return tc.fail(c)
					}
					return okResult
				}
			})
			s, err := hasink.New(hasink.Options{ID: "ha", Conn: conn(t, f), NotifyService: "notify.mobile_app_pixel", Timeout: 300 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			is := issue(protocol.SeverityCritical)
			_, err = s.Open(ctx, is, true)
			checkErr(t, err, tc.kind)
			if got := services(calls(t, f)); fmt.Sprint(got) != "[persistent_notification.create notify.mobile_app_pixel persistent_notification.dismiss]" {
				t.Fatalf("calls = %v", got)
			}
			if got := live(t, f); len(got) != 0 {
				t.Fatalf("live after the failed open = %v", got)
			}
			// The engine retries; a second failure would leave nothing
			// either, and the retry that works shows one notification.
			if _, err := s.Open(ctx, is, true); err == nil {
				t.Fatal("second attempt: err = nil")
			}
			failing.Store(false)
			msg, err := s.Open(ctx, is, true)
			if err != nil {
				t.Fatal(err)
			}
			cs := calls(t, f)
			for _, c := range cs {
				if c.Service == "persistent_notification.create" && "ha:"+c.Data["notification_id"] != string(msg) {
					t.Fatalf("attempts used other IDs: %+v", cs)
				}
			}
			if got := live(t, f); len(got) != 1 || "ha:"+got[0] != string(msg) {
				t.Fatalf("live = %v, msg %s", got, msg)
			}
		})
	}
}

func TestUpdate(t *testing.T) {
	const msg = sink.MessageID("ha:zeroaggro_abcdefghijklmnopqrstuv")
	for _, tc := range []struct {
		name   string
		sev    protocol.Severity
		notify bool
		want   string
	}{
		{"silent", protocol.SeverityCritical, false, "[persistent_notification.create]"},
		{"escalation to warn", protocol.SeverityWarn, true, "[persistent_notification.create]"},
		{"escalation to critical", protocol.SeverityCritical, true, "[persistent_notification.create notify.mobile_app_pixel]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := haclienttest.New(t, true)
			s := newSink(t, f, "notify.mobile_app_pixel")
			got, err := s.Update(ctx, msg, issue(tc.sev), tc.notify)
			if err != nil || got != msg {
				t.Fatalf("Update = %q, %v", got, err)
			}
			cs := calls(t, f)
			if fmt.Sprint(services(cs)) != tc.want {
				t.Fatalf("calls = %v", services(cs))
			}
			if cs[0].Data["notification_id"] != "zeroaggro_abcdefghijklmnopqrstuv" {
				t.Fatalf("create %v", cs[0].Data)
			}
			escalated := strings.Contains(cs[0].Data["message"], "Escalated to")
			if escalated != tc.notify {
				t.Fatalf("message %q", cs[0].Data["message"])
			}
		})
	}
}

func TestUpdatePushRefusedKeepsNotification(t *testing.T) {
	for code, kind := range map[string]api.SinkErrorKind{"not_found": api.SinkNotFound, "home_assistant_error": api.SinkServerError} {
		t.Run(code, func(t *testing.T) {
			f := haclienttest.New(t, false)
			f.Update(func(b *haclienttest.Behavior) {
				b.ServiceErrors["notify.x"] = code
				b.Results["get_config"] = map[string]any{"state": "RUNNING"}
			})
			var logs bytes.Buffer
			s := newSinkLog(t, f, "notify.x", &logs)
			const msg = sink.MessageID("ha:zeroaggro_abcdefghijklmnopqrstuv")
			got, err := s.Update(ctx, msg, issue(protocol.SeverityCritical), true)
			if err != nil || got != msg {
				t.Fatalf("Update = %q, %v", got, err)
			}
			if got := services(calls(t, f)); fmt.Sprint(got) != "[persistent_notification.create notify.x]" {
				t.Fatalf("calls = %v", got)
			}
			if l := logs.String(); !strings.Contains(l, "level=WARN") || !strings.Contains(l, "op=update") || !strings.Contains(l, "kind="+string(kind)) {
				t.Fatalf("log = %s", l)
			}
		})
	}
}

func TestUpdatePushTransportFailure(t *testing.T) {
	f := haclienttest.New(t, false)
	f.Update(func(b *haclienttest.Behavior) {
		b.Handlers["call_service"] = func(c haclienttest.Command) haclienttest.Response {
			if c.Domain == "notify" {
				return haclienttest.Response{Drop: true}
			}
			return okResult
		}
	})
	s := newSink(t, f, "notify.x")
	_, err := s.Update(ctx, "ha:zeroaggro_abcdefghijklmnopqrstuv", issue(protocol.SeverityCritical), true)
	if sink.ErrorKindOf(err) != api.SinkUnreachable || !sink.IsUnavailable(err) {
		t.Fatalf("err = %v", err)
	}
	// The stored message stays: an update does not dismiss it.
	if got := services(calls(t, f)); fmt.Sprint(got) != "[persistent_notification.create notify.x]" {
		t.Fatalf("calls = %v", got)
	}
}

func TestResolveAndWithdrawal(t *testing.T) {
	for name, is := range map[string]protocol.Issue{"resolve": resolved(), "withdrawal": issue(protocol.SeverityCritical)} {
		t.Run(name, func(t *testing.T) {
			f := haclienttest.New(t, true)
			s := newSink(t, f, "notify.mobile_app_pixel")
			if err := s.Resolve(ctx, "ha:zeroaggro_abcdefghijklmnopqrstuv", is); err != nil {
				t.Fatal(err)
			}
			cs := calls(t, f)
			if len(cs) != 1 || cs[0].Service != "persistent_notification.dismiss" ||
				len(cs[0].Data) != 1 || cs[0].Data["notification_id"] != "zeroaggro_abcdefghijklmnopqrstuv" {
				t.Fatalf("calls = %+v", cs)
			}
		})
	}
}

func TestRefreshNoOp(t *testing.T) {
	f := haclienttest.New(t, false)
	s := newSink(t, f, "notify.x")
	const msg = sink.MessageID("ha:zeroaggro_abcdefghijklmnopqrstuv")
	got, err := s.Refresh(ctx, msg, time.Now().Add(-72*time.Hour), issue(protocol.SeverityCritical))
	if err != nil || got != msg {
		t.Fatalf("Refresh = %q, %v", got, err)
	}
	if n := len(f.Commands()); n != 0 {
		t.Fatalf("%d commands", n)
	}
}

func TestInvalidMessageID(t *testing.T) {
	f := haclienttest.New(t, false)
	s := newSink(t, f, "notify.x")
	for _, msg := range []sink.MessageID{
		"", "ha:", "zeroaggro_abcdefghijklmnopqrstuv", "ha:zeroaggro_abcdefghijklmnopqrstu",
		"ha:zeroaggro_abcdefghijklmnopqrstuvw", "ha:zeroaggro_ABCDEFGHIJKLMNOPQRSTUV", "ha:zeroaggro_abcdefghijklmnopqrstu1",
		"ha:zeroaggro_test", "HA:zeroaggro_abcdefghijklmnopqrstuv", "ntfy:zaabcdefghijklmnopqrstuv",
		"ha:other_abcdefghijklmnopqrstuvwxy", "ha:zeroaggro_abcdefghijklmnopqrst\"}",
	} {
		_, uerr := s.Update(ctx, msg, issue(protocol.SeverityCritical), true)
		_, ferr := s.Refresh(ctx, msg, time.Now(), issue(protocol.SeverityWarn))
		rerr := s.Resolve(ctx, msg, resolved())
		for _, err := range []error{uerr, ferr, rerr} {
			if !errors.Is(err, sink.ErrInvalidMessageID) {
				t.Fatalf("%q: err = %v", msg, err)
			}
		}
	}
	if n := len(f.Commands()); n != 0 {
		t.Fatalf("%d commands for invalid IDs", n)
	}
}

func TestSendTest(t *testing.T) {
	t.Run("with notify", func(t *testing.T) {
		f := haclienttest.New(t, true)
		s := newSink(t, f, "notify.mobile_app_pixel")
		if err := s.SendTest(ctx); err != nil {
			t.Fatal(err)
		}
		cs := calls(t, f)
		if fmt.Sprint(services(cs)) != "[persistent_notification.create notify.mobile_app_pixel]" {
			t.Fatalf("calls = %v", services(cs))
		}
		if cs[0].Data["notification_id"] != hasink.TestNotificationID || cs[0].Data["title"] != "ZeroAggro test message" {
			t.Fatalf("create %v", cs[0].Data)
		}
		if cs[1].Data["title"] != "ZeroAggro test message" || cs[1].Data["message"] == "" {
			t.Fatalf("notify %v", cs[1].Data)
		}
	})
	t.Run("without notify", func(t *testing.T) {
		f := haclienttest.New(t, false)
		if err := newSink(t, f, "").SendTest(ctx); err != nil {
			t.Fatal(err)
		}
		if got := services(calls(t, f)); fmt.Sprint(got) != "[persistent_notification.create]" {
			t.Fatalf("calls = %v", got)
		}
	})
	t.Run("mistyped service fails", func(t *testing.T) {
		f := haclienttest.New(t, false)
		f.Update(func(b *haclienttest.Behavior) { b.ServiceErrors["notify.mobile_app_pixle"] = "not_found" })
		err := newSink(t, f, "notify.mobile_app_pixle").SendTest(ctx)
		if k := sink.ErrorKindOf(err); k != api.SinkNotFound || !sink.IsPermanent(err) {
			t.Fatalf("kind %s, err %v", k, err)
		}
	})
}

// Home Assistant answers an unknown service with not_found
// (service_not_found is only a translation key, kept as an alias).
func TestServiceNotFoundWhileStarting(t *testing.T) {
	for _, tc := range []struct {
		name  string
		code  string
		state any
		kind  api.SinkErrorKind
	}{
		{"running", "not_found", map[string]any{"state": "RUNNING"}, api.SinkNotFound},
		{"starting", "not_found", map[string]any{"state": "STARTING"}, api.SinkUnreachable},
		{"not_running", "not_found", map[string]any{"state": "NOT_RUNNING"}, api.SinkUnreachable},
		{"recovery mode", "not_found", map[string]any{"state": "RUNNING", "recovery_mode": true}, api.SinkUnreachable},
		{"alias running", "service_not_found", map[string]any{"state": "RUNNING"}, api.SinkNotFound},
		{"alias starting", "service_not_found", map[string]any{"state": "STARTING"}, api.SinkUnreachable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := haclienttest.New(t, false)
			f.Update(func(b *haclienttest.Behavior) {
				b.ServiceErrors["notify.x"] = tc.code
				b.Results["get_config"] = tc.state
			})
			// SendTest returns push errors as they are (Open and Update
			// keep the notification on a permanent one).
			err := newSink(t, f, "notify.x").SendTest(ctx)
			if k := sink.ErrorKindOf(err); k != tc.kind {
				t.Fatalf("kind %s, want %s (%v)", k, tc.kind, err)
			}
			if sink.IsPermanent(err) == (tc.kind == api.SinkUnreachable) {
				t.Fatalf("permanent = %v", sink.IsPermanent(err))
			}
			if got := f.Types(); fmt.Sprint(got) != "[call_service call_service get_config]" {
				t.Fatalf("commands = %v", got)
			}
		})
	}
}

func TestErrorKinds(t *testing.T) {
	for _, tc := range []struct {
		name        string
		setup       func(b *haclienttest.Behavior)
		kind        api.SinkErrorKind
		permanent   bool
		rateLimited bool
	}{
		{"auth_invalid", func(b *haclienttest.Behavior) { b.Token = "other"; b.EchoToken = true }, api.SinkAuthFailed, true, false},
		{"upgrade 401", func(b *haclienttest.Behavior) { b.UpgradeStatus = 401 }, api.SinkAuthFailed, true, false},
		{"unauthorized", func(b *haclienttest.Behavior) { b.ServiceErrors["persistent_notification.create"] = "unauthorized" }, api.SinkAuthFailed, true, false},
		{"upgrade 429", func(b *haclienttest.Behavior) { b.UpgradeStatus = 429 }, api.SinkRateLimited, false, true},
		{"upgrade 404", func(b *haclienttest.Behavior) { b.UpgradeStatus = 404 }, api.SinkNotFound, true, false},
		{"upgrade 503", func(b *haclienttest.Behavior) { b.UpgradeStatus = 503 }, api.SinkServerError, false, false},
		{"upgrade 302", func(b *haclienttest.Behavior) { b.UpgradeStatus = 302 }, api.SinkRejected, true, false},
		{"upgrade 400", func(b *haclienttest.Behavior) { b.UpgradeStatus = 400 }, api.SinkRejected, true, false},
		{"home_assistant_error", func(b *haclienttest.Behavior) {
			b.ServiceErrors["persistent_notification.create"] = "home_assistant_error"
		}, api.SinkServerError, false, false},
		{"unknown_error", func(b *haclienttest.Behavior) { b.ServiceErrors["persistent_notification.create"] = "unknown_error" }, api.SinkServerError, false, false},
		{"invalid_format", func(b *haclienttest.Behavior) { b.ServiceErrors["persistent_notification.create"] = "invalid_format" }, api.SinkRejected, true, false},
		{"timeout code", func(b *haclienttest.Behavior) { b.ServiceErrors["persistent_notification.create"] = "timeout" }, api.SinkTimeout, false, false},
		{"other code", func(b *haclienttest.Behavior) { b.ServiceErrors["persistent_notification.create"] = "unknown_command" }, api.SinkRejected, true, false},
		{"garbled code", func(b *haclienttest.Behavior) { b.ServiceErrors["persistent_notification.create"] = "Odd " + token }, api.SinkServerError, false, false},
		{"junk reply", func(b *haclienttest.Behavior) { b.Reply["call_service"] = `{"id":%d,"type":"` + token + `"}` }, api.SinkServerError, false, false},
		{"dropped", func(b *haclienttest.Behavior) { b.Drop = "call_service" }, api.SinkUnreachable, false, false},
		{"stall", func(b *haclienttest.Behavior) { b.Stall = true }, api.SinkTimeout, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := haclienttest.New(t, false)
			f.Update(tc.setup)
			s, err := hasink.New(hasink.Options{ID: "ha", Conn: conn(t, f), Timeout: 500 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.Open(ctx, issue(protocol.SeverityWarn), false)
			checkErr(t, err, tc.kind)
			if sink.IsPermanent(err) != tc.permanent || sink.IsUnavailable(err) == tc.permanent || sink.IsRateLimited(err) != tc.rateLimited {
				t.Fatalf("permanent %v unavailable %v rate limited %v", sink.IsPermanent(err), sink.IsUnavailable(err), sink.IsRateLimited(err))
			}
			var he *hasink.Error
			if !errors.As(err, &he) || he.Op != "open" {
				t.Fatalf("err = %#v", err)
			}
		})
	}
}

func TestTLSAndUnreachable(t *testing.T) {
	f := haclienttest.New(t, true)
	cfg := f.Config()
	cfg.CAFile = "" // the system roots do not know the test CA
	c, err := cfg.Compile(collectortest.Secret(token))
	if err != nil {
		t.Fatal(err)
	}
	s, _ := hasink.New(hasink.Options{ID: "ha", Conn: c})
	err = s.SendTest(ctx)
	checkErr(t, err, api.SinkTLSError)
	if !sink.IsPermanent(err) {
		t.Fatal("TLS failure not permanent")
	}

	gone := haclienttest.New(t, false)
	c2 := conn(t, gone)
	s2, _ := hasink.New(hasink.Options{ID: "ha", Conn: c2})
	gone.Update(func(b *haclienttest.Behavior) { b.Drop = "call_service" })
	checkErr(t, s2.Resolve(ctx, "ha:zeroaggro_abcdefghijklmnopqrstuv", resolved()), api.SinkUnreachable)
}

func TestCancelledNotUnavailable(t *testing.T) {
	f := haclienttest.New(t, false)
	f.Update(func(b *haclienttest.Behavior) { b.Stall = true })
	s := newSink(t, f, "")
	c, cancel := context.WithCancel(ctx)
	time.AfterFunc(100*time.Millisecond, cancel)
	err := s.SendTest(c)
	if err == nil || sink.IsUnavailable(err) || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestTimeoutBoundsCall(t *testing.T) {
	f := haclienttest.New(t, false)
	f.Update(func(b *haclienttest.Behavior) { b.Stall = true })
	s, _ := hasink.New(hasink.Options{ID: "ha", Conn: conn(t, f), Timeout: 200 * time.Millisecond})
	start := time.Now()
	checkErr(t, s.SendTest(ctx), api.SinkTimeout)
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("took %s", d)
	}
}

func TestDeliverFlow(t *testing.T) {
	// The generic sink.Deliver over the real sink: open, silent update,
	// escalation, resolve.
	f := haclienttest.New(t, false)
	s := newSink(t, f, "notify.x")
	is := issue(protocol.SeverityWarn)
	id, err := sink.Deliver(ctx, s, reconciler.Event{Kind: reconciler.EventOpen, Issue: is, Notify: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	if id, err = sink.Deliver(ctx, s, reconciler.Event{Kind: reconciler.EventUpdate, Issue: is}, id); err != nil {
		t.Fatal(err)
	}
	is.Severity = protocol.SeverityCritical
	if id, err = sink.Deliver(ctx, s, reconciler.Event{Kind: reconciler.EventUpdate, Issue: is, Notify: true}, id); err != nil {
		t.Fatal(err)
	}
	r := is
	r.Status = protocol.StatusResolved
	if id, err = sink.Deliver(ctx, s, reconciler.Event{Kind: reconciler.EventResolve, Issue: r}, id); err != nil || id != "" {
		t.Fatalf("resolve = %q, %v", id, err)
	}
	want := "[persistent_notification.create persistent_notification.create persistent_notification.create notify.x persistent_notification.dismiss]"
	if got := services(calls(t, f)); fmt.Sprint(got) != want {
		t.Fatalf("calls = %v", got)
	}
}

func TestValidateNotifyService(t *testing.T) {
	for _, ok := range []string{"", "notify.mobile_app_pixel_8", "notify.a", "notify." + strings.Repeat("a", 64)} {
		if err := hasink.ValidateNotifyService(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"notify", "notify.", "mobile_app_pixel", "light.turn_on", "notify.Mobile", "notify.a-b", "notify.a.b",
		"notify." + strings.Repeat("a", 65), "notify.persistent_notification", " notify.a", "notify.a\n",
		"persistent_notification.create", "shell_command.x",
	} {
		if err := hasink.ValidateNotifyService(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
		if _, err := hasink.New(hasink.Options{ID: "ha", Conn: &haclient.Settings{}, NotifyService: bad}); err == nil {
			t.Errorf("New accepted %q", bad)
		}
	}
	if _, err := hasink.New(hasink.Options{}); err == nil {
		t.Error("New without a connection")
	}
	if _, err := hasink.New(hasink.Options{Conn: &haclient.Settings{}}); err == nil {
		t.Error("New without a sink ID")
	}
}

// TestNoLeak: neither errors nor printed sinks hold the token or Home
// Assistant's message texts.
func TestNoLeak(t *testing.T) {
	f := haclienttest.New(t, false)
	s := newSink(t, f, "notify.x")
	var logs bytes.Buffer
	outputs := []string{fmt.Sprint(s), fmt.Sprintf("%v %+v %#v %s", s, s, s, s), fmt.Sprintf("%+v", *s)}
	var buf bytes.Buffer
	slog.New(slog.NewTextHandler(&buf, nil)).Info("sink", "sink", s)
	outputs = append(outputs, buf.String())
	for _, setup := range []func(b *haclienttest.Behavior){
		func(b *haclienttest.Behavior) { b.Token = "other"; b.EchoToken = true },
		func(b *haclienttest.Behavior) { b.UpgradeStatus = 503 },
		func(b *haclienttest.Behavior) {
			b.ServiceErrors["persistent_notification.create"] = "home_assistant_error"
		},
		func(b *haclienttest.Behavior) {
			b.Handlers["call_service"] = func(haclienttest.Command) haclienttest.Response {
				return haclienttest.Response{Raw: `{"id":%d,"type":"result","success":false,"error":{"code":"x","message":"Failed: ` + token + `"}}`}
			}
		},
	} {
		g := haclienttest.New(t, false)
		g.Update(setup)
		_, err := newSinkLog(t, g, "notify.x", &logs).Open(ctx, issue(protocol.SeverityCritical), true)
		if err == nil {
			t.Fatal("err = nil")
		}
		outputs = append(outputs, err.Error(), fmt.Sprintf("%v %+v %#v", err, err, err))
	}
	// A refused push only logs; the rollback's failure only logs.
	g := haclienttest.New(t, false)
	g.Update(func(b *haclienttest.Behavior) {
		b.Handlers["call_service"] = func(c haclienttest.Command) haclienttest.Response {
			if c.Domain == "notify" {
				return haclienttest.Response{Raw: `{"id":%d,"type":"result","success":false,"error":{"code":"service_validation_error","message":"Failed: ` + token + `"}}`}
			}
			return okResult
		}
	})
	if _, err := newSinkLog(t, g, "notify.x", &logs).Open(ctx, issue(protocol.SeverityCritical), true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "kind=rejected") {
		t.Fatalf("logs = %s", logs.String())
	}
	outputs = append(outputs, logs.String())
	for _, out := range outputs {
		for _, bad := range serverTexts {
			if strings.Contains(out, bad) {
				t.Fatalf("leaks %q: %s", bad, out)
			}
		}
	}
	if want := "hasink.Sink{http://127.0.0.1"; !strings.HasPrefix(fmt.Sprint(s), want) || !strings.Contains(fmt.Sprint(s), "notify:notify.x") {
		t.Fatalf("String = %s", s)
	}
}

func checkErr(t *testing.T, err error, kind api.SinkErrorKind) {
	t.Helper()
	if k := sink.ErrorKindOf(err); k != kind {
		t.Fatalf("kind %s, want %s (err %v)", k, kind, err)
	}
	for _, out := range []string{err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err)} {
		for _, bad := range serverTexts {
			if strings.Contains(out, bad) {
				t.Fatalf("error leaks %q: %s", bad, out)
			}
		}
	}
}

// TestTextIsNotATemplate: issue text reaches Home Assistant with every
// Jinja delimiter broken (the notify services render title and message as
// templates), reads the same once the breaks are removed, and still fits
// the limits after the breaks.
func TestTextIsNotATemplate(t *testing.T) {
	delims := []string{"{{", "{%", "{#"}
	inert := func(t *testing.T, where, s string) {
		t.Helper()
		for _, d := range delims {
			if strings.Contains(s, d) {
				t.Fatalf("%s holds %q: %q", where, d, s)
			}
		}
	}

	f := haclienttest.New(t, true)
	s := newSink(t, f, "notify.mobile_app_pixel")
	is := issue(protocol.SeverityCritical)
	is.Title = "Mail: {{ states('lock.front') }} {%raw%} {#c#} {{{"
	is.Detail = "body {{ now() }}"
	if _, err := s.Open(ctx, is, true); err != nil {
		t.Fatal(err)
	}
	cs := calls(t, f)
	if got := services(cs); fmt.Sprint(got) != "[persistent_notification.create notify.mobile_app_pixel]" {
		t.Fatalf("calls = %v", got)
	}
	for _, c := range cs {
		for _, k := range []string{"title", "message"} {
			inert(t, c.Service+" "+k, c.Data[k])
		}
		if got := strings.ReplaceAll(c.Data["title"], "\u200b", ""); got != "[CRITICAL] "+is.Title {
			t.Fatalf("%s title without breaks = %q", c.Service, got)
		}
		if !strings.Contains(strings.ReplaceAll(c.Data["message"], "\u200b", ""), is.Detail) {
			t.Fatalf("%s message = %q", c.Service, c.Data["message"])
		}
	}

	// A title of braces only doubles in length when broken; the push still
	// fits PushLimits and the cut forms no delimiter.
	f = haclienttest.New(t, true)
	s = newSink(t, f, "notify.mobile_app_pixel")
	is.Title = strings.Repeat("{", 300)
	is.Detail = strings.Repeat("{%", 600)
	if _, err := s.Open(ctx, is, true); err != nil {
		t.Fatal(err)
	}
	for i, lim := range []push.Limits{hasink.Limits, hasink.PushLimits} {
		d := calls(t, f)[i].Data
		inert(t, "title", d["title"])
		inert(t, "message", d["message"])
		if n := utf8.RuneCountInString(d["title"]); n > lim.TitleRunes {
			t.Fatalf("title has %d runes, limit %d", n, lim.TitleRunes)
		}
		if lim.MessageRunes > 0 && utf8.RuneCountInString(d["message"]) > lim.MessageRunes {
			t.Fatalf("message has %d runes, limit %d", utf8.RuneCountInString(d["message"]), lim.MessageRunes)
		}
		if len(d["message"]) > lim.MessageBytes {
			t.Fatalf("message has %d bytes, limit %d", len(d["message"]), lim.MessageBytes)
		}
	}
}
