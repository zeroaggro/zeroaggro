package telegram

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

const (
	testToken  = "123456:SECRET-token_value"
	testChatID = int64(-1001234)
)

// apiCall is one request the fake Bot API received.
type apiCall struct {
	Method string
	Body   map[string]any
}

// reply is a scripted Bot API response.
type reply struct {
	status int    // HTTP status; 200 if zero
	body   string // raw response body
}

func okMessage(id int64) reply {
	b, _ := json.Marshal(map[string]any{"ok": true, "result": map[string]any{"message_id": id}})
	return reply{body: string(b)}
}

func okTrue() reply { return reply{body: `{"ok":true,"result":true}`} }

func apiErr(code int, desc string) reply {
	b, _ := json.Marshal(map[string]any{"ok": false, "error_code": code, "description": desc})
	return reply{status: code, body: string(b)}
}

func floodErr(retryAfter int) reply {
	b, _ := json.Marshal(map[string]any{
		"ok": false, "error_code": 429, "description": "Too Many Requests: retry after " + itoa(retryAfter),
		"parameters": map[string]any{"retry_after": retryAfter},
	})
	return reply{status: 429, body: string(b)}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

// Common Telegram error replies.
var (
	errNotModified    = apiErr(400, "Bad Request: message is not modified: specified new message content and reply markup are exactly the same as a current content and reply markup of the message")
	errEditNotFound   = apiErr(400, "Bad Request: message to edit not found")
	errDeleteNotFound = apiErr(400, "Bad Request: message to delete not found")
	errCantDelete     = apiErr(400, "Bad Request: message can't be deleted")
	errForbidden      = apiErr(403, "Forbidden: bot was kicked from the supergroup chat")
	errServer         = apiErr(500, "Internal Server Error")
)

// fakeAPI is a scripted Telegram Bot API. Unscripted calls succeed:
// sendMessage returns sequential message IDs starting at 100.
type fakeAPI struct {
	t   *testing.T
	srv *httptest.Server

	mu     sync.Mutex
	calls  []apiCall
	script map[string][]reply
	nextID int64
	// hook, if set, runs after a call is recorded and before its reply is
	// written. Set it before the first request.
	hook func(method string, r *http.Request)
}

func newFakeAPI(t *testing.T) *fakeAPI {
	t.Helper()
	f := &fakeAPI{t: t, script: map[string][]reply{}, nextID: 100}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// on queues replies for method, used in order before the default applies.
func (f *fakeAPI) on(method string, rs ...reply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.script[method] = append(f.script[method], rs...)
}

func (f *fakeAPI) Calls() []apiCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]apiCall(nil), f.calls...)
}

func (f *fakeAPI) methods() []string {
	var out []string
	for _, c := range f.Calls() {
		out = append(out, c.Method)
	}
	return out
}

func (f *fakeAPI) serve(w http.ResponseWriter, r *http.Request) {
	prefix := "/bot" + testToken + "/"
	if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, prefix) {
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		http.Error(w, "bad request", http.StatusNotFound)
		return
	}
	if ct := r.Header.Get("Content-Type"); ct != "application/json" {
		f.t.Errorf("Content-Type = %q, want application/json", ct)
	}
	method := strings.TrimPrefix(r.URL.Path, prefix)
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		f.t.Errorf("%s: decode body: %v", method, err)
	}
	f.mu.Lock()
	f.calls = append(f.calls, apiCall{Method: method, Body: body})
	var rep reply
	if q := f.script[method]; len(q) > 0 {
		rep, f.script[method] = q[0], q[1:]
	} else if method == "sendMessage" {
		rep = okMessage(f.nextID)
		f.nextID++
	} else {
		rep = okTrue()
	}
	hook := f.hook
	f.mu.Unlock()
	if hook != nil {
		hook(method, r)
	}
	w.Header().Set("Content-Type", "application/json")
	if rep.status != 0 {
		w.WriteHeader(rep.status)
	}
	_, _ = w.Write([]byte(rep.body))
}

func newTestClient(t *testing.T, f *fakeAPI) *Client {
	t.Helper()
	c, err := NewClient(ClientConfig{BotToken: testToken, BaseURL: f.srv.URL, HTTPClient: f.srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

var testNow = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

func newTestSink(t *testing.T) (*Sink, *fakeAPI) {
	t.Helper()
	f := newFakeAPI(t)
	s, err := NewSink(newTestClient(t, f), Options{ChatID: testChatID, Now: func() time.Time { return testNow }})
	if err != nil {
		t.Fatal(err)
	}
	return s, f
}

func testIssue(sev protocol.Severity) protocol.Issue {
	return protocol.Issue{
		ID: "p:src:k", ProjectID: "p", SourceID: "src", StableKey: "k",
		Severity: sev, Title: "Disk full", Detail: "/var at 99%", URL: "https://example.com/d",
		RouteTags: []string{"ops"}, Status: protocol.StatusOpen,
		FirstSeenAt: testNow, LastSeenAt: testNow,
	}
}
