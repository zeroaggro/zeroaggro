package matrix

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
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

// request is one request the fake homeserver received.
type request struct {
	Method string
	// Path is the escaped path as sent.
	Path                  string
	RawQuery              string
	Auth, UA, ContentType string
	RawBody               string
	Body                  map[string]any
}

// kind is "send" or "redact"; txn is the transaction ID; target is the
// redacted event ID (unescaped).
func (r request) split(t *testing.T, prefix string) (kind, target, txn string) {
	t.Helper()
	rest, ok := strings.CutPrefix(r.Path, prefix)
	if !ok {
		t.Fatalf("path %q lacks prefix %q", r.Path, prefix)
	}
	parts := strings.Split(rest, "/")
	switch {
	case len(parts) == 3 && parts[0] == "send" && parts[1] == "m.room.message":
		return "send", "", parts[2]
	case len(parts) == 3 && parts[0] == "redact":
		return "redact", unescape(t, parts[1]), parts[2]
	}
	t.Fatalf("unexpected path %q", r.Path)
	return "", "", ""
}

func unescape(t *testing.T, s string) string {
	t.Helper()
	u, err := url.PathUnescape(s)
	if err != nil {
		t.Fatalf("unescape %q: %v", s, err)
	}
	return u
}

// reply is a scripted answer.
type reply struct {
	status int // 200 if zero
	body   string
	header map[string]string
}

// fakeHS is a scripted homeserver. Unscripted calls succeed: a send
// returns event IDs $ev900, $ev901, …; a redact returns a redaction ID.
type fakeHS struct {
	t   *testing.T
	srv *httptest.Server

	mu      sync.Mutex
	reqs    []request
	replies []reply
	next    int
}

func newFakeHS(t *testing.T) *fakeHS {
	t.Helper()
	f := &fakeHS{t: t, next: 900}
	f.srv = httptest.NewUnstartedServer(http.HandlerFunc(f.serve))
	f.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	f.srv.StartTLS()
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeHS) script(rs ...reply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replies = append(f.replies, rs...)
}

func (f *fakeHS) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	req := request{
		Method: r.Method, Path: r.URL.EscapedPath(), RawQuery: r.URL.RawQuery,
		Auth: r.Header.Get("Authorization"), UA: r.Header.Get("User-Agent"),
		ContentType: r.Header.Get("Content-Type"), RawBody: string(raw),
	}
	if err := json.Unmarshal(raw, &req.Body); err != nil {
		f.t.Errorf("request body is not JSON: %v", err)
	}
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	var rep *reply
	if len(f.replies) > 0 {
		rep = &f.replies[0]
		f.replies = f.replies[1:]
	}
	id := f.next
	if rep == nil {
		f.next++
	}
	f.mu.Unlock()
	if rep == nil {
		rep = &reply{body: `{"event_id":"$ev` + strconv.Itoa(id) + `"}`}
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

func (f *fakeHS) got() []request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]request(nil), f.reqs...)
}

// mxErr is a Matrix error whose "error" text echoes the token, so the
// token tests catch any error that keeps the response text.
func mxErr(status int, code string) reply {
	return reply{status: status, body: fmt.Sprintf(`{"errcode":%q,"error":"echo syt_SECRETTOKEN_abc123"}`, code)}
}

// roomPrefix is the escaped room path the fake sees for room.
func roomPrefix(room string) string {
	return "/hs/_matrix/client/v3/rooms/" + escapedRoom(room) + "/"
}

func escapedRoom(room string) string {
	return strings.NewReplacer("!", "%21", "/", "%2F", "?", "%3F", "#", "%23", "%", "%25").Replace(room)
}

