package engine_test

import (
	"context"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/engine"
	. "github.com/zeroaggro/zeroaggro/internal/relay/engine/enginetest"
	"github.com/zeroaggro/zeroaggro/pkg/mail/mailtest"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// A withdrawal (route-tag change) still pending when the issue resolves is
// delivered as a withdrawal on every kind: the webhook posts nothing, the
// email sends no "resolved" mail, Telegram removes its message (review 1
// P3-1, PR #165).
func TestPendingWithdrawalIsNotARealResolve(t *testing.T) {
	const chat = int64(-600)
	tg := NewTelegram(t)
	clock := NewClock(T0)
	recv := &hookReceiver{t: t, clock: clock}
	srv := httptest.NewServer(recv)
	defer srv.Close()
	f := mailtest.NewServer(t, mailtest.Options{StartTLS: true})
	c := DefaultConfig(t, nil)
	c.Sinks = []map[string]any{
		webhookEntry(t, "lan", srv.URL, protocol.SeverityInfo, "ops"),
		{
			"id": "ops", "type": "email", "route_tags": []string{"ops"},
			"email": map[string]any{
				"to": []string{"ops@example.org"},
				"smtp": map[string]any{
					"host": "smtp.home.arpa", "port": 587, "tls": "starttls", "from": "relay@home.example",
					"ca_file": writeFile(t, "ca.pem", f.CertPEM()), "server_name": "localhost",
				},
			},
		},
		telegramEntry(t, "family", chat, tg.Srv.URL, "ops"),
	}
	h := NewHarnessWith(t, c, clock, tg, func(o *engine.Options) {
		o.SMTPDialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, f.Addr())
		}
	})
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk", Obs("var", protocol.SeverityCritical, "var full", "ops"))}, nil))
	h.Deliver()
	if len(recv.events()) != 1 || len(f.Messages()) != 1 || len(tg.Live(chat)) != 1 {
		t.Fatalf("setup: webhook %q, %d mails, telegram %v", recv.events(), len(f.Messages()), tg.Live(chat))
	}
	clock.Advance(time.Minute)
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk", Obs("var", protocol.SeverityCritical, "var full", "home"))}, nil))
	clock.Advance(time.Minute)
	h.Ingest("nas-01", Batch(clock.Now(), []protocol.Snapshot{Snap("nas/disk")}, nil)) // resolves before delivery
	h.Deliver()

	if got := recv.events(); len(got) != 1 {
		t.Fatalf("webhook after the withdrawal: %q, want only the open", got)
	}
	if msgs := f.Messages(); len(msgs) != 1 {
		t.Fatalf("mails after the withdrawal: %d, want only the open:\n%s", len(msgs), strings.Join(msgs, "\n---\n"))
	}
	if live := tg.Live(chat); len(live) != 0 {
		t.Fatalf("telegram kept its message: %v", live)
	}
}
