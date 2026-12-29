package pushover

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

const (
	testUser  = "uQiRzpo4DXghDmr9QzzfQu27cmVRsG"
	testToken = "azGDORePK8gMaC0QOYAMyEEuzJnyUi"
	testReq   = "5042853c-402d-4a18-abcb-168734a801de"
	testRcpt  = "rLqVuqTRh62UzxtmqiaLzQmVcPgiCy"
)

func ok() pushtest.Reply { return pushtest.Reply{Body: `{"status":1,"request":"` + testReq + `"}`} }

func okReceipt() pushtest.Reply {
	return pushtest.Reply{Body: `{"status":1,"request":"` + testReq + `","receipt":"` + testRcpt + `"}`}
}

func newSink(t *testing.T, srv *pushtest.Server, mod ...func(*Config)) *Sink {
	t.Helper()
	cfg := Config{UserKey: testUser, APIToken: testToken, Priorities: DefaultPriorities}
	for _, m := range mod {
		m(&cfg)
	}
	s, err := New(cfg, Options{Client: srv.Client(), BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func emergency(c *Config) { c.Emergency = &Emergency{RetrySec: 60, ExpireSec: 3600} }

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

func checkMessage(t *testing.T, r pushtest.Request) message {
	t.Helper()
	if r.Method != http.MethodPost || r.Path != "/1/messages.json" || r.Query != "" {
		t.Errorf("request %s %s?%s", r.Method, r.Path, r.Query)
	}
	if r.Header.Get("Content-Type") != "application/json" || r.Header.Get("User-Agent") != UserAgent {
		t.Errorf("headers %v", r.Header)
	}
	var m message
	if err := json.Unmarshal(r.Body, &m); err != nil {
		t.Fatal(err)
	}
	if m.Token != testToken || m.User != testUser {
		t.Errorf("credentials %q %q", m.Token, m.User)
	}
	return m
}

func checkCancel(t *testing.T, r pushtest.Request) {
	t.Helper()
	if r.Method != http.MethodPost || r.Path != "/1/receipts/"+testRcpt+"/cancel.json" || r.Query != "" ||
		r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || string(r.Body) != "token="+testToken {
		t.Errorf("cancel %s %s?%s %q %s", r.Method, r.Path, r.Query, r.Header.Get("Content-Type"), r.Body)
	}
}

func TestLifecycle(t *testing.T) {
	srv := pushtest.New(t, ok())
	s := newSink(t, srv, func(c *Config) { c.Device = "phone_1" })

	id, err := s.Open(ctx, issue(protocol.SeverityWarn), true)
	if err != nil || id != "pushover:m:"+testReq {
		t.Fatalf("Open = %q, %v", id, err)
	}
	want := message{Token: testToken, User: testUser, Title: "[WARN] Disk / is 97% full", Message: "Source: src\n\n3 GB left", Priority: 0, Device: "phone_1"}
	if m := checkMessage(t, srv.Requests()[0]); m != want {
		t.Errorf("open\n got %+v\nwant %+v", m, want)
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
	// Without Emergency, critical uses Priorities.Critical.
	if _, err := s.Update(ctx, id, issue(protocol.SeverityCritical), true); err != nil {
		t.Fatal(err)
	}
	if m := checkMessage(t, srv.Requests()[1]); m.Priority != 1 || m.Retry != 0 || !strings.HasPrefix(m.Message, "Escalated to CRITICAL") {
		t.Errorf("escalation %+v", m)
	}
	// A withdrawal of a plain message sends nothing.
	if err := s.Resolve(ctx, id, issue(protocol.SeverityCritical)); err != nil {
		t.Fatal(err)
	}
	if n := len(srv.Requests()); n != 2 {
		t.Fatalf("withdrawal sent a request")
	}
	if err := s.Resolve(ctx, id, resolved()); err != nil {
		t.Fatal(err)
	}
	if m := checkMessage(t, srv.Requests()[2]); m.Priority != ResolvedPriority || m.Title != "Resolved: Disk / is 97% full" {
		t.Errorf("resolve %+v", m)
	}
}

func TestEmergency(t *testing.T) {
	srv := pushtest.New(t, ok())
	s := newSink(t, srv, emergency)

	// Warn never goes emergency.
	if _, err := s.Open(ctx, issue(protocol.SeverityWarn), true); err != nil {
		t.Fatal(err)
	}
	if m := checkMessage(t, srv.Requests()[0]); m.Priority != 0 || m.Retry != 0 || m.Expire != 0 {
		t.Errorf("warn %+v", m)
	}
	srv.Reset()

	srv.Queue(okReceipt())
	id, err := s.Open(ctx, issue(protocol.SeverityCritical), false)
	if err != nil || id != "pushover:r:"+testRcpt {
		t.Fatalf("Open = %q, %v", id, err)
	}
	if m := checkMessage(t, srv.Requests()[0]); m.Priority != EmergencyPriority || m.Retry != 60 || m.Expire != 3600 {
		t.Errorf("emergency %+v", m)
	}

	// An escalation cancels the receipt, then posts.
	srv.Reset()
	srv.Queue(pushtest.Reply{Body: `{"status":1}`}, okReceipt())
	id2, err := s.Update(ctx, id, issue(protocol.SeverityCritical), true)
	if err != nil || id2 != id {
		t.Fatalf("Update = %q, %v", id2, err)
	}
	reqs := srv.Requests()
	checkCancel(t, reqs[0])
	checkMessage(t, reqs[1])

	// A real resolve cancels, then posts a quiet notice.
	srv.Reset()
	if err := s.Resolve(ctx, id, resolved()); err != nil {
		t.Fatal(err)
	}
	reqs = srv.Requests()
	if len(reqs) != 2 {
		t.Fatalf("%d requests", len(reqs))
	}
	checkCancel(t, reqs[0])
	if m := checkMessage(t, reqs[1]); m.Priority != ResolvedPriority || m.Retry != 0 {
		t.Errorf("resolve %+v", m)
	}

	// A withdrawal only cancels.
	srv.Reset()
	if err := s.Resolve(ctx, id, issue(protocol.SeverityCritical)); err != nil {
		t.Fatal(err)
	}
	if reqs = srv.Requests(); len(reqs) != 1 {
		t.Fatalf("%d requests", len(reqs))
	}
	checkCancel(t, reqs[0])
}

func TestCancelOutcomes(t *testing.T) {
	id := sink.MessageID("pushover:r:" + testRcpt)
	for _, tc := range []struct {
		name   string
		cancel pushtest.Reply
		kind   api.SinkErrorKind // "" = done
		posts  int
	}{
		{"2xx", pushtest.Reply{Body: `{"status":1}`}, "", 1},
		{"400 unknown receipt counts as done", pushtest.Reply{Status: 400, Body: `{"status":0,"receipt":"not found","errors":["receipt not found; may be invalid or expired"]}`}, "", 1},
		{"400 invalid receipt counts as done", pushtest.Reply{Status: 400, Body: `{"status":0,"receipt":"invalid","errors":["receipt is invalid"]}`}, "", 1},
		{"404 counts as done", pushtest.Reply{Status: 404}, "", 1},
		{"400 without a receipt verdict is rejected", pushtest.Reply{Status: 400, Body: `{"status":0,"errors":["bad request"]}`}, api.SinkRejected, 0},
		{"400 with an empty body is rejected", pushtest.Reply{Status: 400}, api.SinkRejected, 0},
		{"400 invalid token is auth_failed", pushtest.Reply{Status: 400, Body: `{"status":0,"token":"invalid","errors":["application token is invalid"]}`}, api.SinkAuthFailed, 0},
		{"403 is auth_failed", pushtest.Reply{Status: 403}, api.SinkAuthFailed, 0},
		{"408 is an error", pushtest.Reply{Status: 408}, api.SinkTimeout, 0},
		{"425 is an error", pushtest.Reply{Status: 425}, api.SinkServerError, 0},
		{"429 is an error", pushtest.Reply{Status: 429}, api.SinkRateLimited, 0},
		{"500 is an error", pushtest.Reply{Status: 500}, api.SinkServerError, 0},
		{"503 is an error", pushtest.Reply{Status: 503}, api.SinkServerError, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := pushtest.New(t, ok())
			s := newSink(t, srv, emergency)
			srv.Queue(tc.cancel)
			err := s.Resolve(ctx, id, resolved())
			if sink.ErrorKindOf(err) != api.SinkOK && tc.kind == "" || tc.kind != "" && sink.ErrorKindOf(err) != tc.kind {
				t.Fatalf("err %v (%s)", err, sink.ErrorKindOf(err))
			}
			if n := len(srv.Requests()) - 1; n != tc.posts {
				t.Errorf("%d posts after cancel", n)
			}
			// The escalation path behaves the same.
			srv.Reset()
			srv.Queue(tc.cancel, okReceipt())
			_, err = s.Update(ctx, id, issue(protocol.SeverityCritical), true)
			if (err == nil) != (tc.kind == "") {
				t.Errorf("Update err %v", err)
			}
		})
	}
	// A transport failure on cancel is returned.
	dead := pushtest.New(t, ok())
	s := newSink(t, dead, emergency)
	dead.Close()
	if err := s.Resolve(ctx, id, resolved()); err == nil || sink.IsPermanent(err) {
		t.Errorf("transport: %v", err)
	}
}

func TestSendTest(t *testing.T) {
	srv := pushtest.New(t, ok())
	if err := newSink(t, srv, emergency).SendTest(ctx); err != nil {
		t.Fatal(err)
	}
	if m := checkMessage(t, srv.Requests()[0]); m.Priority != TestPriority || m.Retry != 0 || m.Title != "ZeroAggro test message" {
		t.Errorf("%+v", m)
	}
}

func TestLimits(t *testing.T) {
	srv := pushtest.New(t, ok())
	is := issue(protocol.SeverityInfo)
	is.Title, is.Detail = strings.Repeat("t", 300), strings.Repeat("d", 2000)
	if _, err := newSink(t, srv).Open(ctx, is, false); err != nil {
		t.Fatal(err)
	}
	m := checkMessage(t, srv.Requests()[0])
	if n := len([]rune(m.Title)); n != 250 {
		t.Errorf("title %d runes", n)
	}
	if n := len([]rune(m.Message)); n != 1024 {
		t.Errorf("message %d runes", n)
	}
}

func TestClassification(t *testing.T) {
	for _, tc := range []struct {
		reply     pushtest.Reply
		kind      api.SinkErrorKind
		permanent bool
	}{
		{pushtest.Reply{Status: 400, Body: `{"token":"invalid","errors":["application token is invalid"],"status":0}`}, api.SinkAuthFailed, true},
		{pushtest.Reply{Status: 400, Body: `{"user":"invalid","errors":["user identifier is not a valid user"],"status":0}`}, api.SinkAuthFailed, true},
		{pushtest.Reply{Status: 400, Body: `{"message":"cannot be blank","status":0}`}, api.SinkRejected, true},
		{pushtest.Reply{Status: 404}, api.SinkRejected, true},
		{pushtest.Reply{Status: 413}, api.SinkRejected, true},
		{pushtest.Reply{Status: 401}, api.SinkAuthFailed, true},
		{pushtest.Reply{Status: 403}, api.SinkAuthFailed, true},
		{pushtest.Reply{Status: 429}, api.SinkRateLimited, false},
		{pushtest.Reply{Status: 500}, api.SinkServerError, false},
		{pushtest.Reply{Status: 502, Body: `{"token":"invalid"}`}, api.SinkServerError, false},
		{pushtest.Reply{Status: 301, Header: map[string]string{"Location": "https://elsewhere.example/"}}, api.SinkRejected, true},
		{pushtest.Reply{Body: `{"status":0}`}, api.SinkServerError, false},
		{pushtest.Reply{Body: `{"status":1,"request":"bad id!"}`}, api.SinkServerError, false},
		{pushtest.Reply{Body: `garbage`}, api.SinkServerError, false},
	} {
		t.Run(fmt.Sprintf("%d %s", tc.reply.Status, tc.reply.Body), func(t *testing.T) {
			srv := pushtest.New(t, tc.reply)
			_, err := newSink(t, srv).Open(ctx, issue(protocol.SeverityInfo), false)
			if sink.ErrorKindOf(err) != tc.kind || sink.IsPermanent(err) != tc.permanent {
				t.Errorf("%v kind %s permanent %v", err, sink.ErrorKindOf(err), sink.IsPermanent(err))
			}
			var he *push.HTTPError
			if !errors.As(err, &he) {
				t.Errorf("not a push.HTTPError: %T", err)
			}
		})
	}
	// An emergency answer without a receipt is a broken answer.
	srv := pushtest.New(t, ok())
	if _, err := newSink(t, srv, emergency).Open(ctx, issue(protocol.SeverityCritical), false); sink.ErrorKindOf(err) != api.SinkServerError {
		t.Errorf("missing receipt: %v", err)
	}
}

func TestRetryAfter(t *testing.T) {
	srv := pushtest.New(t, pushtest.Reply{Status: 429, Header: map[string]string{"Retry-After": "3600"}})
	_, err := newSink(t, srv).Open(ctx, issue(protocol.SeverityWarn), false)
	if d, ok := sink.RetryAfter(err); !ok || d != time.Hour || !sink.IsRateLimited(err) {
		t.Fatalf("%v %v %v", err, d, ok)
	}
}

// Every failure path's error text is free of the keys, the request and
// response bodies and the URL.
func TestErrorsLeakNoSecrets(t *testing.T) {
	body := `{"status":0,"token":"invalid","user":"invalid","errors":["` + testToken + ` ` + testUser + ` body-secret"]}`
	check := func(t *testing.T, err error, base string) {
		t.Helper()
		if err == nil {
			t.Fatal("no error")
		}
		for _, bad := range []string{testToken, testUser, testRcpt, "body-secret", base, "messages.json", "receipts", "phone_1"} {
			if strings.Contains(err.Error(), bad) {
				t.Errorf("error %q contains %q", err, bad)
			}
		}
	}
	for _, code := range []int{301, 400, 401, 404, 429, 500} {
		srv := pushtest.New(t, pushtest.Reply{Status: code, Body: body})
		s := newSink(t, srv, emergency, func(c *Config) { c.Device = "phone_1" })
		_, err := s.Open(ctx, issue(protocol.SeverityCritical), false)
		check(t, err, srv.URL)
		_, err = s.Update(ctx, "pushover:m:"+testReq, issue(protocol.SeverityWarn), true)
		check(t, err, srv.URL)
		check(t, s.Resolve(ctx, "pushover:m:"+testReq, resolved()), srv.URL)
		check(t, s.SendTest(ctx), srv.URL)
		if code >= 500 || code == 429 {
			check(t, s.Resolve(ctx, "pushover:r:"+testRcpt, resolved()), srv.URL)
		}
	}
	dead := pushtest.New(t, ok())
	s := newSink(t, dead)
	dead.Close()
	_, err := s.Open(ctx, issue(protocol.SeverityWarn), false)
	check(t, err, dead.URL)
}

func TestInvalidMessageID(t *testing.T) {
	srv := pushtest.New(t, ok())
	s := newSink(t, srv)
	for _, bad := range []sink.MessageID{"", "pushover:", "pushover:m:", "pushover:r:", "pushover:x:", "pushover:z:abc", "pushover:r:a-b", "pushover:x:a-b",
		"pushover:m:bad id", "pushover:m:" + sink.MessageID(strings.Repeat("a", 65)), "gotify:1", testReq} {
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
	good := Config{UserKey: testUser, APIToken: testToken, Priorities: DefaultPriorities}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mod  func(*Config)
		want string
	}{
		{func(c *Config) { c.UserKey = testUser[:29] }, "pushover: user_key must be 30 of A-Z, a-z and 0-9"},
		{func(c *Config) { c.UserKey = testUser[:29] + "-" }, "pushover: user_key must be 30 of A-Z, a-z and 0-9"},
		{func(c *Config) { c.APIToken = "" }, "pushover: api_token must be 30 of A-Z, a-z and 0-9"},
		{func(c *Config) { c.APIToken = testToken + "x" }, "pushover: api_token must be 30 of A-Z, a-z and 0-9"},
		{func(c *Config) { c.Device = strings.Repeat("d", 26) }, "pushover: device must be at most 25 of A-Z, a-z, 0-9, _ and -"},
		{func(c *Config) { c.Device = "my phone" }, "pushover: device must be at most 25 of A-Z, a-z, 0-9, _ and -"},
		{func(c *Config) { c.Priorities.Critical = 2 }, "pushover: priorities.critical must be between -2 and 1"},
		{func(c *Config) { c.Priorities.Info = -3 }, "pushover: priorities.info must be between -2 and 1"},
		{func(c *Config) { c.Emergency = &Emergency{RetrySec: 29, ExpireSec: 100} }, "pushover: emergency.retry_sec must be between 30 and 3600"},
		{func(c *Config) { c.Emergency = &Emergency{RetrySec: 3601, ExpireSec: 4000} }, "pushover: emergency.retry_sec must be between 30 and 3600"},
		{func(c *Config) { c.Emergency = &Emergency{RetrySec: 60, ExpireSec: 59} }, "pushover: emergency.expire_sec must be between retry_sec and 10800"},
		{func(c *Config) { c.Emergency = &Emergency{RetrySec: 60, ExpireSec: 10801} }, "pushover: emergency.expire_sec must be between retry_sec and 10800"},
	} {
		c := good
		tc.mod(&c)
		err := c.Validate()
		if err == nil || err.Error() != tc.want {
			t.Errorf("got %v, want %q", err, tc.want)
		}
		if err != nil && (strings.Contains(err.Error(), testUser[:20]) || strings.Contains(err.Error(), testToken[:20])) {
			t.Errorf("error leaks a key: %v", err)
		}
	}
	for _, ok := range []Config{
		{UserKey: testUser, APIToken: testToken, Device: strings.Repeat("d", 25), Priorities: push.Priorities{Info: -2, Warn: -2, Critical: 1}},
		{UserKey: testUser, APIToken: testToken, Priorities: DefaultPriorities, Emergency: &Emergency{RetrySec: 30, ExpireSec: 30}},
		{UserKey: testUser, APIToken: testToken, Priorities: DefaultPriorities, Emergency: &Emergency{RetrySec: 3600, ExpireSec: 10800}},
	} {
		if err := ok.Validate(); err != nil {
			t.Errorf("%+v: %v", ok, err)
		}
	}
	if _, err := New(good, Options{}); err == nil {
		t.Error("nil client accepted")
	}
	if _, err := New(good, Options{Client: &http.Client{}, BaseURL: "http://api.example"}); err == nil {
		t.Error("plain http base URL accepted")
	}
	s, err := New(good, Options{Client: &http.Client{}})
	if err != nil || s.base != BaseURL {
		t.Errorf("default base %v %v", s, err)
	}
}

// The sink keeps its own copy of Emergency.
func TestEmergencyCopied(t *testing.T) {
	srv := pushtest.New(t, okReceipt())
	e := &Emergency{RetrySec: 60, ExpireSec: 600}
	s, err := New(Config{UserKey: testUser, APIToken: testToken, Priorities: DefaultPriorities, Emergency: e}, Options{Client: srv.Client(), BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	e.RetrySec = 1
	if _, err := s.Open(ctx, issue(protocol.SeverityCritical), false); err != nil {
		t.Fatal(err)
	}
	if m := checkMessage(t, srv.Requests()[0]); m.Retry != 60 {
		t.Errorf("retry %d", m.Retry)
	}
}

// A de-escalation (no notify, no longer critical) cancels the emergency
// receipt so the alert stops repeating, and returns it marked cancelled:
// later updates and the Resolve cancel nothing again.
func TestDeEscalationCancelsEmergency(t *testing.T) {
	id := sink.MessageID("pushover:r:" + testRcpt)
	srv := pushtest.New(t, ok())
	s := newSink(t, srv, emergency)

	// Still critical, no notify: nothing.
	if got, err := s.Update(ctx, id, issue(protocol.SeverityCritical), false); err != nil || got != id || len(srv.Requests()) != 0 {
		t.Fatalf("critical update: %q %v %d", got, err, len(srv.Requests()))
	}
	srv.Queue(pushtest.Reply{Body: `{"status":1}`})
	got, err := s.Update(ctx, id, issue(protocol.SeverityWarn), false)
	cancelled := sink.MessageID("pushover:x:" + testRcpt)
	if err != nil || got != cancelled {
		t.Fatalf("de-escalation: %q %v", got, err)
	}
	reqs := srv.Requests()
	if len(reqs) != 1 {
		t.Fatalf("%d requests", len(reqs))
	}
	checkCancel(t, reqs[0])

	// Later quiet updates of the cancelled ID send nothing.
	srv.Reset()
	if got, err := s.Update(ctx, cancelled, issue(protocol.SeverityInfo), false); err != nil || got != cancelled || len(srv.Requests()) != 0 {
		t.Fatalf("update after cancel: %q %v %d", got, err, len(srv.Requests()))
	}
	if got, err := s.Refresh(ctx, cancelled, time.Now(), issue(protocol.SeverityInfo)); err != nil || got != cancelled {
		t.Fatalf("refresh after cancel: %q %v", got, err)
	}

	// A Resolve of the cancelled ID only posts the notice.
	srv.Reset()
	if err := s.Resolve(ctx, cancelled, resolved()); err != nil {
		t.Fatal(err)
	}
	if reqs = srv.Requests(); len(reqs) != 1 || strings.Contains(reqs[0].Path, "receipts") {
		t.Fatalf("resolve after cancel: %+v", reqs)
	}

	// A failed cancel is returned, so the update is retried.
	srv.Reset()
	srv.Queue(pushtest.Reply{Status: 503})
	if _, err := s.Update(ctx, id, issue(protocol.SeverityInfo), false); sink.ErrorKindOf(err) != api.SinkServerError {
		t.Fatalf("failed cancel: %v", err)
	}

	// A Resolve of a live receipt Pushover refuses (expired, or cancelled
	// elsewhere) counts the cancel as done, then the notice goes out.
	srv.Reset()
	srv.Queue(pushtest.Reply{Status: 400, Body: `{"status":0,"receipt":"not found","errors":["receipt not found; may be invalid or expired"]}`})
	if err := s.Resolve(ctx, id, resolved()); err != nil {
		t.Fatal(err)
	}
	if reqs = srv.Requests(); len(reqs) != 2 {
		t.Fatalf("%d requests", len(reqs))
	}
	checkMessage(t, reqs[1])

	// A plain message never cancels.
	srv.Reset()
	if _, err := s.Update(ctx, "pushover:m:"+testReq, issue(protocol.SeverityWarn), false); err != nil || len(srv.Requests()) != 0 {
		t.Fatalf("plain: %v %d", err, len(srv.Requests()))
	}
}

// Resolve retried after the cancel succeeded but the notice failed: the
// second cancel counts as done, and exactly one more notice goes out.
func TestResolveRetryAfterCancel(t *testing.T) {
	id := sink.MessageID("pushover:r:" + testRcpt)
	srv := pushtest.New(t, ok())
	s := newSink(t, srv, emergency)
	srv.Queue(pushtest.Reply{Body: `{"status":1}`}, pushtest.Reply{Status: 500})
	if err := s.Resolve(ctx, id, resolved()); sink.ErrorKindOf(err) != api.SinkServerError {
		t.Fatalf("first: %v", err)
	}
	srv.Queue(pushtest.Reply{Status: 400, Body: `{"status":0,"receipt":"not found","errors":["receipt not found; may be invalid or expired"]}`})
	if err := s.Resolve(ctx, id, resolved()); err != nil {
		t.Fatalf("retry: %v", err)
	}
	reqs := srv.Requests()
	if len(reqs) != 4 {
		t.Fatalf("%d requests", len(reqs))
	}
	checkCancel(t, reqs[0])
	checkCancel(t, reqs[2])
	checkMessage(t, reqs[1])
	checkMessage(t, reqs[3])
}

// Resolve notices and the test message need no ID.
func TestNoticesNeedNoID(t *testing.T) {
	for _, body := range []string{"", "{}", `{"status":1}`, `{"status":1,"request":"bad id!"}`} {
		srv := pushtest.New(t, pushtest.Reply{Body: body})
		s := newSink(t, srv)
		if err := s.Resolve(ctx, "pushover:m:"+testReq, resolved()); err != nil {
			t.Errorf("Resolve on %q: %v", body, err)
		}
		if err := s.SendTest(ctx); err != nil {
			t.Errorf("SendTest on %q: %v", body, err)
		}
		if _, err := s.Open(ctx, issue(protocol.SeverityWarn), false); sink.ErrorKindOf(err) != api.SinkServerError {
			t.Errorf("Open on %q: %v", body, err)
		}
	}
}

// The resolved notice is never louder than the sink's info priority.
func TestResolvedPriorityCappedByInfo(t *testing.T) {
	for info, want := range map[int]int{-2: -2, -1: -1, 0: ResolvedPriority, 1: ResolvedPriority} {
		srv := pushtest.New(t, ok())
		s := newSink(t, srv, func(c *Config) { c.Priorities.Info = info })
		if err := s.Resolve(ctx, "pushover:m:"+testReq, resolved()); err != nil {
			t.Fatal(err)
		}
		if m := checkMessage(t, srv.Requests()[0]); m.Priority != want {
			t.Errorf("info %d: priority %d, want %d", info, m.Priority, want)
		}
	}
}

func TestPrintingRedactsSecrets(t *testing.T) {
	srv := pushtest.New(t, ok())
	cfg := Config{UserKey: testUser, APIToken: testToken, Device: "phone_1", Priorities: DefaultPriorities, Emergency: &Emergency{RetrySec: 60, ExpireSec: 600}}
	s := newSink(t, srv, func(c *Config) { *c = cfg })
	for _, out := range []string{
		fmt.Sprintf("%v %+v %#v %s", cfg, cfg, cfg, cfg),
		fmt.Sprintf("%v %+v %#v %s", &cfg, &cfg, &cfg, &cfg),
		fmt.Sprintf("%v %+v %#v %s", s, s, s, s),
		fmt.Sprintf("%v", []any{cfg, s}),
	} {
		for _, bad := range []string{testToken, testUser} {
			if strings.Contains(out, bad) {
				t.Errorf("printed %q: %s", bad, out)
			}
		}
		if !strings.Contains(out, "pushover") || !strings.Contains(out, "phone_1") {
			t.Errorf("unhelpful: %s", out)
		}
	}
}
