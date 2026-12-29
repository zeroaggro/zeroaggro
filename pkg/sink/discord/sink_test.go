package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
	"github.com/zeroaggro/zeroaggro/pkg/sink/chat"
)

const (
	webhookToken = "SECRETTOKEN"
	botToken     = "SECRETBOT.tok-en_1"
	webhookID    = "1183920493818347520"
	channelID    = "1183920493818340000"
)

// request is one request the fake Discord received.
type request struct {
	Method, Path, RawQuery string
	Auth, UA, ContentType  string
	Body                   *messageBody
	// RawBody is the JSON as sent.
	RawBody string
}

// reply is a scripted answer.
type reply struct {
	status int // 200 if zero
	body   string
	header map[string]string
}

// fakeDiscord is a scripted Discord REST API under /api/v10. Unscripted
// calls succeed: a post returns sequential IDs from 900, an edit echoes the
// ID, a delete answers 204.
type fakeDiscord struct {
	t   *testing.T
	srv *httptest.Server

	mu      sync.Mutex
	reqs    []request
	replies []reply
	next    uint64
}

func newFakeDiscord(t *testing.T) *fakeDiscord {
	t.Helper()
	f := &fakeDiscord{t: t, next: 900}
	f.srv = httptest.NewUnstartedServer(http.HandlerFunc(f.serve))
	// The bad-certificate test makes the server log a handshake error.
	f.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	f.srv.StartTLS()
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeDiscord) baseURL() string { return f.srv.URL + "/api/v10" }

// script queues answers for the next requests, in order.
func (f *fakeDiscord) script(rs ...reply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replies = append(f.replies, rs...)
}

func (f *fakeDiscord) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	req := request{
		Method: r.Method, Path: r.URL.Path, RawQuery: r.URL.RawQuery,
		Auth: r.Header.Get("Authorization"), UA: r.Header.Get("User-Agent"),
		ContentType: r.Header.Get("Content-Type"), RawBody: string(raw),
	}
	if len(raw) > 0 {
		var b messageBody
		if err := json.Unmarshal(raw, &b); err != nil {
			f.t.Errorf("request body is not a message: %v", err)
		}
		req.Body = &b
	}
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	var rep *reply
	if len(f.replies) > 0 {
		rep = &f.replies[0]
		f.replies = f.replies[1:]
	}
	id := f.next
	if rep == nil && r.Method == http.MethodPost {
		f.next++
	}
	f.mu.Unlock()
	if rep == nil {
		switch r.Method {
		case http.MethodPost:
			rep = &reply{body: `{"id":"` + strconv.FormatUint(id, 10) + `","content":"x"}`}
		case http.MethodPatch:
			rep = &reply{body: `{"id":"` + r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:] + `"}`}
		default:
			rep = &reply{status: http.StatusNoContent}
		}
	}
	for k, v := range rep.header {
		w.Header().Set(k, v)
	}
	if rep.body != "" {
		w.Header().Set("Content-Type", "application/json")
	}
	status := rep.status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, rep.body)
}

func (f *fakeDiscord) got() []request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]request(nil), f.reqs...)
}

// discordErr is a Discord JSON error whose message echoes both tokens, so
// the token tests catch any error that keeps the response text.
func discordErr(status, code int) reply {
	return reply{status: status, body: fmt.Sprintf(`{"message":"echo SECRETTOKEN SECRETBOT.tok-en_1","code":%d}`, code)}
}

var (
	webhookCfg = Config{Webhook: &Webhook{ID: webhookID, Token: webhookToken}}
	botCfg     = Config{Bot: &Bot{Token: botToken, ChannelID: channelID}}
)

