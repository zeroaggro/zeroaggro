package telegram

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

var ctx = context.Background()

func wantMethods(t *testing.T, f *fakeAPI, want ...string) {
	t.Helper()
	if got := f.methods(); !reflect.DeepEqual(got, want) {
		t.Fatalf("API calls = %v, want %v", got, want)
	}
}

func num(v any) int64 {
	f, _ := v.(float64)
	return int64(f)
}

func TestOpen(t *testing.T) {
	tests := []struct {
		sev        protocol.Severity
		notify     bool
		wantSilent bool
	}{
		{protocol.SeverityCritical, true, false},
		{protocol.SeverityWarn, false, true},
		{protocol.SeverityInfo, false, true},
	}
	for _, tt := range tests {
		t.Run(string(tt.sev), func(t *testing.T) {
			s, f := newTestSink(t)
			f.on("sendMessage", okMessage(4242))
			id, err := s.Open(ctx, testIssue(tt.sev), tt.notify)
			if err != nil {
				t.Fatal(err)
			}
			if id != "4242" {
				t.Errorf("id = %q, want 4242", id)
			}
			wantMethods(t, f, "sendMessage")
			b := f.Calls()[0].Body
			if b["disable_notification"] != tt.wantSilent {
				t.Errorf("disable_notification = %v, want %v", b["disable_notification"], tt.wantSilent)
			}
			if b["parse_mode"] != "HTML" {
				t.Errorf("parse_mode = %v", b["parse_mode"])
			}
			if num(b["chat_id"]) != testChatID {
				t.Errorf("chat_id = %v", b["chat_id"])
			}
			lp, _ := b["link_preview_options"].(map[string]any)
			if lp["is_disabled"] != true {
				t.Errorf("link_preview_options = %v, want is_disabled true", b["link_preview_options"])
			}
		})
	}
}