func newTestSink(t *testing.T, f *fakeHS, room string) *chat.Sink {
	t.Helper()
	cfg := Config{HomeserverURL: f.srv.URL + "/hs/", RoomID: room, AccessToken: testToken}
	s, err := New(cfg, Options{HTTPClient: f.srv.Client()})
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

func checkCommon(t *testing.T, r request) {
	t.Helper()
	if r.Method != http.MethodPut {
		t.Errorf("method %s", r.Method)
	}
	if r.Auth != "Bearer "+testToken {
		t.Errorf("Authorization %q", r.Auth)
	}
	if r.UA != UserAgent || r.ContentType != "application/json" || r.RawQuery != "" {
		t.Errorf("UA %q, Content-Type %q, query %q", r.UA, r.ContentType, r.RawQuery)
	}
}

func str(m map[string]any, k string) string { s, _ := m[k].(string); return s }

func obj(m map[string]any, k string) map[string]any { o, _ := m[k].(map[string]any); return o }

func emptyMentions(t *testing.T, m map[string]any, where string) {
	t.Helper()
	mm, ok := m["m.mentions"].(map[string]any)
	if !ok || len(mm) != 0 {
		t.Errorf("%s: m.mentions = %v", where, m["m.mentions"])
	}
}

func TestCallsAndEventShapes(t *testing.T) {
	for _, room := range []string{testRoom, "!a/b?c#d%e:example.org"} {
		t.Run(room, func(t *testing.T) {
			f := newFakeHS(t)
			s := newTestSink(t, f, room)
			ctx := context.Background()
			pre := roomPrefix(room)

			loud, err := s.Open(ctx, issue(), true)
			if err != nil || loud != "$ev900" {
				t.Fatalf("Open loud = %q, %v", loud, err)
			}
			silent, err := s.Open(ctx, issue(), false)
			if err != nil || silent != "$ev901" {
				t.Fatalf("Open silent = %q, %v", silent, err)
			}
			if id, err := s.Update(ctx, loud, issue(), false); err != nil || id != loud {
				t.Fatalf("Update = %q, %v", id, err)
			}
			esc, err := s.Update(ctx, silent, issue(), true)
			if err != nil || esc != "$ev903" {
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
				kind, target, msgType string
			}
			wants := []want{
				{"send", "", msgTypeText},
				{"send", "", msgTypeNotice},
				{"send", "", "edit"},
				{"send", "", msgTypeText},
				{"redact", "$ev901", ""},
				{"redact", "$ev900", ""},
				{"send", "", msgTypeText},
			}
			if len(reqs) != len(wants) {
				t.Fatalf("got %d requests, want %d: %+v", len(reqs), len(wants), reqs)
			}
			txns := map[string]bool{}
			for i, w := range wants {
				r := reqs[i]
				checkCommon(t, r)
				kind, target, txn := r.split(t, pre)
				if kind != w.kind || target != w.target {
					t.Errorf("request %d = %s %s, want %s %s (%s)", i, kind, target, w.kind, w.target, r.Path)
				}
				if len(txn) < 22 || txns[txn] {
					t.Errorf("request %d: txn %q short or reused", i, txn)
				}
				txns[txn] = true
				switch w.msgType {
				case "":
					if len(r.Body) != 0 {
						t.Errorf("redact body = %s", r.RawBody)
					}
				case "edit":
					checkEdit(t, r.Body, string(loud))
				default:
					label := "🔴 CRITICAL"
					if i == 6 {
						label = "🧪 TEST"
					}
					if str(r.Body, "msgtype") != w.msgType || str(r.Body, "format") != formatHTML ||
						!strings.HasPrefix(str(r.Body, "body"), label+"\n") ||
						!strings.HasPrefix(str(r.Body, "formatted_body"), "<b>"+label+"</b>") {
						t.Errorf("request %d body = %s", i, r.RawBody)
					}
					if _, ok := r.Body["m.relates_to"]; ok {
						t.Errorf("request %d: post has m.relates_to", i)
					}
					emptyMentions(t, r.Body, "post")
				}
			}
			if b := str(reqs[6].Body, "body"); !strings.Contains(b, chat.TestTitle) {
				t.Errorf("test body = %q", b)
			}
		})
	}
}

func checkEdit(t *testing.T, b map[string]any, original string) {
	t.Helper()
	nc := obj(b, "m.new_content")
	rel := obj(b, "m.relates_to")
	if str(b, "msgtype") != msgTypeNotice || str(nc, "msgtype") != msgTypeNotice {
		t.Errorf("edit msgtypes %q / %q", str(b, "msgtype"), str(nc, "msgtype"))
	}
	if str(rel, "rel_type") != "m.replace" || str(rel, "event_id") != original || len(rel) != 2 {
		t.Errorf("m.relates_to = %v", rel)
	}
	if str(b, "body") != "* "+str(nc, "body") || str(b, "formatted_body") != "* "+str(nc, "formatted_body") {
		t.Errorf("fallback does not match new content: %v", b)
	}
	if str(nc, "format") != formatHTML || str(b, "format") != formatHTML || !strings.HasPrefix(str(nc, "body"), "🔴 CRITICAL") {
		t.Errorf("new content = %v", nc)
	}
	if _, ok := nc["m.relates_to"]; ok {
		t.Error("m.new_content has m.relates_to")
	}
	emptyMentions(t, b, "edit")
	emptyMentions(t, nc, "m.new_content")
}

func TestEditAlwaysTargetsOriginal(t *testing.T) {
	f := newFakeHS(t)
	s := newTestSink(t, f, testRoom)
	ctx := context.Background()
	id, err := s.Open(ctx, issue(), false)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		got, err := s.Update(ctx, id, issue(), false)
		if err != nil || got != id {
			t.Fatalf("Update %d = %q, %v", i, got, err)
		}
	}
	for _, r := range f.got()[1:] {
		if e := str(obj(r.Body, "m.relates_to"), "event_id"); e != string(id) {
			t.Errorf("edit refers to %q, want %q", e, id)
		}
	}
}

