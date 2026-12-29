package slack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
	"github.com/zeroaggro/zeroaggro/pkg/sink/chat"
)

// request is one request the fake Slack received.
type request struct {
	Method, Path, RawQuery string
	Auth, UA, ContentType  string
	// Body is the JSON body as a generic map, so tests see exactly the
	// fields sent.
	Body map[string]any
}

func (r request) str(k string) string {
	s, _ := r.Body[k].(string)
	return s
}

// reply is a scripted answer.
type reply struct {
	status int // 200 if zero
	body   string
	header map[string]string
}

// fakeSlack is a scripted Slack: the Web API under /api and incoming
// webhooks under /services. Unscripted calls succeed: a post returns
// sequential ts values from 1700000000.000900, update and delete answer ok,
// a webhook answers "ok".
type fakeSlack struct {
	t   *testing.T
	srv *httptest.Server

	mu      sync.Mutex
	reqs    []request
	replies []reply
	next    int
}

func newFakeSlack(t *testing.T) *fakeSlack {
	t.Helper()
	f := &fakeSlack{t: t, next: 900}
	f.srv = httptest.NewUnstartedServer(http.HandlerFunc(f.serve))
	// The bad-certificate test makes the server log a handshake error.
	f.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	f.srv.StartTLS()
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeSlack) apiURL() string { return f.srv.URL + "/api" }

func (f *fakeSlack) script(rs ...reply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replies = append(f.replies, rs...)
}

func ts(n int) string { return fmt.Sprintf("1700000000.%06d", n) }

func (f *fakeSlack) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	req := request{
		Method: r.Method, Path: r.URL.Path, RawQuery: r.URL.RawQuery,
		Auth: r.Header.Get("Authorization"), UA: r.Header.Get("User-Agent"),
		ContentType: r.Header.Get("Content-Type"),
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
	n := f.next
	if rep == nil && r.URL.Path == "/api/chat.postMessage" {
		f.next++
	}
	f.mu.Unlock()
	if rep == nil {
		switch {
		case strings.HasPrefix(r.URL.Path, "/services/"):
			rep = &reply{body: "ok"}
		case r.URL.Path == "/api/chat.postMessage":
			rep = &reply{body: `{"ok":true,"channel":"C0123ABCD45","ts":"` + ts(n) + `"}`}
		default:
			rep = &reply{body: `{"ok":true}`}
		}
	}
	for k, v := range rep.header {
		w.Header().Set(k, v)
	}
	status := rep.status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, rep.body)
}

func (f *fakeSlack) got() []request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]request(nil), f.reqs...)
}

// slackErr is an ok:false answer whose extra fields echo both secrets, so
// the secret tests catch any error that keeps the response text.
func slackErr(code string) reply {
	return reply{body: `{"ok":false,"error":"` + code + `","warning":"echo SECRETBOT ` + hookSecret + `"}`}
}

var (
	botCfg     = Config{Bot: &Bot{Token: botToken, ChannelID: channelID}}
	webhookCfg = Config{Webhook: &WebhookPath{Team: teamID, Hook: hookID, Secret: hookSecret}}
	hookPath   = "/services/" + teamID + "/" + hookID + "/" + hookSecret
)

func newTestSink(t *testing.T, f *fakeSlack, cfg Config) Sink {
	t.Helper()
	s, err := New(cfg, Options{HTTPClient: f.srv.Client(), APIBaseURL: f.apiURL(), HooksBaseURL: f.srv.URL})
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

func checkCommon(t *testing.T, r request, auth string) {
	t.Helper()
	if r.Method != http.MethodPost {
		t.Errorf("%s: method %s", r.Path, r.Method)
	}
	if r.UA != UserAgent {
		t.Errorf("%s: User-Agent %q", r.Path, r.UA)
	}
	if r.Auth != auth {
		t.Errorf("%s: Authorization %q, want %q", r.Path, r.Auth, auth)
	}
	if r.ContentType != "application/json; charset=utf-8" {
		t.Errorf("%s: Content-Type %q", r.Path, r.ContentType)
	}
	if r.RawQuery != "" {
		t.Errorf("%s: query %q", r.Path, r.RawQuery)
	}
}

func keys(m map[string]any) string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	// Small maps; a simple sort keeps the output stable.
	for i := range ks {
		for j := i + 1; j < len(ks); j++ {
			if ks[j] < ks[i] {
				ks[i], ks[j] = ks[j], ks[i]
			}
		}
	}
	return strings.Join(ks, ",")
}

