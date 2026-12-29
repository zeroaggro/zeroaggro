package engine_test

import (
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/engine"
	. "github.com/zeroaggro/zeroaggro/internal/relay/engine/enginetest"
	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
	"github.com/zeroaggro/zeroaggro/pkg/sink/push/pushtest"
)

const (
	testNtfyToken    = "tk_relayNtfyToken42"
	testGotifyToken  = "AgotifyRelayToken.7"
	testPoUserKey    = "uQiRzpo4DXghDmr9QzzfQu27cmVRsG"
	testPoAPIToken   = "azGDORePK8gMaC0QOYAMyEEuzJnyUi"
	testPoReceipt    = "rLqYJx5o1R3kMmFm8e2QzT3iMe2zrF"
	testPoRequestID  = "5042853c-402d-4a18-abcb-168734a801de"
	pushoverMessages = "/1/messages.json"
)

func caFile(t *testing.T, srv *httptest.Server) string {
	return writeFile(t, "ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
}

// recorder is a plain-http fake recording requests; reply picks each
// answer.
type recorder struct {
	reply func(r *http.Request) (int, string)

	mu   sync.Mutex
	reqs []pushtest.Request
}

func (rc *recorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	rc.mu.Lock()
	rc.reqs = append(rc.reqs, pushtest.Request{Method: r.Method, Path: r.URL.EscapedPath(), Header: r.Header.Clone(), Body: b})
	rc.mu.Unlock()
	status, body := rc.reply(r)
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func (rc *recorder) requests() []pushtest.Request {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return append([]pushtest.Request(nil), rc.reqs...)
}

func field(t *testing.T, body []byte, name string) any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("body %q: %v", body, err)
	}
	return m[name]
}

// An ntfy sink over https pinned to its ca_file publishes the open with
// the token as a Bearer and the severity's priority, and deletes the
// notification on resolve.
func TestNtfySinkDeliversLifecycle(t *testing.T) {
	srv := pushtest.New(t, pushtest.Reply{Body: `{"id":"x"}`})
	clock := NewClock(T0)
	c := DefaultConfig(t, nil)
	c.Sinks = []map[string]any{{
		"id": "phone", "type": "ntfy",
		"ntfy": map[string]any{
			"server_url": srv.URL + "/", "topic": "za-home", "token_file": writeFile(t, "tok", []byte(testNtfyToken+"\n")),
			"ca_file": caFile(t, srv.Server), "priorities": map[string]any{"critical": 4},
		},
	}}
	h := NewHarness(t, c, clock, nil)
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk", Obs("var", protocol.SeverityCritical, "var full"))}, nil))
	h.Deliver()
	clock.Advance(time.Minute)
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk")}, nil))
	h.Deliver()

	reqs := srv.Requests()
	if len(reqs) != 2 {
		t.Fatalf("requests: %+v", reqs)
	}
	open, del := reqs[0], reqs[1]
	if open.Method != http.MethodPost || open.Path != "/" || open.Header.Get("Authorization") != "Bearer "+testNtfyToken {
		t.Fatalf("open: %s %s auth %q", open.Method, open.Path, open.Header.Get("Authorization"))
	}
	if field(t, open.Body, "topic") != "za-home" || field(t, open.Body, "priority") != 4.0 || !strings.Contains(string(open.Body), "var full") {
		t.Fatalf("open body: %s", open.Body)
	}
	seq, _ := field(t, open.Body, "sequence_id").(string)
	if del.Method != http.MethodDelete || seq == "" || del.Path != "/za-home/"+seq {
		t.Fatalf("resolve: %s %s (sequence %q)", del.Method, del.Path, seq)
	}
}