func TestEditPaths(t *testing.T) {
	ctx := context.Background()
	pre := roomPrefix(testRoom)

	// Unknown event: a fresh silent post.
	f := newFakeHS(t)
	s := newTestSink(t, f, testRoom)
	f.script(mxErr(404, "M_NOT_FOUND"))
	id, err := s.Update(ctx, "$old", issue(), false)
	if err != nil || id != "$ev900" {
		t.Fatalf("gone: Update = %q, %v", id, err)
	}
	if r := f.got(); len(r) != 2 || str(r[1].Body, "msgtype") != msgTypeNotice || r[1].Body["m.relates_to"] != nil {
		t.Fatalf("gone: requests %+v", r)
	}

	// Edit forbidden (power levels): silent replace, old event redacted.
	f = newFakeHS(t)
	s = newTestSink(t, f, testRoom)
	f.script(mxErr(403, "M_FORBIDDEN"))
	id, err = s.Update(ctx, "$old", issue(), false)
	if err != nil || id != "$ev900" {
		t.Fatalf("refused: Update = %q, %v", id, err)
	}
	r := f.got()
	if len(r) != 3 || str(r[1].Body, "msgtype") != msgTypeNotice {
		t.Fatalf("refused: requests %+v", r)
	}
	if kind, target, _ := r[2].split(t, pre); kind != "redact" || target != "$old" {
		t.Fatalf("refused: third request %s %s", kind, target)
	}

	// Revoked token: returned, nothing posted.
	f = newFakeHS(t)
	s = newTestSink(t, f, testRoom)
	f.script(mxErr(401, "M_UNKNOWN_TOKEN"))
	if _, err := s.Update(ctx, "$old", issue(), false); !sink.IsTargetGone(err) || sink.ErrorKindOf(err) != api.SinkAuthFailed {
		t.Fatalf("401: Update err = %v", err)
	}
	if r := f.got(); len(r) != 1 {
		t.Fatalf("401: %d requests", len(r))
	}

	// Escalation whose redaction fails temporarily: rolled back.
	f = newFakeHS(t)
	s = newTestSink(t, f, testRoom)
	f.script(reply{body: `{"event_id":"$new"}`}, reply{status: 503})
	if id, err := s.Update(ctx, "$old", issue(), true); !sink.IsUnavailable(err) || id != "" {
		t.Fatalf("rollback: Update = %q, %v", id, err)
	}
	r = f.got()
	if len(r) != 3 {
		t.Fatalf("rollback: requests %+v", r)
	}
	if kind, target, _ := r[2].split(t, pre); kind != "redact" || target != "$new" {
		t.Fatalf("rollback: third request %s %s", kind, target)
	}
}