func TestOpenEscapes(t *testing.T) {
	s, f := newTestSink(t)
	is := testIssue(protocol.SeverityCritical)
	is.Title = `<b>x</b> & "y"`
	is.Detail = `a<script>&'`
	is.URL = `https://example.com/?a=1&b="2"<x>`
	if _, err := s.Open(ctx, is, true); err != nil {
		t.Fatal(err)
	}
	text := f.Calls()[0].Body["text"].(string)
	for _, want := range []string{
		"🔴 CRITICAL",
		"<b>&lt;b&gt;x&lt;/b&gt; &amp; &#34;y&#34;</b>",
		"a&lt;script&gt;&amp;&#39;",
		`<a href="https://example.com/?a=1&amp;b=&#34;2&#34;&lt;x&gt;">Open</a>`,
		"<code>src</code>",
		"#ops",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
	for _, bad := range []string{"<script>", `"y"`, "<b>x</b>"} {
		if strings.Contains(text, bad) {
			t.Errorf("text contains unescaped %q", bad)
		}
	}
}

func TestOpenErrorReturnsNoID(t *testing.T) {
	s, f := newTestSink(t)
	f.on("sendMessage", errForbidden)
	id, err := s.Open(ctx, testIssue(protocol.SeverityInfo), false)
	if err == nil || id != "" {
		t.Fatalf("Open = %q, %v; want error and no ID", id, err)
	}
	var ae *APIError
	if !errors.As(err, &ae) || ae.Temporary() || ae.ErrorCode != 403 {
		t.Errorf("err = %#v, want permanent 403 *APIError", err)
	}
}

func TestUpdate(t *testing.T) {
	tests := []struct {
		name        string
		notify      bool
		script      map[string][]reply
		wantID      sink.MessageID
		wantErr     bool
		wantMethods []string
		check       func(t *testing.T, calls []apiCall)
	}{
		{
			name: "edits in place", wantID: "7",
			wantMethods: []string{"editMessageText"},
			check: func(t *testing.T, calls []apiCall) {
				if num(calls[0].Body["message_id"]) != 7 || calls[0].Body["parse_mode"] != "HTML" {
					t.Errorf("edit body = %v", calls[0].Body)
				}
			},
		},
		{
			name: "not modified is success", wantID: "7",
			script:      map[string][]reply{"editMessageText": {errNotModified}},
			wantMethods: []string{"editMessageText"},
		},
		{
			name: "missing message is re-posted silently", wantID: "100",
			script:      map[string][]reply{"editMessageText": {errEditNotFound}},
			wantMethods: []string{"editMessageText", "sendMessage"},
			check: func(t *testing.T, calls []apiCall) {
				if calls[1].Body["disable_notification"] != true {
					t.Error("re-post is not silent")
				}
			},
		},
		{
			name: "edit failure is returned", wantErr: true,
			script:      map[string][]reply{"editMessageText": {errServer}},
			wantMethods: []string{"editMessageText"},
		},
		{
			name: "escalation re-posts loud and deletes old", notify: true, wantID: "100",
			wantMethods: []string{"sendMessage", "deleteMessage"},
			check: func(t *testing.T, calls []apiCall) {
				if calls[0].Body["disable_notification"] != false {
					t.Error("escalation is not loud")
				}
				if num(calls[1].Body["message_id"]) != 7 {
					t.Errorf("deleted %v, want 7", calls[1].Body["message_id"])
				}
			},
		},
		{
			name: "escalation with old already gone", notify: true, wantID: "100",
			script:      map[string][]reply{"deleteMessage": {errDeleteNotFound}},
			wantMethods: []string{"sendMessage", "deleteMessage"},
		},
		{
			name: "escalation rolls back on temporary delete failure", notify: true, wantErr: true,
			script:      map[string][]reply{"deleteMessage": {errServer}},
			wantMethods: []string{"sendMessage", "deleteMessage", "deleteMessage"},
			check: func(t *testing.T, calls []apiCall) {
				if num(calls[2].Body["message_id"]) != 100 {
					t.Errorf("rollback deleted %v, want new message 100", calls[2].Body["message_id"])
				}
			},
		},
		{
			name: "escalation keeps new ID when rollback fails", notify: true, wantID: "100",
			script:      map[string][]reply{"deleteMessage": {errServer, errServer}},
			wantMethods: []string{"sendMessage", "deleteMessage", "deleteMessage"},
		},
		{
			name: "escalation edits old to superseded when delete is refused", notify: true, wantID: "100",
			script:      map[string][]reply{"deleteMessage": {errCantDelete}},
			wantMethods: []string{"sendMessage", "deleteMessage", "editMessageText"},
			check: func(t *testing.T, calls []apiCall) {
				b := calls[2].Body
				if num(b["message_id"]) != 7 || !strings.Contains(b["text"].(string), "Moved to a newer message") {
					t.Errorf("fallback edit = %v", b)
				}
			},
		},
		{
			name: "permanent edit refusal re-posts silently and removes old", wantID: "100",
			script:      map[string][]reply{"editMessageText": {apiErr(400, "Bad Request: message can't be edited")}},
			wantMethods: []string{"editMessageText", "sendMessage", "deleteMessage"},
			check: func(t *testing.T, calls []apiCall) {
				if calls[1].Body["disable_notification"] != true {
					t.Error("re-post is not silent")
				}
				if num(calls[2].Body["message_id"]) != 7 {
					t.Errorf("deleted %v, want old message 7", calls[2].Body["message_id"])
				}
			},
		},
		{
			name: "unreadable edit reply is temporary and re-posts nothing", wantErr: true,
			script:      map[string][]reply{"editMessageText": {{body: "{}"}}},
			wantMethods: []string{"editMessageText"},
		},
		{
			name: "edit and re-post both refused leaves old untouched", wantErr: true,
			script: map[string][]reply{
				"editMessageText": {errForbidden},
				"sendMessage":     {errForbidden},
			},
			wantMethods: []string{"editMessageText", "sendMessage"},
		},
		{
			name: "escalation rolls back when delete is refused and fallback edit fails temporarily", notify: true, wantErr: true,
			script: map[string][]reply{
				"deleteMessage":   {errCantDelete},
				"editMessageText": {errServer},
			},
			wantMethods: []string{"sendMessage", "deleteMessage", "editMessageText", "deleteMessage"},
			check: func(t *testing.T, calls []apiCall) {
				if num(calls[3].Body["message_id"]) != 100 {
					t.Errorf("rollback deleted %v, want new message 100", calls[3].Body["message_id"])
				}
			},
		},
		{
			name: "escalation send failure leaves old untouched", notify: true, wantErr: true,
			script:      map[string][]reply{"sendMessage": {floodErr(3)}},
			wantMethods: []string{"sendMessage"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, f := newTestSink(t)
			for m, rs := range tt.script {
				f.on(m, rs...)
			}
			id, err := s.Update(ctx, "7", testIssue(protocol.SeverityCritical), tt.notify)
			if tt.wantErr {
				if err == nil || id != "" {
					t.Fatalf("Update = %q, %v; want error and no ID", id, err)
				}
			} else if err != nil || id != tt.wantID {
				t.Fatalf("Update = %q, %v; want %q, nil", id, err, tt.wantID)
			}
			wantMethods(t, f, tt.wantMethods...)
			if tt.check != nil {
				tt.check(t, f.Calls())
			}
		})
	}
}

func TestRefresh(t *testing.T) {
	tests := []struct {
		name        string
		age         time.Duration
		script      map[string][]reply
		wantID      sink.MessageID
		wantErr     bool
		wantMethods []string
	}{
		{name: "young message is kept", age: 43*time.Hour + 59*time.Minute, wantID: "7"},
		{name: "fresh message is kept", age: 0, wantID: "7"},
		{name: "rotates at 44h", age: 44 * time.Hour, wantID: "100",
			wantMethods: []string{"sendMessage", "deleteMessage"}},
		{name: "rotates after 44h", age: 47 * time.Hour, wantID: "100",
			wantMethods: []string{"sendMessage", "deleteMessage"}},
		{name: "send failure keeps old", age: 45 * time.Hour, wantErr: true,
			script:      map[string][]reply{"sendMessage": {errServer}},
			wantMethods: []string{"sendMessage"}},
		{name: "refused delete falls back to edit", age: 50 * time.Hour, wantID: "100",
			script:      map[string][]reply{"deleteMessage": {errCantDelete}},
			wantMethods: []string{"sendMessage", "deleteMessage", "editMessageText"}},
		{name: "refused delete and refused edit still rotates", age: 50 * time.Hour, wantID: "100",
			script:      map[string][]reply{"deleteMessage": {errCantDelete}, "editMessageText": {errForbidden}},
			wantMethods: []string{"sendMessage", "deleteMessage", "editMessageText"}},
		{name: "temporary delete failure rolls back", age: 45 * time.Hour, wantErr: true,
			script:      map[string][]reply{"deleteMessage": {floodErr(5)}},
			wantMethods: []string{"sendMessage", "deleteMessage", "deleteMessage"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, f := newTestSink(t)
			for m, rs := range tt.script {
				f.on(m, rs...)
			}
			id, err := s.Refresh(ctx, "7", testNow.Add(-tt.age), testIssue(protocol.SeverityWarn))
			if tt.wantErr {
				if err == nil || id != "" {
					t.Fatalf("Refresh = %q, %v; want error and no ID", id, err)
				}
			} else if err != nil || id != tt.wantID {
				t.Fatalf("Refresh = %q, %v; want %q, nil", id, err, tt.wantID)
			}
			wantMethods(t, f, tt.wantMethods...)
			calls := f.Calls()
			if len(calls) > 0 && calls[0].Body["disable_notification"] != true {
				t.Error("rotation re-post is not silent")
			}
			if len(calls) > 1 && num(calls[1].Body["message_id"]) != 7 {
				t.Errorf("deleted %v, want 7", calls[1].Body["message_id"])
			}
		})
	}
}

func TestRefreshCustomRotateAfter(t *testing.T) {
	f := newFakeAPI(t)
	s, err := NewSink(newTestClient(t, f), Options{ChatID: testChatID, RotateAfter: time.Hour, Now: func() time.Time { return testNow }})
	if err != nil {
		t.Fatal(err)
	}
	if id, err := s.Refresh(ctx, "7", testNow.Add(-time.Hour), testIssue(protocol.SeverityInfo)); err != nil || id != "100" {
		t.Fatalf("Refresh = %q, %v; want 100", id, err)
	}
}

func TestResolve(t *testing.T) {
	tests := []struct {
		name        string
		script      map[string][]reply
		wantErr     bool
		wantMethods []string
	}{
		{name: "deletes", wantMethods: []string{"deleteMessage"}},
		{name: "already gone", script: map[string][]reply{"deleteMessage": {errDeleteNotFound}},
			wantMethods: []string{"deleteMessage"}},
		{name: "refused delete edits to resolved", script: map[string][]reply{"deleteMessage": {errCantDelete}},
			wantMethods: []string{"deleteMessage", "editMessageText"}},
		{name: "forbidden delete edits to resolved", script: map[string][]reply{"deleteMessage": {errForbidden}},
			wantMethods: []string{"deleteMessage", "editMessageText"}},
		{name: "fallback edit not modified", script: map[string][]reply{"deleteMessage": {errCantDelete}, "editMessageText": {errNotModified}},
			wantMethods: []string{"deleteMessage", "editMessageText"}},
		{name: "fallback edit not found", script: map[string][]reply{"deleteMessage": {errCantDelete}, "editMessageText": {errEditNotFound}},
			wantMethods: []string{"deleteMessage", "editMessageText"}},
		{name: "fallback edit fails", script: map[string][]reply{"deleteMessage": {errCantDelete}, "editMessageText": {errServer}},
			wantErr: true, wantMethods: []string{"deleteMessage", "editMessageText"}},
		{name: "server error is returned without edit", script: map[string][]reply{"deleteMessage": {errServer}},
			wantErr: true, wantMethods: []string{"deleteMessage"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, f := newTestSink(t)
			for m, rs := range tt.script {
				f.on(m, rs...)
			}
			is := testIssue(protocol.SeverityCritical)
			is.Title = "Disk <full>"
			err := s.Resolve(ctx, "7", is)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Resolve err = %v, wantErr %v", err, tt.wantErr)
			}
			wantMethods(t, f, tt.wantMethods...)
			calls := f.Calls()
			if num(calls[0].Body["message_id"]) != 7 {
				t.Errorf("deleted %v, want 7", calls[0].Body["message_id"])
			}
			if len(calls) > 1 {
				text := calls[1].Body["text"].(string)
				if want := "✅ RESOLVED\n<s>Disk &lt;full&gt;</s>\n<code>src</code>"; text != want {
					t.Errorf("fallback text = %q, want %q", text, want)
				}
			}
		})
	}
}

