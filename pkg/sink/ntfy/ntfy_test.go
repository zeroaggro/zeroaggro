package ntfy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/reconciler"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
	"github.com/zeroaggro/zeroaggro/pkg/sink/push"
	"github.com/zeroaggro/zeroaggro/pkg/sink/push/pushtest"
)

var ctx = context.Background()

const (
	testToken = "tk_secrettoken0123456789abcdef"
	testTopic = "za-alerts_1"
)

func newSink(t *testing.T, srv *pushtest.Server, mod ...func(*Config)) *Sink {
	t.Helper()
	cfg := Config{ServerURL: srv.URL + "/ntfy/", Topic: testTopic, Token: testToken, Priorities: DefaultPriorities}
	for _, m := range mod {
		m(&cfg)
	}
	s, err := New(cfg, Options{Client: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func issue(sev protocol.Severity) protocol.Issue {
	return protocol.Issue{
		ID: "p:src:disk", ProjectID: "p", SourceID: "src", StableKey: "disk", Severity: sev,
		Title: "Disk / is 97% full", Detail: "3 GB left", Status: protocol.StatusOpen,
		FirstSeenAt: time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC), LastSeenAt: time.Date(2026, 12, 13, 9, 5, 0, 0, time.UTC),
	}
}

func resolved() protocol.Issue {
	is := issue(protocol.SeverityWarn)
	is.Status = protocol.StatusResolved
	return is
}

func decode(t *testing.T, r pushtest.Request) message {
	t.Helper()
	var m message
	if err := json.Unmarshal(r.Body, &m); err != nil {
		t.Fatalf("body %q: %v", r.Body, err)
	}
	return m
}

func checkPublish(t *testing.T, r pushtest.Request) message {
	t.Helper()
	if r.Method != http.MethodPost || r.Path != "/ntfy/" {
		t.Errorf("request %s %s", r.Method, r.Path)
	}
	if got := r.Header.Get("Authorization"); got != "Bearer "+testToken {
		t.Errorf("Authorization %q", got)
	}
	if r.Header.Get("Content-Type") != "application/json" || r.Header.Get("User-Agent") != UserAgent {
		t.Errorf("headers %v", r.Header)
	}
	if strings.Contains(r.Query, testToken) {
		t.Error("token in the query")
	}
	return decode(t, r)
}

var idRE = regexp.MustCompile(`^ntfy:za[a-z2-7]{22}$`)

func TestLifecycle(t *testing.T) {
	srv := pushtest.New(t, pushtest.Reply{Body: `{"id":"x"}`})
	s := newSink(t, srv)

	id, err := s.Open(ctx, issue(protocol.SeverityWarn), false)
	if err != nil || !idRE.MatchString(string(id)) {
		t.Fatalf("Open = %q, %v", id, err)
	}
	seq := strings.TrimPrefix(string(id), "ntfy:")
	m := checkPublish(t, srv.Requests()[0])
	want := message{Topic: testTopic, Title: "[WARN] Disk / is 97% full", Message: "Source: src\n\n3 GB left", Priority: 4, Tags: []string{"warning"}, SequenceID: seq}
	if fmt.Sprint(m) != fmt.Sprint(want) {
		t.Errorf("open body\n got %+v\nwant %+v", m, want)
	}

	// A non-escalating update and a refresh send nothing.
	if got, err := s.Update(ctx, id, issue(protocol.SeverityWarn), false); err != nil || got != id {
		t.Fatalf("Update = %q, %v", got, err)
	}
	if got, err := s.Refresh(ctx, id, time.Now(), issue(protocol.SeverityWarn)); err != nil || got != id {
		t.Fatalf("Refresh = %q, %v", got, err)
	}
	if n := len(srv.Requests()); n != 1 {
		t.Fatalf("%d requests", n)
	}

	// An escalation republishes under the same sequence ID.
	if got, err := s.Update(ctx, id, issue(protocol.SeverityCritical), true); err != nil || got != id {
		t.Fatalf("Update = %q, %v", got, err)
	}
	m = checkPublish(t, srv.Requests()[1])
	if m.SequenceID != seq || m.Priority != 5 || m.Title != "[CRITICAL] Disk / is 97% full" ||
		!strings.HasPrefix(m.Message, "Escalated to CRITICAL") || m.Tags[0] != "rotating_light" {
		t.Errorf("escalation %+v", m)
	}

	// A real resolve deletes the notification.
	if err := s.Resolve(ctx, id, resolved()); err != nil {
		t.Fatal(err)
	}
	r := srv.Requests()[2]
	if r.Method != http.MethodDelete || r.Path != "/ntfy/"+testTopic+"/"+seq || r.Header.Get("Authorization") != "Bearer "+testToken || len(r.Body) != 0 {
		t.Errorf("resolve %s %s %q", r.Method, r.Path, r.Body)
	}
	if n := len(srv.Requests()); n != 3 {
		t.Errorf("%d requests", n)
	}
}

func TestOpenIgnoresNotifyAndUsesPriorities(t *testing.T) {
	srv := pushtest.New(t, pushtest.Reply{})
	s := newSink(t, srv, func(c *Config) { c.Priorities.Info = 1; c.Token = "" })
	for _, notify := range []bool{false, true} {
		if _, err := s.Open(ctx, issue(protocol.SeverityInfo), notify); err != nil {
			t.Fatal(err)
		}
	}
	reqs := srv.Requests()
	for _, r := range reqs {
		if m := decode(t, r); m.Priority != 1 || m.Tags[0] != "information_source" {
			t.Errorf("%+v", m)
		}
		if r.Header.Get("Authorization") != "" {
			t.Error("Authorization without a token")
		}
	}
	if decode(t, reqs[0]).SequenceID == decode(t, reqs[1]).SequenceID {
		t.Error("two Opens share a sequence ID")
	}
}

func TestWithdrawalDeletes(t *testing.T) {
	srv := pushtest.New(t, pushtest.Reply{})
	s := newSink(t, srv)
	id := sink.MessageID("ntfy:za" + strings.Repeat("a", 22))
	if err := s.Resolve(ctx, id, issue(protocol.SeverityWarn)); err != nil {
		t.Fatal(err)
	}
	if reqs := srv.Requests(); len(reqs) != 1 || reqs[0].Method != http.MethodDelete {
		t.Fatalf("%+v", reqs)
	}
}

// A server without sequence-ID delete: a real resolve falls back to a
// "Resolved" notice, a withdrawal does nothing.
func TestOldServerFallback(t *testing.T) {
	id := sink.MessageID("ntfy:za" + strings.Repeat("b", 22))
	for _, code := range []int{404, 405, 400} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			srv := pushtest.New(t, pushtest.Reply{})
			s := newSink(t, srv)
			srv.Queue(pushtest.Reply{Status: code, Body: `{"code":40401,"error":"not found"}`})
			if err := s.Resolve(ctx, id, resolved()); err != nil {
				t.Fatal(err)
			}
			reqs := srv.Requests()
			if len(reqs) != 2 {
				t.Fatalf("%d requests", len(reqs))
			}
			m := checkPublish(t, reqs[1])
			if m.SequenceID != "za"+strings.Repeat("b", 22) || m.Priority != ResolvedPriority ||
				m.Title != "Resolved: Disk / is 97% full" || m.Tags[0] != "white_check_mark" {
				t.Errorf("%+v", m)
			}

			srv.Reset()
			srv.Queue(pushtest.Reply{Status: code})
			if err := s.Resolve(ctx, id, issue(protocol.SeverityWarn)); err != nil {
				t.Fatal(err)
			}
			if n := len(srv.Requests()); n != 1 {
				t.Errorf("withdrawal sent %d requests", n)
			}
		})
	}
}