func TestBotCalls(t *testing.T) {
	f := newFakeSlack(t)
	s := newTestSink(t, f, botCfg)
	ctx := context.Background()

	loud, err := s.Open(ctx, issue(), true)
	if err != nil || loud != sink.MessageID(ts(900)) {
		t.Fatalf("Open loud = %q, %v", loud, err)
	}
	silent, err := s.Open(ctx, issue(), false)
	if err != nil || silent != sink.MessageID(ts(901)) {
		t.Fatalf("Open silent = %q, %v", silent, err)
	}
	if id, err := s.Update(ctx, loud, issue(), false); err != nil || id != loud {
		t.Fatalf("Update = %q, %v", id, err)
	}
	esc, err := s.Update(ctx, silent, issue(), true)
	if err != nil || esc != sink.MessageID(ts(902)) {
		t.Fatalf("Update notify = %q, %v", esc, err)
	}
	if id, err := s.Refresh(ctx, esc, time.Now().Add(-1000*time.Hour), issue()); err != nil || id != esc {
		t.Fatalf("Refresh = %q, %v", id, err)
	}
	if err := s.Resolve(ctx, loud, resolvedIssue()); err != nil {
		t.Fatalf("Resolve = %v", err)
	}
	withdrawn := issue()
	if err := s.Resolve(ctx, esc, withdrawn); err != nil {
		t.Fatalf("withdrawal = %v", err)
	}
	if err := s.SendTest(ctx); err != nil {
		t.Fatalf("SendTest = %v", err)
	}

	type want struct {
		path, keys, ts string
	}
	const (
		post   = "blocks,channel,link_names,parse,text,unfurl_links,unfurl_media"
		update = "blocks,channel,link_names,parse,text,ts"
	)
	wants := []want{
		{"/api/chat.postMessage", post, ""},
		{"/api/chat.postMessage", post, ""}, // loud and silent look the same
		{"/api/chat.update", update, ts(900)},
		{"/api/chat.postMessage", post, ""},
		{"/api/chat.delete", "channel,ts", ts(901)},
		{"/api/chat.delete", "channel,ts", ts(900)},
		{"/api/chat.delete", "channel,ts", ts(902)},
		{"/api/chat.postMessage", post, ""},
	}
	reqs := f.got()
	if len(reqs) != len(wants) {
		t.Fatalf("got %d requests, want %d: %+v", len(reqs), len(wants), reqs)
	}
	for i, w := range wants {
		r := reqs[i]
		if r.Path != w.path || keys(r.Body) != w.keys {
			t.Errorf("request %d = %s {%s}, want %s {%s}", i, r.Path, keys(r.Body), w.path, w.keys)
		}
		if r.str("channel") != channelID {
			t.Errorf("request %d channel %q", i, r.str("channel"))
		}
		if r.str("ts") != w.ts {
			t.Errorf("request %d ts %q, want %q", i, r.str("ts"), w.ts)
		}
		if w.keys == post && (r.Body["unfurl_links"] != false || r.Body["unfurl_media"] != false) {
			t.Errorf("request %d unfurls: %v", i, r.Body)
		}
		if w.keys == post || w.keys == update {
			checkContent(t, r)
		}
		checkCommon(t, r, "Bearer "+botToken)
	}
	if c := reqs[0].str("text"); !strings.HasPrefix(c, "🔴 CRITICAL\nDisk full") {
		t.Errorf("post text = %q", c)
	}
	if c := reqs[7].str("text"); !strings.Contains(c, chat.TestTitle) {
		t.Errorf("test text = %q", c)
	}
}

// checkContent checks a post's or an edit's content keys: parse "none" and
// link_names false, sent explicitly, and one rich_text block beside the
// fallback text.
func checkContent(t *testing.T, r request) {
	t.Helper()
	if p, ok := r.Body["parse"].(string); !ok || p != "none" {
		t.Errorf("%s: parse = %#v, want \"none\"", r.Path, r.Body["parse"])
	}
	if l, ok := r.Body["link_names"].(bool); !ok || l {
		t.Errorf("%s: link_names = %#v, want false", r.Path, r.Body["link_names"])
	}
	checkBlocks(t, r)
}

// checkBlocks checks that r sends one rich_text block and a fallback text.
func checkBlocks(t *testing.T, r request) {
	t.Helper()
	bs, ok := r.Body["blocks"].([]any)
	if !ok || len(bs) != 1 {
		t.Fatalf("%s: blocks = %#v", r.Path, r.Body["blocks"])
	}
	if b, _ := bs[0].(map[string]any); b["type"] != "rich_text" {
		t.Errorf("%s: block = %#v", r.Path, bs[0])
	}
	if r.str("text") == "" {
		t.Errorf("%s: no fallback text", r.Path)
	}
}