func TestResolveFloodControl(t *testing.T) {
	s, f := newTestSink(t)
	f.on("deleteMessage", floodErr(17))
	err := s.Resolve(ctx, "7", testIssue(protocol.SeverityWarn))
	var ae *APIError
	if !errors.As(err, &ae) {
		t.Fatalf("err = %v, want *APIError", err)
	}
	if !ae.Temporary() || ae.ErrorCode != 429 || ae.RetryAfter != 17*time.Second {
		t.Errorf("APIError = %+v, want temporary 429 with RetryAfter 17s", ae)
	}
	if d, ok := sink.RetryAfter(err); !ok || d != 17*time.Second {
		t.Errorf("RetryAfter = %v, %v; want 17s, true", d, ok)
	}
	if d, ok := sink.RetryAfter(errors.New("x")); ok || d != 0 {
		t.Errorf("RetryAfter(plain) = %v, %v; want 0, false", d, ok)
	}
	wantMethods(t, f, "deleteMessage")
}

func TestResolveServerErrorIsTemporary(t *testing.T) {
	s, f := newTestSink(t)
	f.on("deleteMessage", errServer)
	err := s.Resolve(ctx, "7", testIssue(protocol.SeverityWarn))
	var ae *APIError
	if !errors.As(err, &ae) || !ae.Temporary() || ae.StatusCode != 500 {
		t.Fatalf("err = %#v, want temporary 500 *APIError", err)
	}
	if _, ok := sink.RetryAfter(err); ok {
		t.Error("RetryAfter reported a delay for a 500")
	}
}

