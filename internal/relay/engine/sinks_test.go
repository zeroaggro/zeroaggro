package engine_test

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/engine"
	. "github.com/zeroaggro/zeroaggro/internal/relay/engine/enginetest"
	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/mail/mailtest"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
	"github.com/zeroaggro/zeroaggro/pkg/sink/webhook"
)

const testWebhookSecret = "whsec_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func writeFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// hookReceiver is a fake webhook endpoint that verifies every signature
// and records the payloads.
type hookReceiver struct {
	t      *testing.T
	clock  *Clock
	status int // answer; 0 = 204

	mu       sync.Mutex
	payloads []webhook.Payload
}

func (r *hookReceiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	if err := webhook.Verify(testWebhookSecret, req.Header.Get(webhook.SignatureHeader), body, r.clock.Now(), 0); err != nil {
		r.t.Errorf("signature: %v", err)
	}
	var p webhook.Payload
	if err := json.Unmarshal(body, &p); err != nil {
		r.t.Errorf("payload: %v", err)
	}
	r.mu.Lock()
	r.payloads = append(r.payloads, p)
	status := r.status
	r.mu.Unlock()
	if status == 0 {
		status = http.StatusNoContent
	}
	w.WriteHeader(status)
}

func (r *hookReceiver) events() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, p := range r.payloads {
		out = append(out, string(p.Event)+" "+p.Issue.Title)
	}
	return out
}

func webhookEntry(t *testing.T, id, url string, minSev protocol.Severity, tags ...string) map[string]any {
	return map[string]any{
		"id": id, "type": "webhook", "min_severity": string(minSev), "route_tags": tags,
		"webhook": map[string]any{"url": url, "secret_file": writeFile(t, "secret", []byte(testWebhookSecret+"\n"))},
	}
}

func telegramEntry(t *testing.T, id string, chat int64, baseURL string, tags ...string) map[string]any {
	return map[string]any{
		"id": id, "type": "telegram", "route_tags": tags,
		"telegram": map[string]any{"bot_token_file": writeFile(t, "tok", []byte(BotToken+"\n")), "chat_id": chat, "api_base_url": baseURL},
	}
}

// A LAN webhook over plain http gets the signed lifecycle of the issues
// that reach its threshold; a held occurrence keeps its updates and real
// resolve below the threshold.
func TestWebhookSinkDeliversLifecycle(t *testing.T) {
	clock := NewClock(T0)
	recv := &hookReceiver{t: t, clock: clock}
	srv := httptest.NewServer(recv)
	defer srv.Close()
	c := DefaultConfig(t, nil)
	c.Sinks = []map[string]any{webhookEntry(t, "lan", srv.URL+"/hook", protocol.SeverityWarn, "ops")}
	h := NewHarness(t, c, clock, nil)

	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk",
		Obs("var", protocol.SeverityCritical, "var full", "ops"),
		Obs("tmp", protocol.SeverityInfo, "tmp busy", "ops"), // below the threshold
		Obs("home", protocol.SeverityCritical, "home full"),  // not routed
	)}, nil))
	h.Deliver()
	if got := recv.events(); len(got) != 1 || got[0] != "issue.opened var full" {
		t.Fatalf("after open: %q", got)
	}

	clock.Advance(time.Minute)
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk",
		Obs("var", protocol.SeverityInfo, "var almost full", "ops"), // held: sticky
		Obs("tmp", protocol.SeverityInfo, "tmp busy", "ops"),
		Obs("home", protocol.SeverityCritical, "home full"),
	)}, nil))
	h.Deliver()
	clock.Advance(time.Minute)
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk")}, nil))
	h.Deliver()
	want := []string{"issue.opened var full", "issue.updated var almost full", "issue.resolved var almost full"}
	if got := recv.events(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("lifecycle: %q, want %q", got, want)
	}
	recv.mu.Lock()
	for _, p := range recv.payloads {
		if p.SinkID != "webhook:lan" {
			t.Errorf("sink_id %q", p.SinkID)
		}
	}
	recv.mu.Unlock()

	// Webhooks need no refresh: a refresh pass makes no request.
	if err := h.Engine.RefreshMessages(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(recv.events()); n != 3 {
		t.Fatalf("refresh posted: %d events", n)
	}
}