func newTestSink(t *testing.T, f *fakeDiscord, cfg Config) *chat.Sink {
	t.Helper()
	s, err := New(cfg, Options{HTTPClient: f.srv.Client(), BaseURL: f.baseURL()})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func issue() protocol.Issue {
	return protocol.Issue{
		ID: "p:s:k", ProjectID: "p", SourceID: "s", StableKey: "k",
		Severity: protocol.SeverityCritical, Title: "Disk full", Detail: "93%",
		URL: "https://example.com/x", RouteTags: []string{"ops"}, Status: protocol.StatusOpen,
		FirstSeenAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
	}
}

func resolvedIssue() protocol.Issue {
	is := issue()
	is.Status = protocol.StatusResolved
	return is
}

type mode struct {
	name  string
	cfg   Config
	post  string // path of a new message
	msg   string // path prefix of a message
	query string // post query
	auth  string
}

var modes = []mode{
	{
		name: "webhook", cfg: webhookCfg,
		post:  "/api/v10/webhooks/" + webhookID + "/" + webhookToken,
		msg:   "/api/v10/webhooks/" + webhookID + "/" + webhookToken + "/messages/",
		query: "wait=true",
	},
	{
		name: "bot", cfg: botCfg,
		post: "/api/v10/channels/" + channelID + "/messages",
		msg:  "/api/v10/channels/" + channelID + "/messages/",
		auth: "Bot " + botToken,
	},
}

func checkCommon(t *testing.T, md mode, r request) {
	t.Helper()
	if r.UA != UserAgent {
		t.Errorf("%s %s: User-Agent %q", r.Method, r.Path, r.UA)
	}
	if r.Auth != md.auth {
		t.Errorf("%s %s: Authorization %q, want %q", r.Method, r.Path, r.Auth, md.auth)
	}
	if r.Body != nil {
		if r.ContentType != "application/json" {
			t.Errorf("%s: Content-Type %q", r.Method, r.ContentType)
		}
		if !strings.Contains(r.RawBody, `"allowed_mentions":{"parse":[]}`) {
			t.Errorf("%s: allowed_mentions not empty: %s", r.Method, r.RawBody)
		}
	}
}

func TestCallsPerMode(t *testing.T) {
	for _, md := range modes {
		t.Run(md.name, func(t *testing.T) {
			f := newFakeDiscord(t)
			s := newTestSink(t, f, md.cfg)
			ctx := context.Background()

			loud, err := s.Open(ctx, issue(), true)
			if err != nil || loud != "900" {
				t.Fatalf("Open loud = %q, %v", loud, err)
			}
			silent, err := s.Open(ctx, issue(), false)
			if err != nil || silent != "901" {
				t.Fatalf("Open silent = %q, %v", silent, err)
			}
			if id, err := s.Update(ctx, loud, issue(), false); err != nil || id != loud {
				t.Fatalf("Update = %q, %v", id, err)
			}
			esc, err := s.Update(ctx, silent, issue(), true)
			if err != nil || esc != "902" {
				t.Fatalf("Update notify = %q, %v", esc, err)
			}
			if id, err := s.Refresh(ctx, esc, time.Now().Add(-1000*time.Hour), issue()); err != nil || id != esc {
				t.Fatalf("Refresh = %q, %v", id, err)
			}
			if err := s.Resolve(ctx, loud, resolvedIssue()); err != nil {
				t.Fatalf("Resolve = %v", err)
			}
			if err := s.SendTest(ctx); err != nil {
				t.Fatalf("SendTest = %v", err)
			}

			reqs := f.got()
			type want struct {
				method, path string
				flags        int
				body         bool
			}
			wants := []want{
				{http.MethodPost, md.post, flagSuppressEmbeds, true},
				{http.MethodPost, md.post, flagSuppressEmbeds | flagSuppressNotifications, true},
				{http.MethodPatch, md.msg + "900", flagSuppressEmbeds, true},
				{http.MethodPost, md.post, flagSuppressEmbeds, true},
				{http.MethodDelete, md.msg + "901", 0, false},
				{http.MethodDelete, md.msg + "900", 0, false},
				{http.MethodPost, md.post, flagSuppressEmbeds, true},
			}
			if len(reqs) != len(wants) {
				t.Fatalf("got %d requests, want %d: %+v", len(reqs), len(wants), reqs)
			}
			for i, w := range wants {
				r := reqs[i]
				if r.Method != w.method || r.Path != w.path {
					t.Errorf("request %d = %s %s, want %s %s", i, r.Method, r.Path, w.method, w.path)
				}
				wantQuery := ""
				if w.method == http.MethodPost {
					wantQuery = md.query
				}
				if r.RawQuery != wantQuery {
					t.Errorf("request %d query %q, want %q", i, r.RawQuery, wantQuery)
				}
				if (r.Body != nil) != w.body {
					t.Errorf("request %d body present %t", i, r.Body != nil)
				}
				if r.Body != nil && r.Body.Flags != w.flags {
					t.Errorf("request %d flags %d, want %d", i, r.Body.Flags, w.flags)
				}
				checkCommon(t, md, r)
			}
			if c := reqs[0].Body.Content; !strings.HasPrefix(c, "**🔴 CRITICAL**\n**Disk full**") {
				t.Errorf("post content = %q", c)
			}
			if c := reqs[6].Body.Content; !strings.Contains(c, chat.TestTitle) {
				t.Errorf("test content = %q", c)
			}
		})
	}
}

// unescaped reports whether c holds ch without a backslash before it.
func unescaped(c string, ch byte) bool {
	for i := 0; i < len(c); i++ {
		if c[i] == ch && (i == 0 || c[i-1] != '\\') {
			return true
		}
	}
	return false
}

func TestMentionsNeverPing(t *testing.T) {
	f := newFakeDiscord(t)
	s := newTestSink(t, f, webhookCfg)
	is := issue()
	is.Title = "@everyone <@123> look"
	is.Detail = "@here <@&456>"
	is.FirstSeenAt = time.Time{} // no timestamp tag, so every "<" is dynamic
	id, err := s.Open(context.Background(), is, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(context.Background(), id, is, false); err != nil {
		t.Fatal(err)
	}
	for _, r := range f.got() {
		if r.Body.AllowedMentions.Parse == nil || len(r.Body.AllowedMentions.Parse) != 0 {
			t.Errorf("%s: allowed_mentions.parse = %v", r.Method, r.Body.AllowedMentions.Parse)
		}
		c := r.Body.Content
		if unescaped(c, '@') || unescaped(c, '<') {
			t.Errorf("%s: content has a raw mention: %q", r.Method, c)
		}
		if !strings.Contains(c, `\@everyone \<\@123\>`) || !strings.Contains(c, `\@here \<\@&456\>`) {
			t.Errorf("%s: content = %q", r.Method, c)
		}
	}
}

func TestEditPaths(t *testing.T) {
	for _, md := range modes {
		t.Run(md.name, func(t *testing.T) {
			ctx := context.Background()

			// Unknown message: a fresh silent post.
			f := newFakeDiscord(t)
			s := newTestSink(t, f, md.cfg)
			f.script(discordErr(404, codeUnknownMessage))
			id, err := s.Update(ctx, "77", issue(), false)
			if err != nil || id != "900" {
				t.Fatalf("gone: Update = %q, %v", id, err)
			}
			if r := f.got(); len(r) != 2 || r[1].Method != http.MethodPost || r[1].Body.Flags&flagSuppressNotifications == 0 {
				t.Fatalf("gone: requests %+v", r)
			}

			// Edit refused for this message (50005): silent replace.
			f = newFakeDiscord(t)
			s = newTestSink(t, f, md.cfg)
			f.script(discordErr(403, 50005))
			id, err = s.Update(ctx, "77", issue(), false)
			if err != nil || id != "900" {
				t.Fatalf("refused: Update = %q, %v", id, err)
			}
			r := f.got()
			if len(r) != 3 || r[1].Method != http.MethodPost || r[1].Body.Flags&flagSuppressNotifications == 0 ||
				r[2].Method != http.MethodDelete || r[2].Path != md.msg+"77" {
				t.Fatalf("refused: requests %+v", r)
			}

			// Revoked token: returned, nothing posted.
			f = newFakeDiscord(t)
			s = newTestSink(t, f, md.cfg)
			f.script(discordErr(401, 0))
			if _, err := s.Update(ctx, "77", issue(), false); !sink.IsTargetGone(err) {
				t.Fatalf("401: Update err = %v", err)
			}
			if r := f.got(); len(r) != 1 {
				t.Fatalf("401: %d requests", len(r))
			}

			// Escalation whose old delete fails temporarily: rolled back.
			f = newFakeDiscord(t)
			s = newTestSink(t, f, md.cfg)
			f.script(reply{body: `{"id":"900"}`}, reply{status: 503})
			if id, err := s.Update(ctx, "77", issue(), true); !sink.IsUnavailable(err) || id != "" {
				t.Fatalf("rollback: Update = %q, %v", id, err)
			}
			r = f.got()
			if len(r) != 3 || r[2].Method != http.MethodDelete || r[2].Path != md.msg+"900" {
				t.Fatalf("rollback: requests %+v", r)
			}
		})
	}
}

func TestResolvePaths(t *testing.T) {
	ctx := context.Background()
	f := newFakeDiscord(t)
	s := newTestSink(t, f, webhookCfg)
	f.script(discordErr(404, codeUnknownMessage))
	if err := s.Resolve(ctx, "77", resolvedIssue()); err != nil {
		t.Fatalf("gone: %v", err)
	}

	f = newFakeDiscord(t)
	s = newTestSink(t, f, webhookCfg)
	f.script(discordErr(403, 50005))
	if err := s.Resolve(ctx, "77", resolvedIssue()); err != nil {
		t.Fatalf("refused: %v", err)
	}
	r := f.got()
	if len(r) != 2 || r[1].Method != http.MethodPatch || !strings.HasPrefix(r[1].Body.Content, "**✅ RESOLVED**") {
		t.Fatalf("refused: requests %+v", r)
	}

	f = newFakeDiscord(t)
	s = newTestSink(t, f, webhookCfg)
	f.script(reply{status: 502, body: "<html>bad gateway</html>"})
	err := s.Resolve(ctx, "77", resolvedIssue())
	if !sink.IsUnavailable(err) || sink.IsPermanent(err) || sink.ErrorKindOf(err) != api.SinkServerError {
		t.Fatalf("502: %v", err)
	}
	if len(f.got()) != 1 {
		t.Fatal("502: a fallback edit ran")
	}

	f = newFakeDiscord(t)
	s = newTestSink(t, f, webhookCfg)
	f.script(discordErr(404, codeUnknownWebhook))
	if err := s.Resolve(ctx, "77", resolvedIssue()); !sink.IsTargetGone(err) || len(f.got()) != 1 {
		t.Fatalf("unknown webhook: %v, %d requests", err, len(f.got()))
	}
}

func TestRateLimit(t *testing.T) {
	cases := []struct {
		name   string
		rep    reply
		hold   time.Duration
		global bool
	}{
		{"json retry_after", reply{status: 429, body: `{"message":"You are being rate limited.","retry_after":1.5,"global":false}`, header: map[string]string{"Retry-After": "9"}}, 1500 * time.Millisecond, false},
		{"json global", reply{status: 429, body: `{"retry_after":0.0011,"global":true}`}, 2 * time.Millisecond, true},
		{"header only", reply{status: 429, body: "<html>slow down</html>", header: map[string]string{"Retry-After": "3"}}, 3 * time.Second, false},
		{"global header", reply{status: 429, body: `{"retry_after":2}`, header: map[string]string{"X-RateLimit-Global": "true"}}, 2 * time.Second, true},
		{"capped", reply{status: 429, body: `{"retry_after":99999}`}, MaxRetryAfter, false},
		{"none", reply{status: 429}, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeDiscord(t)
			s := newTestSink(t, f, webhookCfg)
			f.script(tc.rep)
			_, err := s.Open(context.Background(), issue(), true)
			if !sink.IsRateLimited(err) || !sink.IsUnavailable(err) || sink.IsPermanent(err) {
				t.Fatalf("err = %v", err)
			}
			d, ok := sink.RetryAfter(err)
			if d != tc.hold || ok != (tc.hold > 0) {
				t.Fatalf("RetryAfter = %v, %t; want %v", d, ok, tc.hold)
			}
			var ae *APIError
			if !errors.As(err, &ae) || ae.Global != tc.global {
				t.Fatalf("Global = %+v", ae)
			}
			if sink.ErrorKindOf(err) != api.SinkRateLimited {
				t.Fatalf("kind = %s", sink.ErrorKindOf(err))
			}
		})
	}
}

func TestRetryAfterHTTPDate(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if d := parseRetryAfter(now.Add(30*time.Second).Format(http.TimeFormat), now); d != 30*time.Second {
		t.Fatalf("date = %v", d)
	}
	for _, v := range []string{"", "-1", "0", "NaN", "soon", now.Add(-time.Minute).Format(http.TimeFormat)} {
		if d := parseRetryAfter(v, now); d != 0 {
			t.Errorf("parseRetryAfter(%q) = %v", v, d)
		}
	}
}

func TestErrorClassification(t *testing.T) {
	gone, refused := chat.ErrMessageGone, chat.ErrRefused
	cases := []struct {
		op         Op
		status     int
		code       int
		unreadable bool
		perm       bool
		targetGone bool
		sentinel   error
		kind       api.SinkErrorKind
	}{
		{OpPost, 401, 0, false, true, true, nil, api.SinkAuthFailed},
		{OpEdit, 401, 0, false, true, true, nil, api.SinkAuthFailed},
		{OpPost, 403, codeMissingAccess, false, true, true, nil, api.SinkAuthFailed},
		{OpEdit, 403, codeMissingPerms, false, true, true, nil, api.SinkAuthFailed},
		{OpEdit, 403, 50005, false, true, false, refused, api.SinkAuthFailed},
		{OpDelete, 403, 0, false, true, false, refused, api.SinkAuthFailed},
		{OpPost, 403, 0, false, true, false, nil, api.SinkAuthFailed},
		{OpPost, 404, codeUnknownWebhook, false, true, true, nil, api.SinkNotFound},
		{OpDelete, 404, codeUnknownChannel, false, true, true, nil, api.SinkNotFound},
		{OpEdit, 404, codeUnknownMessage, false, true, false, gone, api.SinkNotFound},
		{OpDelete, 404, codeUnknownMessage, false, true, false, gone, api.SinkNotFound},
		{OpEdit, 404, 0, false, true, false, nil, api.SinkNotFound},
		{OpPost, 400, 50035, false, true, false, nil, api.SinkRejected},
		{OpPost, 302, 0, false, true, false, nil, api.SinkRejected},
		{OpPost, 408, 0, false, false, false, nil, api.SinkTimeout},
		{OpPost, 429, 0, false, false, false, nil, api.SinkRateLimited},
		{OpPost, 500, 0, false, false, false, nil, api.SinkServerError},
		{OpPost, 502, 0, false, false, false, nil, api.SinkServerError},
		{OpPost, 200, 0, true, false, false, nil, api.SinkServerError},
	}
	for _, tc := range cases {
		e := &APIError{Op: tc.op, Status: tc.status, Code: tc.code, Unreadable: tc.unreadable}
		var err error = fmt.Errorf("wrapped: %w", e)
		name := fmt.Sprintf("%s %d/%d", tc.op, tc.status, tc.code)
		if sink.IsPermanent(err) != tc.perm || sink.IsUnavailable(err) == tc.perm {
			t.Errorf("%s: permanent %t, unavailable %t", name, sink.IsPermanent(err), sink.IsUnavailable(err))
		}
		if sink.IsTargetGone(err) != tc.targetGone {
			t.Errorf("%s: target gone %t", name, sink.IsTargetGone(err))
		}
		for _, s := range []error{gone, refused} {
			if errors.Is(err, s) != (s == tc.sentinel) {
				t.Errorf("%s: errors.Is(%v) = %t", name, s, errors.Is(err, s))
			}
		}
		if k := sink.ErrorKindOf(err); k != tc.kind {
			t.Errorf("%s: kind %s, want %s", name, k, tc.kind)
		}
	}
}

func TestPostReplyWithoutID(t *testing.T) {
	for _, body := range []string{`{"id":""}`, `{"id":"0"}`, `{"id":123}`, `not json`, `{}`} {
		f := newFakeDiscord(t)
		s := newTestSink(t, f, webhookCfg)
		f.script(reply{body: body})
		_, err := s.Open(context.Background(), issue(), true)
		if !sink.IsUnavailable(err) || sink.ErrorKindOf(err) != api.SinkServerError {
			t.Errorf("reply %s: %v (%s)", body, err, sink.ErrorKindOf(err))
		}
	}
}

func TestRedirectNotFollowed(t *testing.T) {
	f := newFakeDiscord(t)
	s := newTestSink(t, f, webhookCfg)
	f.script(reply{status: 302, header: map[string]string{"Location": f.srv.URL + "/elsewhere"}})
	_, err := s.Open(context.Background(), issue(), true)
	if !sink.IsPermanent(err) || sink.ErrorKindOf(err) != api.SinkRejected {
		t.Fatalf("err = %v", err)
	}
	if n := len(f.got()); n != 1 {
		t.Fatalf("%d requests, want 1", n)
	}
}

func TestTransportErrors(t *testing.T) {
	f := newFakeDiscord(t)
	s := newTestSink(t, f, webhookCfg)
	f.srv.Close()
	_, err := s.Open(context.Background(), issue(), true)
	if !sink.IsUnavailable(err) || sink.IsPermanent(err) || sink.ErrorKindOf(err) != api.SinkUnreachable {
		t.Fatalf("closed server: %v (%s)", err, sink.ErrorKindOf(err))
	}

	// An untrusted certificate is permanent and a TLS error.
	g := newFakeDiscord(t)
	s2, err := New(webhookCfg, Options{HTTPClient: &http.Client{}, BaseURL: g.baseURL()})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s2.Open(context.Background(), issue(), true)
	if !sink.IsPermanent(err) || sink.ErrorKindOf(err) != api.SinkTLSError {
		t.Fatalf("bad certificate: %v (%s)", err, sink.ErrorKindOf(err))
	}

	// A cancellation is not unavailability.
	h := newFakeDiscord(t)
	s3 := newTestSink(t, h, webhookCfg)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = s3.Open(ctx, issue(), true)
	if !errors.Is(err, context.Canceled) || sink.IsUnavailable(err) {
		t.Fatalf("cancelled: %v", err)
	}
}

// TestErrorsNeverLeakTokens provokes every error path in both modes and
// checks that no error text contains a token or the webhook path.
func TestErrorsNeverLeakTokens(t *testing.T) {
	replies := []reply{
		discordErr(400, 50035), discordErr(401, 0), discordErr(403, codeMissingPerms), discordErr(403, 50005),
		discordErr(404, codeUnknownWebhook), discordErr(404, codeUnknownChannel), discordErr(404, codeUnknownMessage),
		{status: 429, body: `{"message":"SECRETTOKEN","retry_after":1}`}, {status: 500, body: "SECRETTOKEN"},
		{status: 302, header: map[string]string{"Location": "/SECRETTOKEN"}}, {body: `{"id":"SECRETTOKEN"}`}, {body: "SECRETTOKEN"},
	}
	check := func(t *testing.T, err error) {
		t.Helper()
		if err == nil {
			t.Fatal("no error")
		}
		for _, s := range []string{err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err), fmt.Sprintf("%v", errors.Unwrap(err))} {
			if strings.Contains(s, "SECRET") || strings.Contains(s, "/webhooks/") {
				t.Errorf("error leaks a secret: %s", s)
			}
		}
	}
	for _, md := range modes {
		t.Run(md.name, func(t *testing.T) {
			for _, rep := range replies {
				for _, op := range []string{"post", "edit", "delete"} {
					f := newFakeDiscord(t)
					s := newTestSink(t, f, md.cfg)
					f.script(rep, rep, rep, rep)
					var err error
					switch op {
					case "post":
						_, err = s.Open(context.Background(), issue(), true)
					case "edit":
						_, err = s.Update(context.Background(), "77", issue(), false)
					case "delete":
						err = s.Resolve(context.Background(), "77", resolvedIssue())
					}
					if err != nil {
						check(t, err)
					}
				}
			}
			// Transport failure: the *url.Error would quote the URL.
			f := newFakeDiscord(t)
			s := newTestSink(t, f, md.cfg)
			f.srv.Close()
			_, err := s.Open(context.Background(), issue(), true)
			check(t, err)
			// Timeout.
			g := newFakeDiscord(t)
			block := make(chan struct{})
			g.srv.Config.Handler = http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-block })
			defer close(block)
			s2, err := New(md.cfg, Options{HTTPClient: g.srv.Client(), BaseURL: g.baseURL(), Timeout: 50 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			_, err = s2.Open(context.Background(), issue(), true)
			check(t, err)
			if sink.ErrorKindOf(err) != api.SinkTimeout {
				t.Errorf("timeout kind = %s", sink.ErrorKindOf(err))
			}
		})
	}
}