func TestNonJSONErrorResponse(t *testing.T) {
	s, f := newTestSink(t)
	f.on("deleteMessage", reply{status: 502, body: "<html>bad gateway</html>"})
	err := s.Resolve(ctx, "7", testIssue(protocol.SeverityWarn))
	var ae *APIError
	if !errors.As(err, &ae) || !ae.Temporary() || ae.StatusCode != 502 {
		t.Fatalf("err = %#v, want temporary 502 *APIError", err)
	}
}

// A reply that is not a genuine Bot API error (proxy page, "{}") leaves the
// outcome unknown, so it must count as temporary: a rotation whose old
// message removal got such a reply rolls back instead of dropping the old
// message from tracking.
func TestUnreadableReplyIsTemporary(t *testing.T) {
	for _, rep := range []reply{
		{body: "<html>captive portal</html>"},
		{body: "{}"},
		{status: 404, body: "<html>not found</html>"},
		{status: 408, body: "timeout"},
	} {
		t.Run(itoa(rep.status)+" "+rep.body, func(t *testing.T) {
			s, f := newTestSink(t)
			f.on("deleteMessage", rep)
			id, err := s.Refresh(ctx, "7", testNow.Add(-45*time.Hour), testIssue(protocol.SeverityWarn))
			if err == nil || id != "" {
				t.Fatalf("Refresh = %q, %v; want error and no ID", id, err)
			}
			var ae *APIError
			if !errors.As(err, &ae) || !ae.Temporary() {
				t.Fatalf("err = %#v, want temporary *APIError", err)
			}
			wantMethods(t, f, "sendMessage", "deleteMessage", "deleteMessage")
			if got := num(f.Calls()[2].Body["message_id"]); got != 100 {
				t.Errorf("rollback deleted %d, want new message 100", got)
			}
		})
	}
}