// A Gotify sink over plain http on the LAN posts with its app token and a
// "Resolved" notice on resolve.
func TestGotifySinkDeliversLifecycle(t *testing.T) {
	var next int
	rc := &recorder{reply: func(*http.Request) (int, string) {
		next++
		return http.StatusOK, `{"id":` + strconv.Itoa(next) + `}`
	}}
	srv := httptest.NewServer(rc)
	defer srv.Close()
	clock := NewClock(T0)
	c := DefaultConfig(t, nil)
	c.Sinks = []map[string]any{{
		"id": "gotify", "type": "gotify", "min_severity": "warn",
		"gotify": map[string]any{"server_url": srv.URL + "/gotify", "app_token_file": writeFile(t, "tok", []byte(testGotifyToken))},
	}}
	h := NewHarness(t, c, clock, nil)
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk",
		Obs("var", protocol.SeverityWarn, "var full"), Obs("tmp", protocol.SeverityInfo, "tmp busy"))}, nil))
	h.Deliver()
	clock.Advance(time.Minute)
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk")}, nil))
	h.Deliver()

	reqs := rc.requests()
	if len(reqs) != 2 {
		t.Fatalf("requests: %d", len(reqs))
	}
	for _, r := range reqs {
		if r.Method != http.MethodPost || r.Path != "/gotify/message" || r.Header.Get("X-Gotify-Key") != testGotifyToken {
			t.Fatalf("request: %s %s key %q", r.Method, r.Path, r.Header.Get("X-Gotify-Key"))
		}
	}
	if field(t, reqs[0].Body, "priority") != 5.0 || !strings.Contains(string(reqs[0].Body), "var full") {
		t.Fatalf("open: %s", reqs[0].Body)
	}
	if title, _ := field(t, reqs[1].Body, "title").(string); !strings.Contains(title, "Resolved") || field(t, reqs[1].Body, "priority") != 2.0 {
		t.Fatalf("resolve notice: %s", reqs[1].Body)
	}
}

// pushoverFake answers like api.pushover.net: a message gets a request ID
// and a receipt (the sink reads the receipt only for an emergency), a
// receipt cancel a status.
func pushoverFake() *recorder {
	return &recorder{reply: func(r *http.Request) (int, string) {
		if r.URL.Path != pushoverMessages {
			return http.StatusOK, `{"status":1,"request":"` + testPoRequestID + `"}`
		}
		return http.StatusOK, `{"status":1,"request":"` + testPoRequestID + `","receipt":"` + testPoReceipt + `"}`
	}}
}

// A Pushover sink with emergency sends a critical issue at priority 2
// with retry/expire to the (test) base URL, and on resolve cancels the
// receipt and sends a quiet notice. The base URL override is how e2e and
// tests reach a fake; without it the sink sends to api.pushover.net.
func TestPushoverSinkDeliversLifecycle(t *testing.T) {
	rc := pushoverFake()
	srv := httptest.NewServer(rc)
	defer srv.Close()
	clock := NewClock(T0)
	c := DefaultConfig(t, nil)
	c.Sinks = []map[string]any{{
		"id": "po", "type": "pushover",
		"pushover": map[string]any{
			"user_key_file": writeFile(t, "user", []byte(testPoUserKey+"\n")), "api_token_file": writeFile(t, "tok", []byte(testPoAPIToken)),
			"device": "phone", "emergency": map[string]any{"retry_sec": 60, "expire_sec": 600},
		},
	}}
	h := NewHarnessWith(t, c, clock, nil, func(o *engine.Options) { o.PushoverBaseURL = srv.URL })
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk", Obs("var", protocol.SeverityCritical, "var full"))}, nil))
	h.Deliver()
	clock.Advance(time.Minute)
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk")}, nil))
	h.Deliver()

	reqs := rc.requests()
	if len(reqs) != 3 {
		t.Fatalf("requests: %+v", reqs)
	}
	open, cancel, notice := reqs[0], reqs[1], reqs[2]
	if open.Path != pushoverMessages || field(t, open.Body, "priority") != 2.0 || field(t, open.Body, "retry") != 60.0 ||
		field(t, open.Body, "expire") != 600.0 || field(t, open.Body, "user") != testPoUserKey ||
		field(t, open.Body, "token") != testPoAPIToken || field(t, open.Body, "device") != "phone" {
		t.Fatalf("open: %s %s", open.Path, open.Body)
	}
	if cancel.Path != "/1/receipts/"+testPoReceipt+"/cancel.json" {
		t.Fatalf("cancel: %s", cancel.Path)
	}
	if notice.Path != pushoverMessages || field(t, notice.Body, "priority") != -1.0 {
		t.Fatalf("notice: %s %s", notice.Path, notice.Body)
	}
}

