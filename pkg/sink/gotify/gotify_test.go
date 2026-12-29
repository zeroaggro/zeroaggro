package gotify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
	"github.com/zeroaggro/zeroaggro/pkg/sink/push"
	"github.com/zeroaggro/zeroaggro/pkg/sink/push/pushtest"
)

var ctx = context.Background()

const testToken = "AsecretAppTok3n"

func created(id int) pushtest.Reply {
	return pushtest.Reply{Body: fmt.Sprintf(`{"id":%d,"appid":1,"message":"m","title":"t","priority":5}`, id)}
}

func newSink(t *testing.T, srv *pushtest.Server) *Sink {
	t.Helper()
	s, err := New(Config{ServerURL: srv.URL + "/gotify", AppToken: testToken, Priorities: DefaultPriorities}, Options{Client: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func issue(sev protocol.Severity) protocol.Issue {
	return protocol.Issue{
		ID: "p:src:disk", ProjectID: "p", SourceID: "src", StableKey: "disk", Severity: sev,
		Title: "Disk / is 97% full", Detail: "3 GB left", Status: protocol.StatusOpen,
		FirstSeenAt: time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC),
	}
}

func resolved() protocol.Issue {
	is := issue(protocol.SeverityCritical)
	is.Status = protocol.StatusResolved
	return is
}

func checkPost(t *testing.T, r pushtest.Request) message {
	t.Helper()
	if r.Method != http.MethodPost || r.Path != "/gotify/message" || r.Query != "" {
		t.Errorf("request %s %s?%s", r.Method, r.Path, r.Query)
	}
	if r.Header.Get("X-Gotify-Key") != testToken || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("User-Agent") != UserAgent {
		t.Errorf("headers %v", r.Header)
	}
	var m message
	if err := json.Unmarshal(r.Body, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestLifecycle(t *testing.T) {
	srv := pushtest.New(t, created(1))
	srv.Queue(created(41), created(42), created(43))
	s := newSink(t, srv)

	id, err := s.Open(ctx, issue(protocol.SeverityWarn), false)
	if err != nil || id != "gotify:41" {
		t.Fatalf("Open = %q, %v", id, err)
	}
	if m := checkPost(t, srv.Requests()[0]); m != (message{Title: "[WARN] Disk / is 97% full", Message: "Source: src\n\n3 GB left", Priority: 5}) {
		t.Errorf("open %+v", m)
	}
	if got, err := s.Update(ctx, id, issue(protocol.SeverityWarn), false); err != nil || got != id {
		t.Fatalf("Update = %q, %v", got, err)
	}
	if got, err := s.Refresh(ctx, id, time.Now(), issue(protocol.SeverityWarn)); err != nil || got != id {
		t.Fatalf("Refresh = %q, %v", got, err)
	}
	if n := len(srv.Requests()); n != 1 {
		t.Fatalf("%d requests", n)
	}
	id2, err := s.Update(ctx, id, issue(protocol.SeverityCritical), true)
	if err != nil || id2 != "gotify:42" {
		t.Fatalf("escalation = %q, %v", id2, err)
	}
	if m := checkPost(t, srv.Requests()[1]); m.Priority != 8 || !strings.HasPrefix(m.Message, "Escalated to CRITICAL") {
		t.Errorf("escalation %+v", m)
	}
	// A withdrawal sends nothing; a real resolve posts a quiet notice.
	if err := s.Resolve(ctx, id2, issue(protocol.SeverityCritical)); err != nil {
		t.Fatal(err)
	}
	if n := len(srv.Requests()); n != 2 {
		t.Fatalf("withdrawal sent a request")
	}
	if err := s.Resolve(ctx, id2, resolved()); err != nil {
		t.Fatal(err)
	}
	if m := checkPost(t, srv.Requests()[2]); m.Priority != ResolvedPriority || m.Title != "Resolved: Disk / is 97% full" {
		t.Errorf("resolve %+v", m)
	}
}

func TestSendTest(t *testing.T) {
	srv := pushtest.New(t, created(7))
	if err := newSink(t, srv).SendTest(ctx); err != nil {
		t.Fatal(err)
	}
	if m := checkPost(t, srv.Requests()[0]); m.Priority != DefaultPriorities.Info || m.Title != "ZeroAggro test message" {
		t.Errorf("%+v", m)
	}
}

func TestStatusAndAnswerClassification(t *testing.T) {
	for _, tc := range []struct {
		reply     pushtest.Reply
		kind      api.SinkErrorKind
		permanent bool
	}{
		{pushtest.Reply{Status: 400, Body: `{"error":"Bad Request","errorCode":400,"errorDescription":"echo ` + testToken + `"}`}, api.SinkRejected, true},
		{pushtest.Reply{Status: 401, Body: `{"error":"Unauthorized","errorCode":401,"errorDescription":"you need to provide a valid access token"}`}, api.SinkAuthFailed, true},
		{pushtest.Reply{Status: 403}, api.SinkAuthFailed, true},
		{pushtest.Reply{Status: 404}, api.SinkNotFound, true},
		{pushtest.Reply{Status: 429}, api.SinkRateLimited, false},
		{pushtest.Reply{Status: 500}, api.SinkServerError, false},
		{pushtest.Reply{Status: 302, Header: map[string]string{"Location": "https://elsewhere.example/"}}, api.SinkRejected, true},
		{pushtest.Reply{Body: `not json`}, api.SinkServerError, false},
		{pushtest.Reply{Body: `{"id":0}`}, api.SinkServerError, false},
		{pushtest.Reply{Body: `{"id":-3}`}, api.SinkServerError, false},
	} {
		srv := pushtest.New(t, tc.reply)
		_, err := newSink(t, srv).Open(ctx, issue(protocol.SeverityInfo), false)
		if sink.ErrorKindOf(err) != tc.kind || sink.IsPermanent(err) != tc.permanent {
			t.Errorf("%+v: %v kind %s permanent %v", tc.reply, err, sink.ErrorKindOf(err), sink.IsPermanent(err))
		}
		checkNoLeak(t, err, srv.URL)
	}
}

func checkNoLeak(t *testing.T, err error, base string) {
	t.Helper()
	if err == nil {
		t.Fatal("no error")
	}
	for _, bad := range []string{testToken, base, "/gotify", "errorDescription", "Unauthorized", "access token", "elsewhere"} {
		if strings.Contains(err.Error(), bad) {
			t.Errorf("error %q contains %q", err, bad)
		}
	}
}

// Every failure path's error text is free of the token, the URL and
// response bodies.
func TestErrorsLeakNoSecrets(t *testing.T) {
	for _, code := range []int{301, 400, 401, 403, 404, 429, 500, 503} {
		srv := pushtest.New(t, pushtest.Reply{Status: code, Body: `{"errorDescription":"body-secret ` + testToken + `"}`})
		s := newSink(t, srv)
		_, err := s.Open(ctx, issue(protocol.SeverityWarn), false)
		checkNoLeak(t, err, srv.URL)
		_, err = s.Update(ctx, "gotify:5", issue(protocol.SeverityCritical), true)
		checkNoLeak(t, err, srv.URL)
		checkNoLeak(t, s.Resolve(ctx, "gotify:5", resolved()), srv.URL)
		checkNoLeak(t, s.SendTest(ctx), srv.URL)
	}
	dead := pushtest.New(t, created(1))
	s := newSink(t, dead)
	dead.Close()
	_, err := s.Open(ctx, issue(protocol.SeverityWarn), false)
	checkNoLeak(t, err, dead.URL)
}

func TestRetryAfter(t *testing.T) {
	srv := pushtest.New(t, pushtest.Reply{Status: 429, Header: map[string]string{"Retry-After": "9"}})
	_, err := newSink(t, srv).Open(ctx, issue(protocol.SeverityWarn), false)
	if d, ok := sink.RetryAfter(err); !ok || d != 9*time.Second {
		t.Fatalf("%v %v", d, ok)
	}
}

func TestInvalidMessageID(t *testing.T) {
	srv := pushtest.New(t, created(1))
	s := newSink(t, srv)
	for _, bad := range []sink.MessageID{"", "gotify:", "gotify:0", "gotify:-1", "gotify:007", "gotify:1a", "gotify:99999999999999999999", "ntfy:za", "12"} {
		if _, err := s.Update(ctx, bad, issue(protocol.SeverityWarn), true); !errors.Is(err, sink.ErrInvalidMessageID) {
			t.Errorf("Update(%q) = %v", bad, err)
		}
		if _, err := s.Refresh(ctx, bad, time.Now(), issue(protocol.SeverityWarn)); !errors.Is(err, sink.ErrInvalidMessageID) {
			t.Errorf("Refresh(%q) = %v", bad, err)
		}
		if err := s.Resolve(ctx, bad, resolved()); !errors.Is(err, sink.ErrInvalidMessageID) {
			t.Errorf("Resolve(%q) = %v", bad, err)
		}
	}
	if n := len(srv.Requests()); n != 0 {
		t.Errorf("%d requests", n)
	}
}

func TestConfigValidate(t *testing.T) {
	good := Config{ServerURL: "https://gotify.example.org", AppToken: "A1", Priorities: DefaultPriorities}
	if err := good.Validate(nil); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mod  func(*Config)
		want string
	}{
		{func(c *Config) { c.ServerURL = "http://gotify.example.org" }, "gotify: server_url must use https"},
		{func(c *Config) { c.ServerURL = "https://g.example/?token=" + testToken }, "gotify: server_url must not contain a query"},
		{func(c *Config) { c.AppToken = "" }, "gotify: app_token must be 1 to 256 printable ASCII characters without spaces"},
		{func(c *Config) { c.AppToken = testToken + "\n" }, "gotify: app_token must be 1 to 256 printable ASCII characters without spaces"},
		{func(c *Config) { c.Priorities.Warn = 11 }, "gotify: priorities.warn must be between 0 and 10"},
		{func(c *Config) { c.Priorities.Info = -1 }, "gotify: priorities.info must be between 0 and 10"},
	} {
		c := good
		tc.mod(&c)
		if err := c.Validate(nil); err == nil || err.Error() != tc.want {
			t.Errorf("got %v, want %q", err, tc.want)
		}
	}
	edge := good
	edge.Priorities.Info, edge.Priorities.Critical = 0, 10
	if err := edge.Validate(nil); err != nil {
		t.Error(err)
	}
	if _, err := New(good, Options{}); err == nil {
		t.Error("nil client accepted")
	}
}

// echo answers like real Gotify: the whole created message, JSON-escaped
// by Go (so "<" becomes \u003c, as gin does).
func echo(id int) pushtest.Reply {
	return pushtest.Reply{Echo: func(b []byte) string {
		var m message
		_ = json.Unmarshal(b, &m)
		out, _ := json.Marshal(struct {
			ID       int    `json:"id"`
			AppID    int    `json:"appid"`
			Message  string `json:"message"`
			Title    string `json:"title"`
			Priority int    `json:"priority"`
			Date     string `json:"date"`
		}{id, 1, m.Message, m.Title, m.Priority, "2026-12-13T10:00:00Z"})
		return string(out)
	}}
}

// A message whose echo is far over 4 KiB is still a success with its ID.
func TestLongMessageEcho(t *testing.T) {
	srv := pushtest.New(t, echo(77))
	is := issue(protocol.SeverityWarn)
	is.Detail = strings.Repeat("<é>", 1500)
	id, err := newSink(t, srv).Open(ctx, is, false)
	if err != nil || id != "gotify:77" {
		t.Fatalf("Open = %q, %v", id, err)
	}
	if n := len(srv.Requests()); n != 1 {
		t.Errorf("%d requests", n)
	}
}

// Resolve notices and the test message need no ID: a 2xx without one is
// still a success. Open and escalation keep requiring it.
func TestNoticesNeedNoID(t *testing.T) {
	for _, body := range []string{"", "{}", `{"id":0}`, "not json"} {
		srv := pushtest.New(t, pushtest.Reply{Body: body})
		s := newSink(t, srv)
		if err := s.Resolve(ctx, "gotify:5", resolved()); err != nil {
			t.Errorf("Resolve on %q: %v", body, err)
		}
		if err := s.SendTest(ctx); err != nil {
			t.Errorf("SendTest on %q: %v", body, err)
		}
		if _, err := s.Open(ctx, issue(protocol.SeverityWarn), false); sink.ErrorKindOf(err) != api.SinkServerError {
			t.Errorf("Open on %q: %v", body, err)
		}
		if _, err := s.Update(ctx, "gotify:5", issue(protocol.SeverityCritical), true); sink.ErrorKindOf(err) != api.SinkServerError {
			t.Errorf("escalation on %q: %v", body, err)
		}
	}
}

// The resolved notice is never louder than the sink's info priority.
func TestResolvedPriorityCappedByInfo(t *testing.T) {
	for info, want := range map[int]int{0: 0, 1: 1, 2: 2, 7: ResolvedPriority} {
		srv := pushtest.New(t, created(1))
		s, err := New(Config{ServerURL: srv.URL + "/gotify", AppToken: testToken, Priorities: push.Priorities{Info: info, Warn: 5, Critical: 8}}, Options{Client: srv.Client()})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Resolve(ctx, "gotify:5", resolved()); err != nil {
			t.Fatal(err)
		}
		if m := checkPost(t, srv.Requests()[0]); m.Priority != want {
			t.Errorf("info %d: priority %d, want %d", info, m.Priority, want)
		}
	}
}

func TestPrintingRedactsSecrets(t *testing.T) {
	srv := pushtest.New(t, created(1))
	cfg := Config{ServerURL: srv.URL, AppToken: testToken, Priorities: DefaultPriorities}
	s := newSink(t, srv)
	for _, out := range []string{
		fmt.Sprintf("%v %+v %#v %s", cfg, cfg, cfg, cfg),
		fmt.Sprintf("%v %+v %#v %s", &cfg, &cfg, &cfg, &cfg),
		fmt.Sprintf("%v %+v %#v %s", s, s, s, s),
		fmt.Sprintf("%v", []any{cfg, s}),
	} {
		if strings.Contains(out, testToken) {
			t.Errorf("printed secret: %s", out)
		}
		if !strings.Contains(out, "gotify") {
			t.Errorf("unhelpful: %s", out)
		}
	}
}