// The rollback must run even when the caller's context is cancelled while
// the old message is being removed; otherwise the new message stays live
// although the call fails.
func TestRollbackSurvivesCancellation(t *testing.T) {
	s, f := newTestSink(t)
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var fired atomic.Bool
	f.hook = func(method string, r *http.Request) {
		if method != "deleteMessage" || !fired.CompareAndSwap(false, true) {
			return
		}
		cancel()
		// Hold the reply until the client has given up on the request.
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
			t.Error("client did not abort the cancelled request")
		}
	}
	id, err := s.Update(cctx, "7", testIssue(protocol.SeverityCritical), true)
	if !errors.Is(err, context.Canceled) || id != "" {
		t.Fatalf("Update = %q, %v; want context.Canceled and no ID", id, err)
	}
	wantMethods(t, f, "sendMessage", "deleteMessage", "deleteMessage")
	if got := num(f.Calls()[2].Body["message_id"]); got != 100 {
		t.Errorf("rollback deleted %d, want new message 100", got)
	}
}

func TestTokenNeverInErrors(t *testing.T) {
	t.Run("api errors", func(t *testing.T) {
		s, f := newTestSink(t)
		// Even a description that echoes the token is redacted.
		f.on("sendMessage", apiErr(401, "Unauthorized: "+testToken))
		f.on("editMessageText", floodErr(1))
		f.on("deleteMessage", errServer)
		is := testIssue(protocol.SeverityInfo)
		var errs []error
		_, err := s.Open(ctx, is, false)
		errs = append(errs, err)
		_, err = s.Update(ctx, "7", is, false)
		errs = append(errs, err)
		errs = append(errs, s.Resolve(ctx, "7", is))
		for i, err := range errs {
			if err == nil {
				t.Fatalf("call %d: no error", i)
			}
			if strings.Contains(err.Error(), testToken) || strings.Contains(err.Error(), "SECRET") {
				t.Errorf("call %d: error leaks token: %v", i, err)
			}
		}
	})
	t.Run("transport error", func(t *testing.T) {
		f := newFakeAPI(t)
		c := newTestClient(t, f)
		f.srv.Close()
		s, err := NewSink(c, Options{ChatID: testChatID})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.Open(ctx, testIssue(protocol.SeverityInfo), false)
		if err == nil {
			t.Fatal("no error from closed server")
		}
		if strings.Contains(err.Error(), testToken) || strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "/bot") {
			t.Errorf("transport error leaks token or URL: %v", err)
		}
		if !temporary(err) {
			t.Error("transport error is not temporary")
		}
	})
}