// SendTest builds the new kinds too: Pushover through the base URL
// override, ntfy through its pinned ca_file; an ntfy server with another
// certificate fails as tls_error. Failed tests never show a secret: the
// ntfy sinks carry a token and the Pushover sink its keys.
func TestSendTestPushKinds(t *testing.T) {
	rc := pushoverFake()
	poSrv := httptest.NewServer(rc)
	defer poSrv.Close()
	ntfySrv := pushtest.New(t, pushtest.Reply{Body: `{"id":"x"}`})
	c := DefaultConfig(t, nil)
	c.Sinks = []map[string]any{
		{"id": "po", "type": "pushover", "pushover": map[string]any{
			"user_key_file": writeFile(t, "user", []byte(testPoUserKey)), "api_token_file": writeFile(t, "tok", []byte(testPoAPIToken)),
		}},
		{"id": "pinned", "type": "ntfy", "ntfy": map[string]any{
			"server_url": ntfySrv.URL, "topic": "t", "ca_file": caFile(t, ntfySrv.Server), "token_file": writeFile(t, "ntfy", []byte(testNtfyToken)),
		}},
		{"id": "system", "type": "ntfy", "ntfy": map[string]any{
			"server_url": ntfySrv.URL, "topic": "t", "token_file": writeFile(t, "ntfy", []byte(testNtfyToken)),
		}},
	}
	secrets := []string{testNtfyToken, testPoUserKey, testPoAPIToken}
	noSecret := func(name string, err error) {
		t.Helper()
		for _, s := range secrets {
			if strings.Contains(err.Error(), s) {
				t.Fatalf("%s: error leaks a secret: %v", name, err)
			}
		}
	}
	cfg := c.Parse(t)
	if err := engine.SendTest(ctx, cfg, "pushover:po", engine.TestOptions{Timeout: 5 * time.Second, PushoverBaseURL: poSrv.URL}); err != nil {
		t.Fatalf("pushover: %v", err)
	}
	if reqs := rc.requests(); len(reqs) != 1 || field(t, reqs[0].Body, "priority") != 0.0 {
		t.Fatalf("pushover test: %+v", reqs)
	}
	if err := engine.SendTest(ctx, cfg, "ntfy:pinned", engine.TestOptions{Timeout: 5 * time.Second}); err != nil {
		t.Fatalf("ntfy pinned: %v", err)
	}
	if reqs := ntfySrv.Requests(); len(reqs) != 1 || field(t, reqs[0].Body, "sequence_id") != nil ||
		reqs[0].Header.Get("Authorization") != "Bearer "+testNtfyToken {
		t.Fatalf("ntfy test: %+v", reqs)
	}
	err := engine.SendTest(ctx, cfg, "ntfy:system", engine.TestOptions{Timeout: 5 * time.Second})
	if sink.ErrorKindOf(err) != api.SinkTLSError {
		t.Fatalf("ntfy without ca_file: %v (kind %s)", err, sink.ErrorKindOf(err))
	}
	noSecret("ntfy:system", err)

	// Pushover refuses the keys (400) and then fails on the server (500).
	for _, status := range []int{http.StatusBadRequest, http.StatusInternalServerError} {
		bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"user":"invalid","errors":["user identifier is not a valid user, group, or subscribed user key"],"status":0,"request":"`+testPoRequestID+`"}`)
		}))
		err := engine.SendTest(ctx, cfg, "pushover:po", engine.TestOptions{Timeout: 5 * time.Second, PushoverBaseURL: bad.URL})
		bad.Close()
		if err == nil {
			t.Fatalf("pushover %d: no error", status)
		}
		noSecret("pushover "+strconv.Itoa(status), err)
	}
}