func TestBotEditAndResolvePaths(t *testing.T) {
	ctx := context.Background()
	old := sink.MessageID(ts(77))

	t.Run("edit of a gone message re-posts", func(t *testing.T) {
		f := newFakeSlack(t)
		s := newTestSink(t, f, botCfg)
		f.script(slackErr("message_not_found"))
		id, err := s.Update(ctx, old, issue(), false)
		if err != nil || id != sink.MessageID(ts(900)) {
			t.Fatalf("Update = %q, %v", id, err)
		}
		if p := paths(f.got()); p != "chat.update chat.postMessage" {
			t.Fatalf("calls = %s", p)
		}
	})
	for _, code := range []string{"cant_update_message", "edit_window_closed"} {
		t.Run("refused edit replaces: "+code, func(t *testing.T) {
			f := newFakeSlack(t)
			s := newTestSink(t, f, botCfg)
			f.script(slackErr(code))
			id, err := s.Update(ctx, old, issue(), false)
			if err != nil || id != sink.MessageID(ts(900)) {
				t.Fatalf("Update = %q, %v", id, err)
			}
			if p := paths(f.got()); p != "chat.update chat.postMessage chat.delete" {
				t.Fatalf("calls = %s", p)
			}
		})
	}
	t.Run("target gone on edit is returned", func(t *testing.T) {
		f := newFakeSlack(t)
		s := newTestSink(t, f, botCfg)
		f.script(slackErr("channel_not_found"))
		if _, err := s.Update(ctx, old, issue(), false); !sink.IsTargetGone(err) {
			t.Fatalf("Update = %v", err)
		}
		if n := len(f.got()); n != 1 {
			t.Fatalf("%d calls", n)
		}
	})
	t.Run("resolve of a gone message is done", func(t *testing.T) {
		f := newFakeSlack(t)
		s := newTestSink(t, f, botCfg)
		f.script(slackErr("message_not_found"))
		if err := s.Resolve(ctx, old, resolvedIssue()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("refused delete edits to resolved", func(t *testing.T) {
		f := newFakeSlack(t)
		s := newTestSink(t, f, botCfg)
		f.script(slackErr("cant_delete_message"))
		if err := s.Resolve(ctx, old, resolvedIssue()); err != nil {
			t.Fatal(err)
		}
		reqs := f.got()
		if p := paths(reqs); p != "chat.delete chat.update" {
			t.Fatalf("calls = %s", p)
		}
		if txt := reqs[1].str("text"); !strings.HasPrefix(txt, "✅ RESOLVED\nDisk full") || reqs[1].str("ts") != string(old) {
			t.Fatalf("fallback edit = %+v", reqs[1].Body)
		}
		checkContent(t, reqs[1])
	})
	t.Run("escalation rolls back on a temporary delete failure", func(t *testing.T) {
		f := newFakeSlack(t)
		s := newTestSink(t, f, botCfg)
		f.script(reply{body: `{"ok":true,"ts":"` + ts(5) + `"}`}, reply{status: 503, body: "busy"})
		id, err := s.Update(ctx, old, issue(), true)
		if err == nil || id != "" || !sink.IsUnavailable(err) {
			t.Fatalf("Update = %q, %v", id, err)
		}
		reqs := f.got()
		if p := paths(reqs); p != "chat.postMessage chat.delete chat.delete" || reqs[2].str("ts") != ts(5) {
			t.Fatalf("calls = %s, rollback ts %q", p, reqs[2].str("ts"))
		}
	})
}

func paths(reqs []request) string {
	var p []string
	for _, r := range reqs {
		p = append(p, strings.TrimPrefix(r.Path, "/api/"))
	}
	return strings.Join(p, " ")
}

func TestWebhookCalls(t *testing.T) {
	f := newFakeSlack(t)
	s := newTestSink(t, f, webhookCfg)
	ctx := context.Background()

	id, err := s.Open(ctx, issue(), true)
	if err != nil || id != Posted {
		t.Fatalf("Open = %q, %v", id, err)
	}
	if id, err := s.Update(ctx, Posted, issue(), false); err != nil || id != Posted {
		t.Fatalf("Update = %q, %v", id, err)
	}
	if id, err := s.Refresh(ctx, Posted, time.Now().Add(-1000*time.Hour), issue()); err != nil || id != Posted {
		t.Fatalf("Refresh = %q, %v", id, err)
	}
	if n := len(f.got()); n != 1 {
		t.Fatalf("Update without notify or Refresh made a call: %d requests", n)
	}
	if id, err := s.Update(ctx, Posted, issue(), true); err != nil || id != Posted {
		t.Fatalf("Update notify = %q, %v", id, err)
	}
	if err := s.Resolve(ctx, Posted, issue()); err != nil { // withdrawal
		t.Fatalf("withdrawal = %v", err)
	}
	if n := len(f.got()); n != 2 {
		t.Fatalf("a withdrawal made a call: %d requests", n)
	}
	if err := s.Resolve(ctx, Posted, resolvedIssue()); err != nil {
		t.Fatalf("Resolve = %v", err)
	}
	if err := s.SendTest(ctx); err != nil {
		t.Fatalf("SendTest = %v", err)
	}

	reqs := f.got()
	if len(reqs) != 4 {
		t.Fatalf("%d requests", len(reqs))
	}
	texts := []string{"🔴 CRITICAL\nDisk full", "🔴 CRITICAL\nDisk full", "✅ RESOLVED\nDisk full\ns", "🧪 TEST"}
	for i, r := range reqs {
		checkBlocks(t, r)
		// Slack documents neither parse nor link_names for webhooks.
		if r.Path != hookPath || keys(r.Body) != "blocks,text,unfurl_links,unfurl_media" {
			t.Errorf("request %d = %s {%s}", i, r.Path, keys(r.Body))
		}
		if r.Body["unfurl_links"] != false || r.Body["unfurl_media"] != false {
			t.Errorf("request %d unfurls: %v", i, r.Body)
		}
		if !strings.HasPrefix(r.str("text"), texts[i]) {
			t.Errorf("request %d text = %q, want prefix %q", i, r.str("text"), texts[i])
		}
		checkCommon(t, r, "")
	}
}

func TestInvalidMessageIDs(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		cfg Config
		ids []sink.MessageID
	}{
		{botCfg, []sink.MessageID{"", Posted, "1", "1.", ".1", "a.b", "1.1.1", "1234567890123.1", "1.1234567890", " 1.1"}},
		{webhookCfg, []sink.MessageID{"", "POSTED", "posted ", sink.MessageID(ts(1))}},
	}
	for _, tc := range cases {
		f := newFakeSlack(t)
		s := newTestSink(t, f, tc.cfg)
		for _, id := range tc.ids {
			for _, notify := range []bool{false, true} {
				if _, err := s.Update(ctx, id, issue(), notify); !errors.Is(err, sink.ErrInvalidMessageID) {
					t.Errorf("Update(%q) = %v", id, err)
				}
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
}

type outcome struct {
	kind                                  api.SinkErrorKind
	permanent, unavailable, gone, limited bool
	messageGone, refused                  bool
}

func outcomeOf(err error) outcome {
	return outcome{
		kind: sink.ErrorKindOf(err), permanent: sink.IsPermanent(err), unavailable: sink.IsUnavailable(err),
		gone: sink.IsTargetGone(err), limited: sink.IsRateLimited(err),
		messageGone: errors.Is(err, chat.ErrMessageGone), refused: errors.Is(err, chat.ErrRefused),
	}
}

var (
	authGone     = outcome{kind: api.SinkAuthFailed, permanent: true, gone: true}
	notFoundGone = outcome{kind: api.SinkNotFound, permanent: true, gone: true}
	rejected     = outcome{kind: api.SinkRejected, permanent: true}
	serverErr    = outcome{kind: api.SinkServerError, unavailable: true}
	rateLimited  = outcome{kind: api.SinkRateLimited, unavailable: true, limited: true}
)

func TestBotErrorTable(t *testing.T) {
	cases := []struct {
		rep  reply
		op   Op
		want outcome
	}{
		{slackErr("invalid_auth"), OpPost, authGone},
		{slackErr("not_authed"), OpPost, authGone},
		{slackErr("account_inactive"), OpPost, authGone},
		{slackErr("token_revoked"), OpUpdate, authGone},
		{slackErr("token_expired"), OpDelete, authGone},
		{slackErr("missing_scope"), OpPost, authGone},
		{slackErr("no_permission"), OpPost, authGone},
		{slackErr("team_access_not_granted"), OpPost, authGone},
		{slackErr("ekm_access_denied"), OpPost, authGone},
		{slackErr("not_in_channel"), OpPost, authGone},
		{slackErr("access_denied"), OpPost, authGone},
		{slackErr("accesslimited"), OpDelete, authGone},
		{slackErr("not_allowed_token_type"), OpPost, authGone},
		{slackErr("enterprise_is_restricted"), OpUpdate, authGone},
		{slackErr("two_factor_setup_required"), OpPost, authGone},
		{slackErr("app_access_restricted"), OpPost, authGone},
		{slackErr("messages_tab_disabled"), OpPost, authGone},
		{slackErr("restricted_action"), OpPost, authGone},
		{slackErr("restricted_action_read_only_channel"), OpPost, authGone},
		{slackErr("restricted_action_thread_only_channel"), OpPost, authGone},
		{slackErr("invalid_channel_id"), OpUpdate, notFoundGone},
		{slackErr("invalid_channel_id"), OpDelete, notFoundGone},
		{slackErr("team_not_found"), OpPost, notFoundGone},
		{slackErr("block_mismatch"), OpUpdate, outcome{kind: api.SinkRejected, permanent: true, refused: true}},
		{slackErr("channel_not_found"), OpPost, notFoundGone},
		{slackErr("is_archived"), OpUpdate, notFoundGone},
		{slackErr("is_inactive"), OpPost, notFoundGone},
		{slackErr("message_not_found"), OpUpdate, outcome{kind: api.SinkNotFound, permanent: true, messageGone: true}},
		{slackErr("message_not_found"), OpDelete, outcome{kind: api.SinkNotFound, permanent: true, messageGone: true}},
		{slackErr("cant_update_message"), OpUpdate, outcome{kind: api.SinkRejected, permanent: true, refused: true}},
		{slackErr("edit_window_closed"), OpUpdate, outcome{kind: api.SinkRejected, permanent: true, refused: true}},
		{slackErr("cant_delete_message"), OpDelete, outcome{kind: api.SinkRejected, permanent: true, refused: true}},
		{slackErr("ratelimited"), OpPost, rateLimited},
		{slackErr("rate_limited"), OpPost, rateLimited},
		{slackErr("message_limit_exceeded"), OpPost, rateLimited},
		{reply{status: 429, body: `{"ok":false,"error":"ratelimited"}`}, OpPost, rateLimited},
		{reply{status: 429}, OpUpdate, rateLimited},
		{slackErr("internal_error"), OpPost, serverErr},
		{slackErr("fatal_error"), OpPost, serverErr},
		{slackErr("service_unavailable"), OpPost, serverErr},
		{slackErr("request_timeout"), OpPost, serverErr},
		{slackErr("team_added_to_org"), OpPost, serverErr},
		{slackErr("team_added_to_org"), OpDelete, serverErr},
		{slackErr("org_login_required"), OpPost, serverErr},
		{slackErr("update_failed"), OpUpdate, serverErr},
		{slackErr("external_channel_migrating"), OpUpdate, serverErr},
		{reply{status: 500, body: "oops"}, OpPost, serverErr},
		{reply{status: 502}, OpDelete, serverErr},
		{reply{status: 408}, OpPost, outcome{kind: api.SinkTimeout, unavailable: true}},
		{reply{body: "<html>not json"}, OpPost, serverErr},
		{reply{body: `{"error":"x"}`}, OpPost, serverErr},         // no "ok"
		{reply{body: `{"ok":true}`}, OpPost, serverErr},           // post without ts
		{reply{body: `{"ok":true,"ts":"12"}`}, OpPost, serverErr}, // malformed ts
		{reply{body: `{"ok":true,"ts":"1.1 SECRETBOT"}`}, OpPost, serverErr},
		{slackErr("msg_too_long"), OpPost, rejected},
		{slackErr("invalid_blocks"), OpPost, rejected},
		{slackErr("no_text"), OpUpdate, rejected},
		{slackErr("invalid_arguments"), OpPost, rejected},
		{slackErr("posting_to_channel_denied"), OpPost, rejected},
		{slackErr("some_new_error"), OpPost, rejected},
		{slackErr("Weird Text!"), OpPost, rejected},
		{reply{body: `{"ok":false}`}, OpPost, rejected},
		{reply{status: 404, body: "no such path"}, OpPost, rejected},
		{reply{status: 400, body: `{"ok":false,"error":"invalid_auth"}`}, OpPost, authGone},
	}
	for i, tc := range cases {
		f := newFakeSlack(t)
		s := newTestSink(t, f, botCfg)
		// Edits and deletes go to the platform directly: the engine absorbs
		// some of their errors (it re-posts or falls back).
		var err error
		p := botPlatformFor(t, f)
		f.script(tc.rep)
		switch tc.op {
		case OpPost:
			_, err = s.Open(context.Background(), issue(), true)
		case OpUpdate:
			err = p.Edit(context.Background(), sink.MessageID(ts(1)), chat.FromIssue(issue(), chat.StateOpen))
		case OpDelete:
			err = p.Delete(context.Background(), sink.MessageID(ts(1)))
		}
		if err == nil {
			t.Errorf("case %d (%s): no error", i, tc.op)
			continue
		}
		if got := outcomeOf(err); got != tc.want {
			t.Errorf("case %d (%s %q): %+v, want %+v (%v)", i, tc.op, tc.rep.body, got, tc.want, err)
		}
		var ae *APIError
		if !errors.As(err, &ae) || ae.Op != tc.op {
			t.Errorf("case %d: not an *APIError of %s: %v", i, tc.op, err)
		}
	}
}

func botPlatformFor(t *testing.T, f *fakeSlack) *botPlatform {
	t.Helper()
	c, err := newClient(Options{HTTPClient: f.srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	return &botPlatform{c: c, api: f.apiURL(), channel: channelID, auth: "Bearer " + botToken, name: "test bot"}
}

func TestErrorCodeIsKeptOnlyIfClean(t *testing.T) {
	f := newFakeSlack(t)
	s := newTestSink(t, f, botCfg)
	f.script(slackErr("invalid_auth"))
	_, err := s.Open(context.Background(), issue(), true)
	if got, want := err.Error(), "slack: chat.postMessage: HTTP 200, error invalid_auth"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	for _, code := range []string{"Upper", "with space", "dash-ed", strings.Repeat("a", 65), "a\nb"} {
		if cleanCode(code) != "" {
			t.Errorf("cleanCode(%q) kept", code)
		}
	}
}

func TestWebhookErrorTable(t *testing.T) {
	cases := []struct {
		rep  reply
		want outcome
	}{
		{reply{status: 400, body: "invalid_payload"}, rejected},
		{reply{status: 400, body: "too_many_attachments"}, rejected},
		{reply{status: 400, body: "no_text"}, rejected},
		{reply{status: 404, body: "invalid_payload"}, rejected}, // the code wins
		{reply{status: 400, body: "invalid_token"}, authGone},
		{reply{status: 400, body: "user_not_found"}, authGone},
		{reply{status: 400, body: "team_disabled"}, authGone},
		{reply{status: 403, body: "action_prohibited"}, authGone},
		{reply{status: 403, body: "posting_to_general_channel_denied"}, authGone},
		{reply{status: 400, body: "no_team"}, notFoundGone},
		{reply{status: 400, body: "no_service_id"}, notFoundGone},
		{reply{status: 400, body: "no_active_hooks"}, notFoundGone},
		{reply{status: 400, body: "channel_not_found"}, notFoundGone},
		{reply{status: 400, body: "channel_is_archived"}, notFoundGone},
		{reply{status: 400, body: "Invalid Token!"}, rejected}, // not a clean code: by status
		{reply{status: 401}, authGone},
		{reply{status: 404, body: "channel_not_found"}, notFoundGone},
		{reply{status: 404, body: "no_service"}, notFoundGone},
		{reply{status: 410, body: "channel_is_archived"}, notFoundGone},
		{reply{status: 429, header: map[string]string{"Retry-After": "7"}}, rateLimited},
		{reply{status: 500}, serverErr},
		{reply{status: 503, body: "<html>"}, serverErr},
		{reply{status: 408}, outcome{kind: api.SinkTimeout, unavailable: true}},
		{reply{status: 302, header: map[string]string{"Location": "https://evil.example/"}}, rejected},
		{reply{status: 413}, rejected},
	}
	for i, tc := range cases {
		f := newFakeSlack(t)
		s := newTestSink(t, f, webhookCfg)
		f.script(tc.rep)
		_, err := s.Open(context.Background(), issue(), true)
		if err == nil {
			t.Errorf("case %d: no error", i)
			continue
		}
		if got := outcomeOf(err); got != tc.want {
			t.Errorf("case %d (%d %q): %+v, want %+v (%v)", i, tc.rep.status, tc.rep.body, got, tc.want, err)
		}
		if n := len(f.got()); n != 1 {
			t.Errorf("case %d: %d requests", i, n)
		}
	}
	// The plain-text error is kept if clean.
	f := newFakeSlack(t)
	s := newTestSink(t, f, webhookCfg)
	f.script(reply{status: 404, body: "no_service\n"})
	if err := s.SendTest(context.Background()); err == nil || err.Error() != "slack: webhook: HTTP 404, error no_service" {
		t.Errorf("SendTest = %v", err)
	}
}

func TestRateLimitHold(t *testing.T) {
	cases := []struct {
		cfg  Config
		rep  reply
		want time.Duration
	}{
		{botCfg, reply{status: 429, header: map[string]string{"Retry-After": "30"}, body: `{"ok":false,"error":"ratelimited"}`}, 30 * time.Second},
		{botCfg, reply{header: map[string]string{"Retry-After": "2"}, body: `{"ok":false,"error":"ratelimited"}`}, 2 * time.Second},
		{botCfg, reply{header: map[string]string{"Retry-After": "3"}, body: `{"ok":false,"error":"rate_limited"}`}, 3 * time.Second},
		{botCfg, reply{status: 429, header: map[string]string{"Retry-After": "99999"}}, MaxRetryAfter},
		{webhookCfg, reply{status: 429, header: map[string]string{"Retry-After": "1"}}, time.Second},
	}
	for i, tc := range cases {
		f := newFakeSlack(t)
		s := newTestSink(t, f, tc.cfg)
		f.script(tc.rep)
		_, err := s.Open(context.Background(), issue(), true)
		if d, ok := sink.RetryAfter(err); !ok || d != tc.want || !sink.IsRateLimited(err) {
			t.Errorf("case %d: hold %v %t, want %v (%v)", i, d, ok, tc.want, err)
		}
	}
	// No header: rate limited without a hold.
	f := newFakeSlack(t)
	s := newTestSink(t, f, botCfg)
	f.script(reply{status: 429})
	if _, err := s.Open(context.Background(), issue(), true); !sink.IsRateLimited(err) {
		t.Errorf("no header: %v", err)
	} else if _, ok := sink.RetryAfter(err); ok {
		t.Errorf("no header but a hold")
	}
}

func TestRetryAfterHTTPDate(t *testing.T) {
	now := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	if d := parseRetryAfter(now.Add(90*time.Second).Format(http.TimeFormat), now); d != 90*time.Second {
		t.Errorf("date hold = %v", d)
	}
	if d := parseRetryAfter(now.Add(-time.Second).Format(http.TimeFormat), now); d != 0 {
		t.Errorf("past date hold = %v", d)
	}
	if d := parseRetryAfter("0.25", now); d != 250*time.Millisecond {
		t.Errorf("fraction = %v", d)
	}
	for _, v := range []string{"", "x", "-1", "NaN"} {
		if d := parseRetryAfter(v, now); d != 0 {
			t.Errorf("%q = %v", v, d)
		}
	}
}

func TestRedirectNotFollowed(t *testing.T) {
	for _, cfg := range []Config{botCfg, webhookCfg} {
		f := newFakeSlack(t)
		s := newTestSink(t, f, cfg)
		f.script(reply{status: 302, header: map[string]string{"Location": f.srv.URL + "/elsewhere"}})
		_, err := s.Open(context.Background(), issue(), true)
		if !sink.IsPermanent(err) || sink.ErrorKindOf(err) != api.SinkRejected {
			t.Fatalf("err = %v", err)
		}
		if n := len(f.got()); n != 1 {
			t.Fatalf("%d requests, want 1", n)
		}
	}
}

func TestTransportErrors(t *testing.T) {
	for _, cfg := range []Config{botCfg, webhookCfg} {
		f := newFakeSlack(t)
		s := newTestSink(t, f, cfg)
		f.srv.Close()
		_, err := s.Open(context.Background(), issue(), true)
		if !sink.IsUnavailable(err) || sink.IsPermanent(err) || sink.ErrorKindOf(err) != api.SinkUnreachable {
			t.Fatalf("closed server: %v (%s)", err, sink.ErrorKindOf(err))
		}

		// An untrusted certificate is permanent and a TLS error.
		g := newFakeSlack(t)
		s2, err := New(cfg, Options{HTTPClient: &http.Client{}, APIBaseURL: g.apiURL(), HooksBaseURL: g.srv.URL})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s2.Open(context.Background(), issue(), true)
		if !sink.IsPermanent(err) || sink.ErrorKindOf(err) != api.SinkTLSError {
			t.Fatalf("bad certificate: %v (%s)", err, sink.ErrorKindOf(err))
		}

		// A cancellation is not unavailability.
		h := newFakeSlack(t)
		s3 := newTestSink(t, h, cfg)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err = s3.Open(ctx, issue(), true)
		if !errors.Is(err, context.Canceled) || sink.IsUnavailable(err) {
			t.Fatalf("cancelled: %v", err)
		}
	}
}

// TestErrorsNeverLeakSecrets provokes every error path in both modes and
// checks that no error text contains the token, the webhook secret or the
// webhook path.
func TestErrorsNeverLeakSecrets(t *testing.T) {
	echo := "echo SECRETBOT " + hookSecret + " " + hookPath
	replies := []reply{
		slackErr("invalid_auth"), slackErr("message_not_found"), slackErr("cant_update_message"),
		slackErr("cant_delete_message"), slackErr("msg_too_long"),
		{body: `{"ok":false,"error":"` + echo + `"}`},
		{status: 400, body: echo}, {status: 403, body: echo}, {status: 404, body: echo},
		{status: 429, body: echo}, {status: 500, body: echo},
		{status: 302, header: map[string]string{"Location": "/" + hookSecret}},
		{body: `{"ok":true,"ts":"SECRETBOT"}`}, {body: echo},
	}
	check := func(t *testing.T, err error) {
		t.Helper()
		if err == nil {
			t.Fatal("no error")
		}
		for _, s := range []string{err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err), fmt.Sprintf("%v", errors.Unwrap(err))} {
			if strings.Contains(s, "SECRET") || strings.Contains(s, "/services/") || strings.Contains(s, "xoxb") {
				t.Errorf("error leaks a secret: %s", s)
			}
		}
	}
	for _, cfg := range []Config{botCfg, webhookCfg} {
		for _, rep := range replies {
			for _, op := range []string{"post", "edit", "delete", "test"} {
				f := newFakeSlack(t)
				s := newTestSink(t, f, cfg)
				f.script(rep, rep, rep, rep)
				id := sink.MessageID(ts(77))
				if cfg.Webhook != nil {
					id = Posted
				}
				var err error
				switch op {
				case "post":
					_, err = s.Open(context.Background(), issue(), true)
				case "edit":
					_, err = s.Update(context.Background(), id, issue(), true)
				case "delete":
					err = s.Resolve(context.Background(), id, resolvedIssue())
				case "test":
					err = s.SendTest(context.Background())
				}
				if err != nil {
					check(t, err)
				}
			}
		}
		// Transport failure: the *url.Error would quote the URL.
		f := newFakeSlack(t)
		s := newTestSink(t, f, cfg)
		f.srv.Close()
		_, err := s.Open(context.Background(), issue(), true)
		check(t, err)
		// Timeout.
		g := newFakeSlack(t)
		block := make(chan struct{})
		g.srv.Config.Handler = http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-block })
		s2, err := New(cfg, Options{HTTPClient: g.srv.Client(), APIBaseURL: g.apiURL(), HooksBaseURL: g.srv.URL, Timeout: 50 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s2.Open(context.Background(), issue(), true)
		close(block)
		check(t, err)
		if sink.ErrorKindOf(err) != api.SinkTimeout {
			t.Errorf("timeout kind = %s", sink.ErrorKindOf(err))
		}
		// The sink itself prints without secrets.
		for _, verb := range []string{"%v", "%+v", "%#v"} {
			if out := fmt.Sprintf(verb, s); strings.Contains(out, "SECRET") || strings.Contains(out, "xoxb") {
				t.Errorf("%s of the sink leaks a secret: %s", verb, out)
			}
		}
	}
}

func TestNewValidation(t *testing.T) {
	client := &http.Client{}
	cases := []struct {
		name string
		cfg  Config
		opts Options
	}{
		{"no client", botCfg, Options{}},
		{"bad config", Config{}, Options{HTTPClient: client}},
		{"negative timeout", webhookCfg, Options{HTTPClient: client, Timeout: -1}},
		{"api with query", botCfg, Options{HTTPClient: client, APIBaseURL: "https://x.example/api?a=b"}},
		{"api with fragment", botCfg, Options{HTTPClient: client, APIBaseURL: "https://x.example/api#f"}},
		{"hooks with user", webhookCfg, Options{HTTPClient: client, HooksBaseURL: "https://u@x.example"}},
		{"hooks not http", webhookCfg, Options{HTTPClient: client, HooksBaseURL: "ftp://x.example"}},
	}
	for _, tc := range cases {
		if _, err := New(tc.cfg, tc.opts); err == nil {
			t.Errorf("%s: New succeeded", tc.name)
		}
	}
	// A base URL of the unused mode is not looked at.
	if _, err := New(botCfg, Options{HTTPClient: client, HooksBaseURL: "ftp://x"}); err != nil {
		t.Errorf("bot with a bad hooks base: %v", err)
	}
	if client.CheckRedirect != nil {
		t.Fatal("New changed the caller's client")
	}
}

func TestDefaultBaseURLs(t *testing.T) {
	s, err := New(webhookCfg, Options{HTTPClient: &http.Client{}})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := s.(*webhookSink).url, DefaultHooksBaseURL+hookPath; got != want {
		t.Errorf("webhook URL = %q", got)
	}
	s, err = New(botCfg, Options{HTTPClient: &http.Client{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.(*chat.Sink); !ok {
		t.Fatalf("bot sink is %T", s)
	}
	if _, err := baseURL("https://proxy.example/slack/", DefaultAPIBaseURL); err != nil {
		t.Fatal(err)
	}
	if got, _ := baseURL("https://proxy.example/slack/", DefaultAPIBaseURL); got != "https://proxy.example/slack" {
		t.Errorf("trimmed base = %q", got)
	}
	if got, _ := baseURL("", DefaultAPIBaseURL); got != DefaultAPIBaseURL {
		t.Errorf("default base = %q", got)
	}
}

// TestRefreshBadWebhookID runs the shared Refresh rule on a webhook: a
// stored ID other than Posted is invalid, so the issue is posted again.
func TestRefreshBadWebhookID(t *testing.T) {
	f := newFakeSlack(t)
	s := newTestSink(t, f, webhookCfg)
	id, err := sink.Refresh(context.Background(), s, "garbage", time.Time{}, issue())
	if err != nil || id != Posted {
		t.Fatalf("Refresh of a bad ID = %q, %v", id, err)
	}
	if n := len(f.got()); n != 1 {
		t.Fatalf("%d requests, want the re-post", n)
	}
}