func TestResolvePaths(t *testing.T) {
	ctx := context.Background()

	// Already gone.
	f := newFakeHS(t)
	s := newTestSink(t, f, testRoom)
	f.script(mxErr(404, "M_NOT_FOUND"))
	if err := s.Resolve(ctx, "$old", resolvedIssue()); err != nil {
		t.Fatalf("gone: %v", err)
	}

	// Redaction forbidden: edited to the resolved card.
	f = newFakeHS(t)
	s = newTestSink(t, f, testRoom)
	f.script(mxErr(403, "M_FORBIDDEN"))
	if err := s.Resolve(ctx, "$old", resolvedIssue()); err != nil {
		t.Fatalf("refused: %v", err)
	}
	r := f.got()
	if len(r) != 2 || !strings.HasPrefix(str(obj(r[1].Body, "m.new_content"), "body"), "✅ RESOLVED") ||
		str(obj(r[1].Body, "m.relates_to"), "event_id") != "$old" {
		t.Fatalf("refused: requests %+v", r)
	}

	// Redaction and fallback edit both forbidden: permanent error.
	f = newFakeHS(t)
	s = newTestSink(t, f, testRoom)
	f.script(mxErr(403, "M_FORBIDDEN"), mxErr(403, "M_FORBIDDEN"))
	if err := s.Resolve(ctx, "$old", resolvedIssue()); !sink.IsPermanent(err) || sink.IsTargetGone(err) {
		t.Fatalf("refused twice: %v", err)
	}

	// 502: returned, no fallback.
	f = newFakeHS(t)
	s = newTestSink(t, f, testRoom)
	f.script(reply{status: 502, body: "<html>bad gateway</html>"})
	err := s.Resolve(ctx, "$old", resolvedIssue())
	if !sink.IsUnavailable(err) || sink.IsPermanent(err) || sink.ErrorKindOf(err) != api.SinkServerError {
		t.Fatalf("502: %v", err)
	}
	if len(f.got()) != 1 {
		t.Fatal("502: a fallback edit ran")
	}

	// Revoked token: returned, no fallback.
	f = newFakeHS(t)
	s = newTestSink(t, f, testRoom)
	f.script(mxErr(401, "M_MISSING_TOKEN"))
	if err := s.Resolve(ctx, "$old", resolvedIssue()); !sink.IsTargetGone(err) || len(f.got()) != 1 {
		t.Fatalf("401: %v, %d requests", err, len(f.got()))
	}

	// A redaction answers 200 with the redaction's own event ID; that ID
	// is not the message's and is ignored.
	f = newFakeHS(t)
	s = newTestSink(t, f, testRoom)
	f.script(reply{body: `{"event_id":"$redaction"}`})
	if err := s.Resolve(ctx, "$old", resolvedIssue()); err != nil {
		t.Fatalf("200: %v", err)
	}
	// An empty 200 is fine for a redaction and an edit.
	f = newFakeHS(t)
	s = newTestSink(t, f, testRoom)
	f.script(reply{body: "{}"}, reply{body: "{}"})
	if _, err := s.Update(ctx, "$old", issue(), false); err != nil {
		t.Fatalf("edit {}: %v", err)
	}
	if err := s.Resolve(ctx, "$old", resolvedIssue()); err != nil {
		t.Fatalf("redact {}: %v", err)
	}
}