// A failed delivery logs the error kind (sink.ErrorKindOf) and is retried.
func TestSinkDeliveryFailureLogsKind(t *testing.T) {
	clock := NewClock(T0)
	recv := &hookReceiver{t: t, clock: clock, status: http.StatusBadGateway}
	srv := httptest.NewServer(recv)
	defer srv.Close()
	c := DefaultConfig(t, nil)
	c.Sinks = []map[string]any{webhookEntry(t, "lan", srv.URL, protocol.SeverityInfo)}
	var buf syncBuffer
	h := NewHarnessWith(t, c, clock, nil, func(o *engine.Options) {
		o.Logger = slog.New(slog.NewTextHandler(&buf, nil))
	})
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk", Obs("var", protocol.SeverityWarn, "var full"))}, nil))
	h.Deliver()
	if log := buf.String(); !strings.Contains(log, "delivery failed") || !strings.Contains(log, "kind=server_error") || !strings.Contains(log, "sink=webhook:lan") {
		t.Fatalf("log: %s", log)
	}
	if strings.Contains(buf.String(), testWebhookSecret) {
		t.Fatal("log contains the webhook secret")
	}
	recv.mu.Lock()
	recv.status = 0
	recv.mu.Unlock()
	clock.Advance(time.Hour)
	h.Deliver()
	if got := recv.events(); len(got) != 2 || got[1] != "issue.opened var full" {
		t.Fatalf("retry: %q", got)
	}
}

// An email sink mails one thread per occurrence through its own SMTP
// server over STARTTLS, verified against its ca_file as server_name.
func TestEmailSinkDeliversThroughSMTP(t *testing.T) {
	f := mailtest.NewServer(t, mailtest.Options{StartTLS: true})
	clock := NewClock(T0)
	c := DefaultConfig(t, nil)
	c.Sinks = []map[string]any{{
		"id": "ops", "type": "email", "min_severity": "critical",
		"email": map[string]any{
			"to": []string{"ops@example.org", "oncall@example.org"},
			"smtp": map[string]any{
				"host": "smtp.home.arpa", "port": 587, "tls": "starttls", "username": "relay",
				"password_file": writeFile(t, "pw", []byte("smtp-pw-123\n")), "from": "ZeroAggro <relay@Home.Example>",
				"ca_file": writeFile(t, "ca.pem", f.CertPEM()), "server_name": "localhost",
			},
		},
	}}
	var dialed []string
	h := NewHarnessWith(t, c, clock, nil, func(o *engine.Options) {
		o.SMTPDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialed = append(dialed, addr)
			return (&net.Dialer{}).DialContext(ctx, network, f.Addr())
		}
	})
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk",
		Obs("var", protocol.SeverityCritical, "var full"), Obs("tmp", protocol.SeverityWarn, "tmp busy"))}, nil))
	h.Deliver()
	clock.Advance(time.Minute)
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk")}, nil))
	h.Deliver()

	msgs := f.Messages()
	if len(msgs) != 2 {
		t.Fatalf("mails: %d", len(msgs))
	}
	if !strings.Contains(msgs[0], "var full") || strings.Contains(strings.Join(msgs, ""), "tmp busy") {
		t.Fatalf("open mail: %s", msgs[0])
	}
	if !strings.Contains(msgs[0], "@home.example>") {
		t.Fatalf("Message-ID domain is not the sender's: %s", msgs[0])
	}
	if !strings.Contains(msgs[1], "In-Reply-To:") {
		t.Fatalf("resolve mail is not a reply: %s", msgs[1])
	}
	if len(dialed) == 0 || dialed[0] != "smtp.home.arpa:587" {
		t.Fatalf("dialed %v", dialed)
	}
	var rcpts int
	for _, cmd := range f.Commands() {
		if strings.HasPrefix(cmd.Line, "RCPT") {
			rcpts++
			if !cmd.TLS {
				t.Fatalf("%q sent before TLS", cmd.Line)
			}
		}
	}
	if rcpts != 4 {
		t.Fatalf("RCPT commands: %d, want 2 per mail", rcpts)
	}
}