func TestContextCancellation(t *testing.T) {
	s, f := newTestSink(t)
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	_, err := s.Open(cctx, testIssue(protocol.SeverityInfo), false)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if strings.Contains(err.Error(), testToken) {
		t.Errorf("error leaks token: %v", err)
	}
	wantMethods(t, f)
}

func TestInvalidMessageID(t *testing.T) {
	for _, msg := range []sink.MessageID{"", "abc", "0", "-5", "+5", "05", " 5", "5.0", "99999999999999999999"} {
		t.Run(string(msg), func(t *testing.T) {
			s, f := newTestSink(t)
			is := testIssue(protocol.SeverityWarn)
			if _, err := s.Update(ctx, msg, is, false); err == nil {
				t.Error("Update accepted invalid ID")
			}
			if _, err := s.Update(ctx, msg, is, true); err == nil {
				t.Error("Update(notify) accepted invalid ID")
			}
			if _, err := s.Refresh(ctx, msg, testNow.Add(-100*time.Hour), is); err == nil {
				t.Error("Refresh accepted invalid ID")
			}
			if err := s.Resolve(ctx, msg, is); err == nil {
				t.Error("Resolve accepted invalid ID")
			}
			wantMethods(t, f)
		})
	}
}

func TestNewSinkValidation(t *testing.T) {
	f := newFakeAPI(t)
	c := newTestClient(t, f)
	tests := []struct {
		name string
		c    *Client
		opts Options
		ok   bool
	}{
		{"defaults", c, Options{ChatID: 1}, true},
		{"negative chat", c, Options{ChatID: -100}, true},
		{"just under 48h", c, Options{ChatID: 1, RotateAfter: 48*time.Hour - time.Second}, true},
		{"48h", c, Options{ChatID: 1, RotateAfter: 48 * time.Hour}, false},
		{"over 48h", c, Options{ChatID: 1, RotateAfter: 72 * time.Hour}, false},
		{"negative rotate", c, Options{ChatID: 1, RotateAfter: -time.Hour}, false},
		{"no chat", c, Options{}, false},
		{"no client", nil, Options{ChatID: 1}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := NewSink(tt.c, tt.opts)
			if (err == nil) != tt.ok {
				t.Fatalf("NewSink err = %v, want ok %v", err, tt.ok)
			}
			if tt.ok && tt.opts.RotateAfter == 0 && s.rotate != DefaultRotateAfter {
				t.Errorf("rotate = %v, want default", s.rotate)
			}
		})
	}
}

func TestNewClientValidation(t *testing.T) {
	tests := []struct {
		name string
		cfg  ClientConfig
		ok   bool
	}{
		{"default base", ClientConfig{BotToken: testToken}, true},
		{"empty token", ClientConfig{}, false},
		{"token with slash", ClientConfig{BotToken: "1:a/b"}, false},
		{"bad base", ClientConfig{BotToken: testToken, BaseURL: "ftp://x"}, false},
		{"relative base", ClientConfig{BotToken: testToken, BaseURL: "/api"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := NewClient(tt.cfg)
			if (err == nil) != tt.ok {
				t.Fatalf("NewClient err = %v, want ok %v", err, tt.ok)
			}
			if err != nil && tt.cfg.BotToken != "" && strings.Contains(err.Error(), tt.cfg.BotToken) {
				t.Errorf("error leaks token: %v", err)
			}
			if tt.ok && (c.base != DefaultBaseURL || c.http.Timeout != defaultTimeout) {
				t.Errorf("defaults: base %q timeout %v", c.base, c.http.Timeout)
			}
		})
	}
}