func TestRateLimit(t *testing.T) {
	cases := []struct {
		name string
		rep  reply
		hold time.Duration
	}{
		{"header wins", reply{status: 429, body: `{"errcode":"M_LIMIT_EXCEEDED","retry_after_ms":9000}`, header: map[string]string{"Retry-After": "2"}}, 2 * time.Second},
		{"json only", reply{status: 429, body: `{"errcode":"M_LIMIT_EXCEEDED","retry_after_ms":1500}`}, 1500 * time.Millisecond},
		{"bad header, json", reply{status: 429, body: `{"errcode":"M_LIMIT_EXCEEDED","retry_after_ms":700}`, header: map[string]string{"Retry-After": "soon"}}, 700 * time.Millisecond},
		{"capped header", reply{status: 429, header: map[string]string{"Retry-After": "999999999999"}}, MaxRetryAfter},
		{"capped json", reply{status: 429, body: `{"retry_after_ms":9223372036854775807}`}, MaxRetryAfter},
		{"negative json", reply{status: 429, body: `{"retry_after_ms":-5}`}, 0},
		{"none", reply{status: 429, body: `{"errcode":"M_LIMIT_EXCEEDED"}`}, 0},
		{"not json", reply{status: 429, body: "slow down"}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHS(t)
			s := newTestSink(t, f, testRoom)
			f.script(tc.rep)
			_, err := s.Open(context.Background(), issue(), true)
			if !sink.IsRateLimited(err) || !sink.IsUnavailable(err) || sink.IsPermanent(err) {
				t.Fatalf("err = %v", err)
			}
			d, ok := sink.RetryAfter(err)
			if d != tc.hold || ok != (tc.hold > 0) {
				t.Fatalf("RetryAfter = %v, %t; want %v", d, ok, tc.hold)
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
	if d := parseRetryAfter(now.Add(30*time.Hour).Format(http.TimeFormat), now); d != MaxRetryAfter {
		t.Fatalf("far date = %v", d)
	}
	for _, v := range []string{"", "-1", "0", "1.5", "soon", now.Add(-time.Minute).Format(http.TimeFormat)} {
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
		code       string
		unreadable bool
		perm       bool
		targetGone bool
		sentinel   error
		kind       api.SinkErrorKind
	}{
		{OpPost, 401, "M_UNKNOWN_TOKEN", false, true, true, nil, api.SinkAuthFailed},
		{OpPost, 401, "M_MISSING_TOKEN", false, true, true, nil, api.SinkAuthFailed},
		{OpEdit, 401, "M_UNKNOWN_TOKEN", false, true, true, nil, api.SinkAuthFailed},
		{OpDelete, 401, "", false, true, true, nil, api.SinkAuthFailed},
		{OpPost, 403, "M_FORBIDDEN", false, true, true, nil, api.SinkAuthFailed},
		{OpEdit, 403, "M_FORBIDDEN", false, true, false, refused, api.SinkAuthFailed},
		{OpDelete, 403, "M_FORBIDDEN", false, true, false, refused, api.SinkAuthFailed},
		{OpPost, 404, "M_NOT_FOUND", false, true, true, nil, api.SinkNotFound},
		{OpPost, 404, "M_UNRECOGNIZED", false, true, false, nil, api.SinkNotFound},
		{OpEdit, 404, "M_NOT_FOUND", false, true, false, gone, api.SinkNotFound},
		{OpDelete, 404, "M_NOT_FOUND", false, true, false, gone, api.SinkNotFound},
		{OpDelete, 404, "", false, true, false, nil, api.SinkNotFound},
		{OpPost, 413, "M_TOO_LARGE", false, true, false, nil, api.SinkRejected},
		{OpPost, 400, "M_BAD_JSON", false, true, false, nil, api.SinkRejected},
		{OpPost, 400, "M_NOT_JSON", false, true, false, nil, api.SinkRejected},
		{OpEdit, 400, "M_INVALID_PARAM", false, true, false, nil, api.SinkRejected},
		{OpPost, 302, "", false, true, false, nil, api.SinkRejected},
		{OpPost, 408, "", false, false, false, nil, api.SinkTimeout},
		{OpPost, 429, "M_LIMIT_EXCEEDED", false, false, false, nil, api.SinkRateLimited},
		{OpPost, 500, "M_UNKNOWN", false, false, false, nil, api.SinkServerError},
		{OpDelete, 502, "", false, false, false, nil, api.SinkServerError},
		{OpPost, 200, "", true, false, false, nil, api.SinkServerError},
	}
	for _, tc := range cases {
		e := &APIError{Op: tc.op, Status: tc.status, ErrCode: tc.code, Unreadable: tc.unreadable}
		var err error = fmt.Errorf("wrapped: %w", e)
		name := fmt.Sprintf("%s %d/%s", tc.op, tc.status, tc.code)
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

func TestErrcodeKeptOnlyIfWellFormed(t *testing.T) {
	for body, want := range map[string]string{
		`{"errcode":"M_FORBIDDEN","error":"x"}`:           "M_FORBIDDEN",
		`{"errcode":"M_forbidden"}`:                       "",
		`{"errcode":"IO_ELEMENT_CUSTOM"}`:                 "",
		`{"errcode":"M_SECRETTOKEN syt_abc"}`:             "",
		`{"errcode":"M_` + strings.Repeat("A", 65) + `"}`: "",
		`not json`: "",
	} {
		f := newFakeHS(t)
		s := newTestSink(t, f, testRoom)
		f.script(reply{status: 400, body: body})
		_, err := s.Open(context.Background(), issue(), true)
		var ae *APIError
		if !errors.As(err, &ae) || ae.ErrCode != want {
			t.Errorf("body %s: errcode %+v, want %q", body, ae, want)
		}
	}
}

func TestPostReplyWithoutEventID(t *testing.T) {
	for _, body := range []string{`{"event_id":""}`, `{"event_id":"ev1"}`, `{"event_id":"$a b"}`, `{"event_id":1}`, `not json`, `{}`, `{"event_id":"$` + strings.Repeat("x", 255) + `"}`} {
		f := newFakeHS(t)
		s := newTestSink(t, f, testRoom)
		f.script(reply{body: body})
		_, err := s.Open(context.Background(), issue(), true)
		if !sink.IsUnavailable(err) || sink.ErrorKindOf(err) != api.SinkServerError {
			t.Errorf("reply %s: %v (%s)", body, err, sink.ErrorKindOf(err))
		}
	}
}

func TestRedirectNotFollowed(t *testing.T) {
	f := newFakeHS(t)
	s := newTestSink(t, f, testRoom)
	f.script(reply{status: 307, header: map[string]string{"Location": f.srv.URL + "/elsewhere"}})
	_, err := s.Open(context.Background(), issue(), true)
	if !sink.IsPermanent(err) || sink.ErrorKindOf(err) != api.SinkRejected {
		t.Fatalf("err = %v", err)
	}
	if n := len(f.got()); n != 1 {
		t.Fatalf("%d requests, want 1", n)
	}
}

func TestTransportErrors(t *testing.T) {
	f := newFakeHS(t)
	s := newTestSink(t, f, testRoom)
	f.srv.Close()
	_, err := s.Open(context.Background(), issue(), true)
	if !sink.IsUnavailable(err) || sink.IsPermanent(err) || sink.ErrorKindOf(err) != api.SinkUnreachable {
		t.Fatalf("closed server: %v (%s)", err, sink.ErrorKindOf(err))
	}

	// An untrusted certificate is permanent and a TLS error.
	g := newFakeHS(t)
	s2, err := New(Config{HomeserverURL: g.srv.URL, RoomID: testRoom, AccessToken: testToken}, Options{HTTPClient: &http.Client{}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s2.Open(context.Background(), issue(), true)
	if !sink.IsPermanent(err) || sink.ErrorKindOf(err) != api.SinkTLSError {
		t.Fatalf("bad certificate: %v (%s)", err, sink.ErrorKindOf(err))
	}

	// A cancellation is not unavailability.
	h := newFakeHS(t)
	s3 := newTestSink(t, h, testRoom)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = s3.Open(ctx, issue(), true)
	if !errors.Is(err, context.Canceled) || sink.IsUnavailable(err) {
		t.Fatalf("cancelled: %v", err)
	}
}

func TestPlainHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"event_id":"$x"}`)
	}))
	defer srv.Close()
	cfg := Config{HomeserverURL: srv.URL, RoomID: testRoom, AccessToken: testToken}
	if _, err := New(cfg, Options{HTTPClient: srv.Client()}); err == nil {
		t.Fatal("http homeserver accepted without AllowPlainHTTP")
	}
	s, err := New(cfg, Options{HTTPClient: srv.Client(), AllowPlainHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	if id, err := s.Open(context.Background(), issue(), false); err != nil || id != "$x" {
		t.Fatalf("Open = %q, %v", id, err)
	}
}

// TestErrorsNeverLeakToken provokes every error path and checks that no
// error text contains the token or the homeserver URL.
func TestErrorsNeverLeakToken(t *testing.T) {
	replies := []reply{
		mxErr(400, "M_BAD_JSON"), mxErr(401, "M_UNKNOWN_TOKEN"), mxErr(403, "M_FORBIDDEN"), mxErr(404, "M_NOT_FOUND"),
		mxErr(413, "M_TOO_LARGE"), {status: 429, body: `{"errcode":"M_LIMIT_EXCEEDED","error":"syt_SECRETTOKEN_abc123","retry_after_ms":1}`},
		{status: 500, body: "syt_SECRETTOKEN_abc123"}, {status: 302, header: map[string]string{"Location": "/SECRETTOKEN"}},
		{body: `{"event_id":"SECRETTOKEN"}`}, {body: "SECRETTOKEN"},
	}
	var hsURL string
	check := func(t *testing.T, err error) {
		t.Helper()
		if err == nil {
			t.Fatal("no error")
		}
		for _, s := range []string{err.Error(), fmt.Sprintf("%v", err), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err), fmt.Sprintf("%v", errors.Unwrap(err))} {
			if strings.Contains(s, "SECRET") || strings.Contains(s, hsURL) || strings.Contains(s, "/_matrix/") {
				t.Errorf("error leaks a secret or the URL: %s", s)
			}
		}
	}
	for _, rep := range replies {
		for _, op := range []string{"post", "edit", "delete"} {
			f := newFakeHS(t)
			hsURL = f.srv.URL
			s := newTestSink(t, f, testRoom)
			f.script(rep, rep, rep, rep)
			var err error
			switch op {
			case "post":
				_, err = s.Open(context.Background(), issue(), true)
			case "edit":
				_, err = s.Update(context.Background(), "$old", issue(), false)
			case "delete":
				err = s.Resolve(context.Background(), "$old", resolvedIssue())
			}
			if err != nil {
				check(t, err)
			}
		}
	}
	// Transport failure: the *url.Error would quote the URL.
	f := newFakeHS(t)
	hsURL = f.srv.URL
	s := newTestSink(t, f, testRoom)
	f.srv.Close()
	_, err := s.Open(context.Background(), issue(), true)
	check(t, err)
	// Timeout.
	g := newFakeHS(t)
	hsURL = g.srv.URL
	block := make(chan struct{})
	g.srv.Config.Handler = http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-block })
	defer close(block)
	s2, err := New(Config{HomeserverURL: g.srv.URL, RoomID: testRoom, AccessToken: testToken},
		Options{HTTPClient: g.srv.Client(), Timeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s2.Open(context.Background(), issue(), true)
	check(t, err)
	if sink.ErrorKindOf(err) != api.SinkTimeout {
		t.Errorf("timeout kind = %s", sink.ErrorKindOf(err))
	}
}

func TestNewValidation(t *testing.T) {
	client := &http.Client{}
	good := Config{HomeserverURL: "https://matrix.example.org", RoomID: testRoom, AccessToken: testToken}
	cases := []struct {
		name string
		cfg  Config
		opts Options
	}{
		{"no client", good, Options{}},
		{"bad config", Config{}, Options{HTTPClient: client}},
		{"alias", Config{HomeserverURL: good.HomeserverURL, RoomID: "#ops:example.org", AccessToken: testToken}, Options{HTTPClient: client}},
		{"negative timeout", good, Options{HTTPClient: client, Timeout: -1}},
	}
	for _, tc := range cases {
		if _, err := New(tc.cfg, tc.opts); err == nil {
			t.Errorf("%s: New succeeded", tc.name)
		}
	}
	p, err := newPlatform(Config{HomeserverURL: "https://example.org/matrix/", RoomID: testRoom, AccessToken: testToken}, Options{HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://example.org/matrix/_matrix/client/v3/rooms/%21AbCdEf:example.org"; p.roomURL != want {
		t.Fatalf("roomURL = %q", p.roomURL)
	}
	if client.CheckRedirect != nil {
		t.Fatal("New changed the caller's client")
	}
}

func TestInvalidMessageIDs(t *testing.T) {
	f := newFakeHS(t)
	s := newTestSink(t, f, testRoom)
	ctx := context.Background()
	for _, id := range []sink.MessageID{"", "$", "ev1", "!room:s", "$a b", "$a\n", "$\xff", sink.MessageID("$" + strings.Repeat("x", 255))} {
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

func TestEventIDEscapedInRedactPath(t *testing.T) {
	f := newFakeHS(t)
	s := newTestSink(t, f, testRoom)
	if err := s.Resolve(context.Background(), "$ab/c?d#e%f", resolvedIssue()); err != nil {
		t.Fatal(err)
	}
	r := f.got()
	if len(r) != 1 || !strings.Contains(r[0].Path, "/redact/$ab%2Fc%3Fd%23e%25f/") {
		t.Fatalf("path = %+v", r)
	}
}

func TestMentionsAndInjectionOnTheWire(t *testing.T) {
	f := newFakeHS(t)
	s := newTestSink(t, f, testRoom)
	is := issue()
	is.Title = `@room <script>x</script> <a href="javascript:alert(1)">y</a>`
	is.Detail = "@ROOM"
	ctx := context.Background()
	id, err := s.Open(ctx, is, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(ctx, id, is, false); err != nil {
		t.Fatal(err)
	}
	for _, r := range f.got() {
		for _, c := range []map[string]any{r.Body, obj(r.Body, "m.new_content")} {
			if c == nil {
				continue
			}
			emptyMentions(t, c, "event")
			for _, k := range []string{"body", "formatted_body"} {
				v := str(c, k)
				if strings.Contains(strings.ToLower(v), "@room") {
					t.Errorf("%s has a raw @room: %q", k, v)
				}
			}
			fb := str(c, "formatted_body")
			if strings.Contains(fb, "<script") || strings.Contains(fb, "<a href=\"javascript") {
				t.Errorf("formatted_body has markup from issue text: %q", fb)
			}
		}
	}
}