func TestResolveErrors(t *testing.T) {
	id := sink.MessageID("ntfy:za" + strings.Repeat("c", 22))
	for _, tc := range []struct {
		code int
		kind api.SinkErrorKind
	}{{401, api.SinkAuthFailed}, {403, api.SinkAuthFailed}, {500, api.SinkServerError}, {429, api.SinkRateLimited}} {
		srv := pushtest.New(t, pushtest.Reply{Status: tc.code})
		s := newSink(t, srv)
		err := s.Resolve(ctx, id, resolved())
		if sink.ErrorKindOf(err) != tc.kind {
			t.Errorf("%d: %v (%s)", tc.code, err, sink.ErrorKindOf(err))
		}
		if n := len(srv.Requests()); n != 1 {
			t.Errorf("%d: %d requests", tc.code, n)
		}
	}
	// The fallback's own failure is returned.
	srv := pushtest.New(t, pushtest.Reply{Status: 503})
	srv.Queue(pushtest.Reply{Status: 405})
	if err := newSink(t, srv).Resolve(ctx, id, resolved()); sink.ErrorKindOf(err) != api.SinkServerError {
		t.Errorf("fallback error %v", err)
	}
}

func TestSendTest(t *testing.T) {
	srv := pushtest.New(t, pushtest.Reply{})
	s := newSink(t, srv, func(c *Config) { c.Priorities.Info = 2 })
	if err := s.SendTest(ctx); err != nil {
		t.Fatal(err)
	}
	m := checkPublish(t, srv.Requests()[0])
	if m.SequenceID != "" || m.Priority != 2 || m.Title != "ZeroAggro test message" {
		t.Errorf("%+v", m)
	}
}