func TestNewValidation(t *testing.T) {
	client := &http.Client{}
	cases := []struct {
		name string
		cfg  Config
		opts Options
	}{
		{"no client", webhookCfg, Options{}},
		{"bad config", Config{}, Options{HTTPClient: client}},
		{"negative timeout", webhookCfg, Options{HTTPClient: client, Timeout: -1}},
		{"base with query", webhookCfg, Options{HTTPClient: client, BaseURL: "https://x.example/api?a=b"}},
		{"base with fragment", webhookCfg, Options{HTTPClient: client, BaseURL: "https://x.example/api#f"}},
		{"base with user", webhookCfg, Options{HTTPClient: client, BaseURL: "https://u@x.example/api"}},
		{"base not http", webhookCfg, Options{HTTPClient: client, BaseURL: "ftp://x.example/api"}},
	}
	for _, tc := range cases {
		if _, err := New(tc.cfg, tc.opts); err == nil {
			t.Errorf("%s: New succeeded", tc.name)
		}
	}
	if _, err := New(webhookCfg, Options{HTTPClient: client}); err != nil {
		t.Fatalf("default base: %v", err)
	}
	// The caller's client is not modified.
	if client.CheckRedirect != nil {
		t.Fatal("New changed the caller's client")
	}
}

func TestDefaultBaseURL(t *testing.T) {
	p, err := newPlatform(webhookCfg, Options{HTTPClient: &http.Client{}})
	if err != nil {
		t.Fatal(err)
	}
	if want := DefaultBaseURL + "/webhooks/" + webhookID + "/" + webhookToken + "?wait=true"; p.postURL != want {
		t.Fatalf("postURL = %q", p.postURL)
	}
	p, err = newPlatform(botCfg, Options{HTTPClient: &http.Client{}, BaseURL: "https://proxy.example/discord/"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://proxy.example/discord/channels/" + channelID + "/messages"; p.postURL != want || p.msgURL != want {
		t.Fatalf("bot URLs = %q, %q", p.postURL, p.msgURL)
	}
}

func TestInvalidMessageIDs(t *testing.T) {
	f := newFakeDiscord(t)
	s := newTestSink(t, f, webhookCfg)
	ctx := context.Background()
	for _, id := range []sink.MessageID{"", "0", "077", "-1", "abc", "1.5", " 1", "18446744073709551616", "123456789012345678901"} {
		if _, err := s.Update(ctx, id, issue(), false); !errors.Is(err, sink.ErrInvalidMessageID) {
			t.Errorf("Update(%q) = %v", id, err)
		}
		if _, err := s.Refresh(ctx, id, time.Time{}, issue()); !errors.Is(err, sink.ErrInvalidMessageID) {
			t.Errorf("Refresh(%q) = %v", id, err)
		}
		if err := s.Resolve(ctx, id, resolvedIssue()); !errors.Is(err, sink.ErrInvalidMessageID) {
			t.Errorf("Resolve(%q) = %v", id, err)
		}
	}
	if n := len(f.got()); n != 0 {
		t.Fatalf("%d requests for invalid IDs", n)
	}
}