// SendTest sends one test message through a configured sink by ID; https
// trusts the sink's ca_file instead of the system roots.
func TestSendTest(t *testing.T) {
	clock := NewClock(time.Now())
	recv := &hookReceiver{t: t, clock: clock}
	srv := httptest.NewTLSServer(recv)
	defer srv.Close()
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})

	pinned := webhookEntry(t, "pinned", srv.URL, protocol.SeverityInfo)
	pinned["webhook"].(map[string]any)["ca_file"] = writeFile(t, "ca.pem", caPEM)
	c := DefaultConfig(t, nil)
	c.Sinks = []map[string]any{pinned, webhookEntry(t, "system", srv.URL, protocol.SeverityInfo)}
	cfg := c.Parse(t)

	if err := engine.SendTest(ctx, cfg, "webhook:pinned", engine.TestOptions{Timeout: 5 * time.Second}); err != nil {
		t.Fatalf("pinned: %v", err)
	}
	if got := recv.events(); len(got) != 1 || !strings.HasPrefix(got[0], string(webhook.EventTest)) {
		t.Fatalf("test event: %q", got)
	}
	err := engine.SendTest(ctx, cfg, "webhook:system", engine.TestOptions{Timeout: 5 * time.Second})
	if err == nil || sink.ErrorKindOf(err) != api.SinkTLSError {
		t.Fatalf("self-signed without ca_file: %v (kind %s)", err, sink.ErrorKindOf(err))
	}
	err = engine.SendTest(ctx, cfg, "webhook:nope", engine.TestOptions{Timeout: time.Second})
	if !errors.Is(err, engine.ErrUnknownSink) || !strings.Contains(err.Error(), "webhook:pinned, webhook:system") {
		t.Fatalf("unknown sink: %v", err)
	}
}

// Legacy telegram routes and sinks[] coexist: RetainSinks keeps both, and
// a sinks[] Telegram chat with a threshold opens only critical issues.
func TestSinksCoexistWithLegacyTelegram(t *testing.T) {
	tg := NewTelegram(t)
	clock := NewClock(T0)
	c := DefaultConfig(t, tg)
	c.Sinks = []map[string]any{{
		"id": "family", "type": "telegram", "min_severity": "critical",
		"telegram": map[string]any{"bot_token_file": writeFile(t, "tok", []byte(BotToken+"\n")), "chat_id": -300, "api_base_url": tg.Srv.URL},
	}}
	h := NewHarness(t, c, clock, tg)
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk",
		Obs("var", protocol.SeverityCritical, "var full"), Obs("tmp", protocol.SeverityWarn, "tmp busy"))}, nil))
	h.Deliver()
	if n := len(tg.Live(DefaultChat)); n != 2 {
		t.Fatalf("legacy default chat: %d messages", n)
	}
	if n := len(tg.Live(-300)); n != 1 {
		t.Fatalf("critical-only chat: %d messages", n)
	}
	// Startup (RetainSinks, Reroute) keeps the rows of both kinds of sink.
	runCtx, cancel := context.WithCancel(ctx)
	if err := h.Engine.Start(runCtx); err != nil {
		t.Fatal(err)
	}
	cancel()
	h.Engine.Wait()
	cands, err := h.Store.RefreshCandidates(ctx, nil)
	if err != nil || len(cands) != 3 {
		t.Fatalf("live messages after startup: %d %v", len(cands), err)
	}
}