func TestInvalidMessageID(t *testing.T) {
	srv := pushtest.New(t, pushtest.Reply{})
	s := newSink(t, srv)
	for _, bad := range []sink.MessageID{"", "ntfy:", "ntfy:za", "ntfy:zb" + sink.MessageID(strings.Repeat("a", 22)),
		"ntfy:za" + sink.MessageID(strings.Repeat("A", 22)), "ntfy:za" + sink.MessageID(strings.Repeat("a", 23)),
		"gotify:12", "ntfy:za" + sink.MessageID(strings.Repeat("1", 22))} {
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

func TestDeliverContract(t *testing.T) {
	srv := pushtest.New(t, pushtest.Reply{})
	s := newSink(t, srv)
	id, err := sink.Deliver(ctx, s, reconciler.Event{Kind: reconciler.EventOpen, Issue: issue(protocol.SeverityWarn), Notify: true}, "")
	if err != nil || !idRE.MatchString(string(id)) {
		t.Fatalf("%q %v", id, err)
	}
	got, err := sink.Deliver(ctx, s, reconciler.Event{Kind: reconciler.EventResolve, Issue: resolved()}, id)
	if err != nil || got != "" {
		t.Fatalf("%q %v", got, err)
	}
}

// Every failure path's error text is free of the token, the topic and
// the server URL and of response bodies.
func TestErrorsLeakNoSecrets(t *testing.T) {
	srv := pushtest.New(t, pushtest.Reply{})
	s := newSink(t, srv)
	id := sink.MessageID("ntfy:za" + strings.Repeat("d", 22))
	var errs []error
	for _, code := range []int{301, 400, 401, 403, 404, 429, 500} {
		srv.Queue(pushtest.Reply{Status: code, Body: "body-secret " + testToken, Header: map[string]string{"Location": srv.URL + "/stolen"}})
		_, err := s.Open(ctx, issue(protocol.SeverityWarn), false)
		errs = append(errs, err)
		srv.Queue(pushtest.Reply{Status: code, Body: "body-secret"}, pushtest.Reply{Status: 500, Body: "body-secret"})
		errs = append(errs, s.Resolve(ctx, id, resolved()))
		srv.Queue(pushtest.Reply{Status: code, Body: "body-secret"})
		errs = append(errs, s.SendTest(ctx))
	}
	// Transport failure: a closed server.
	dead := pushtest.New(t, pushtest.Reply{})
	ds := newSink(t, dead)
	dead.Close()
	_, err := ds.Open(ctx, issue(protocol.SeverityWarn), false)
	errs = append(errs, err)
	for _, err := range errs {
		if err == nil {
			t.Fatal("no error")
		}
		for _, bad := range []string{testToken, testTopic, "body-secret", srv.URL, dead.URL, "/ntfy/", "stolen"} {
			if strings.Contains(err.Error(), bad) {
				t.Errorf("error %q contains %q", err, bad)
			}
		}
	}
}

func TestRedirectRefused(t *testing.T) {
	target := pushtest.New(t, pushtest.Reply{})
	srv := pushtest.New(t, pushtest.Reply{Status: http.StatusTemporaryRedirect, Header: map[string]string{"Location": target.URL + "/"}})
	_, err := newSink(t, srv).Open(ctx, issue(protocol.SeverityWarn), false)
	if !sink.IsPermanent(err) || sink.ErrorKindOf(err) != api.SinkRejected || len(target.Requests()) != 0 {
		t.Fatalf("%v, target got %d", err, len(target.Requests()))
	}
}

func TestRetryAfter(t *testing.T) {
	srv := pushtest.New(t, pushtest.Reply{Status: 429, Header: map[string]string{"Retry-After": "42"}})
	_, err := newSink(t, srv).Open(ctx, issue(protocol.SeverityWarn), false)
	if d, ok := sink.RetryAfter(err); !ok || d != 42*time.Second || !sink.IsRateLimited(err) {
		t.Fatalf("%v %v %v", err, d, ok)
	}
}

func TestConfigValidate(t *testing.T) {
	good := Config{ServerURL: "https://ntfy.sh", Topic: "a", Priorities: DefaultPriorities}
	if err := good.Validate(nil); err != nil {
		t.Fatal(err)
	}
	lan := func(h string) bool { return h == "nas.lan" }
	for _, tc := range []struct {
		mod  func(*Config)
		want string
	}{
		{func(c *Config) { c.ServerURL = "" }, "ntfy: server_url is required"},
		{func(c *Config) { c.ServerURL = "http://ntfy.sh" }, "ntfy: server_url must use https"},
		{func(c *Config) { c.ServerURL = "https://ntfy.sh/?auth=" + testToken }, "ntfy: server_url must not contain a query"},
		{func(c *Config) { c.Topic = "" }, "ntfy: topic must be 1 to 64 of A-Z, a-z, 0-9, _ and -"},
		{func(c *Config) { c.Topic = strings.Repeat("a", 65) }, "ntfy: topic must be 1 to 64 of A-Z, a-z, 0-9, _ and -"},
		{func(c *Config) { c.Topic = "a/b" }, "ntfy: topic must be 1 to 64 of A-Z, a-z, 0-9, _ and -"},
		{func(c *Config) { c.Token = "tk_ " + testToken }, "ntfy: token must be at most 256 printable ASCII characters without spaces"},
		{func(c *Config) { c.Token = strings.Repeat("x", 257) }, "ntfy: token must be at most 256 printable ASCII characters without spaces"},
		{func(c *Config) { c.Priorities.Info = 0 }, "ntfy: priorities.info must be between 1 and 5"},
		{func(c *Config) { c.Priorities.Critical = 6 }, "ntfy: priorities.critical must be between 1 and 5"},
		{func(c *Config) { c.Priorities = push.Priorities{} }, "ntfy: priorities.info must be between 1 and 5"},
	} {
		c := good
		tc.mod(&c)
		err := c.Validate(lan)
		if err == nil || err.Error() != tc.want {
			t.Errorf("got %v, want %q", err, tc.want)
		}
		if err != nil && strings.Contains(err.Error(), testToken) {
			t.Errorf("error leaks the token: %v", err)
		}
	}
	plain := good
	plain.ServerURL = "http://nas.lan:8080/ntfy"
	if err := plain.Validate(lan); err != nil {
		t.Errorf("allowed plain http: %v", err)
	}
	if _, err := New(good, Options{}); err == nil {
		t.Error("nil client accepted")
	}
	if _, err := New(Config{}, Options{Client: &http.Client{}}); err == nil {
		t.Error("empty config accepted")
	}
}

// ntfy answers with the published message; a long one is still a success.
func TestLongMessageEcho(t *testing.T) {
	srv := pushtest.New(t, pushtest.Reply{Echo: func(b []byte) string {
		var m message
		_ = json.Unmarshal(b, &m)
		out, _ := json.Marshal(struct {
			ID, Event, Topic, Message, Title string
		}{"abc", "message", m.Topic, m.Message, m.Title})
		return string(out)
	}})
	is := issue(protocol.SeverityWarn)
	is.Detail = strings.Repeat("<é>", 1500)
	if _, err := newSink(t, srv).Open(ctx, is, false); err != nil {
		t.Fatal(err)
	}
}

// The old server's resolved notice is never louder than the info priority.
func TestResolvedPriorityCappedByInfo(t *testing.T) {
	id := sink.MessageID("ntfy:za" + strings.Repeat("e", 22))
	for info, want := range map[int]int{1: 1, 2: 2, 3: ResolvedPriority, 5: ResolvedPriority} {
		srv := pushtest.New(t, pushtest.Reply{})
		srv.Queue(pushtest.Reply{Status: 405})
		s := newSink(t, srv, func(c *Config) { c.Priorities.Info = info })
		if err := s.Resolve(ctx, id, resolved()); err != nil {
			t.Fatal(err)
		}
		if m := checkPublish(t, srv.Requests()[1]); m.Priority != want {
			t.Errorf("info %d: priority %d, want %d", info, m.Priority, want)
		}
	}
}

func TestPrintingRedactsSecrets(t *testing.T) {
	srv := pushtest.New(t, pushtest.Reply{})
	cfg := Config{ServerURL: srv.URL, Topic: testTopic, Token: testToken, Priorities: DefaultPriorities}
	s := newSink(t, srv)
	for _, out := range []string{
		fmt.Sprintf("%v %+v %#v %s", cfg, cfg, cfg, cfg),
		fmt.Sprintf("%v %+v %#v %s", &cfg, &cfg, &cfg, &cfg),
		fmt.Sprintf("%v %+v %#v %s", s, s, s, s),
		fmt.Sprintf("%v", []any{cfg, s}),
	} {
		for _, bad := range []string{testToken, testTopic} {
			if strings.Contains(out, bad) {
				t.Errorf("printed %q: %s", bad, out)
			}
		}
		if !strings.Contains(out, "ntfy") {
			t.Errorf("unhelpful: %s", out)
		}
	}
}
