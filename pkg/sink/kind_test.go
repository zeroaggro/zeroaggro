package sink_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/mail"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
	"github.com/zeroaggro/zeroaggro/pkg/sink/email"
	"github.com/zeroaggro/zeroaggro/pkg/sink/telegram"
	"github.com/zeroaggro/zeroaggro/pkg/sink/webhook"
)

// guardRefusal stands in for the cloud SSRF guard's BlockedError (public/
// cannot import it): permanent, with the blocked_address kind.
type guardRefusal struct{}

func (guardRefusal) Error() string                    { return "blocked 10.0.0.1" }
func (guardRefusal) IsPermanent() bool                { return true }
func (guardRefusal) SinkErrorKind() api.SinkErrorKind { return api.SinkBlockedAddress }

func wrapURL(err error) error { return &url.Error{Op: "Post", URL: "https://x.example/", Err: err} }
func dialErr(err error) error { return &net.OpError{Op: "dial", Net: "tcp", Err: err} }

func smtpStep(step string, code int) error {
	return &mail.StepError{Step: step, Err: &textproto.Error{Code: code, Msg: "x"}}
}

func tgErr(status, code int, desc string) *telegram.APIError {
	return &telegram.APIError{Method: "sendMessage", StatusCode: status, ErrorCode: code, Description: desc}
}

// timeoutErr is a net.Error timeout that is not context.DeadlineExceeded.
type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

// emptyKind is a wrapper that defers to its cause.
type emptyKind struct{ err error }

func (e emptyKind) Error() string                  { return "wrap: " + e.err.Error() }
func (e emptyKind) Unwrap() error                  { return e.err }
func (emptyKind) SinkErrorKind() api.SinkErrorKind { return "" }

// Every kind of the enum is reachable, and each source maps as documented.
func TestErrorKindOf(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want api.SinkErrorKind
	}{
		{"nil", nil, api.SinkOK},

		// The SSRF guard's refusal wins over a wrapper and a timeout.
		{"blocked", guardRefusal{}, api.SinkBlockedAddress},
		{"webhook transport without a cause", &webhook.Error{Event: webhook.EventOpened, StatusCode: 0}, api.SinkUnreachable},
		{"blocked through wrappers", fmt.Errorf("deliver: %w", emptyKind{wrapURL(guardRefusal{})}), api.SinkBlockedAddress},
		{"blocked in smtp connect", &mail.StepError{Step: "connect smtp.example:465", Err: dialErr(guardRefusal{})}, api.SinkBlockedAddress},
		{"blocked beside a deadline", errors.Join(context.DeadlineExceeded, guardRefusal{}), api.SinkBlockedAddress},

		// Generic transport causes.
		{"refused", wrapURL(dialErr(syscall.ECONNREFUSED)), api.SinkUnreachable},
		{"dns", wrapURL(dialErr(&net.DNSError{Err: "no such host", Name: "x.example", IsNotFound: true})), api.SinkUnreachable},
		{"unclassified", errors.New("boom"), api.SinkUnreachable},
		{"deadline", fmt.Errorf("x: %w", context.DeadlineExceeded), api.SinkTimeout},
		{"os deadline", wrapURL(os.ErrDeadlineExceeded), api.SinkTimeout},
		{"net timeout", wrapURL(timeoutErr{}), api.SinkTimeout},
		{"unknown authority", wrapURL(&tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}), api.SinkTLSError},
		{"hostname", x509.HostnameError{Host: "x.example", Certificate: &x509.Certificate{}}, api.SinkTLSError},
		{"tls alert", tls.AlertError(40), api.SinkTLSError},
		{"record header", tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}, api.SinkTLSError},
		{"generic rate limit", fmt.Errorf("x: %w", rateLimited{}), api.SinkRateLimited},
		{"generic permanent", blocked{}, api.SinkRejected},

		// Webhook statuses.
		{"webhook 500", &webhook.Error{StatusCode: 500}, api.SinkServerError},
		{"webhook 503", &webhook.Error{StatusCode: 503}, api.SinkServerError},
		{"webhook 425", &webhook.Error{StatusCode: 425}, api.SinkServerError},
		{"webhook 404", &webhook.Error{StatusCode: 404}, api.SinkNotFound},
		{"webhook 410", &webhook.Error{StatusCode: 410}, api.SinkNotFound},
		{"webhook 401", &webhook.Error{StatusCode: 401}, api.SinkAuthFailed},
		{"webhook 403", &webhook.Error{StatusCode: 403}, api.SinkAuthFailed},
		{"webhook 429", &webhook.Error{StatusCode: 429}, api.SinkRateLimited},
		{"webhook 408", &webhook.Error{StatusCode: 408}, api.SinkTimeout},
		{"webhook 400", &webhook.Error{StatusCode: 400}, api.SinkRejected},
		{"webhook 301", &webhook.Error{StatusCode: 301}, api.SinkRejected},

		// SMTP replies.
		{"smtp 535", smtpStep("AUTH", 535), api.SinkAuthFailed},
		{"smtp 530", smtpStep("MAIL FROM", 530), api.SinkAuthFailed},
		{"smtp 550 rcpt", smtpStep("RCPT TO", 550), api.SinkNotFound},
		{"smtp 553 rcpt", smtpStep("RCPT TO", 553), api.SinkNotFound},
		{"smtp 550 data", smtpStep("DATA", 550), api.SinkRejected},
		{"smtp 554", smtpStep("DATA", 554), api.SinkRejected},
		{"smtp 421", smtpStep("SMTP greeting", 421), api.SinkServerError},
		{"smtp 451", smtpStep("RCPT TO", 451), api.SinkServerError},
		{"smtp connect timeout", &mail.StepError{Step: "connect x:465", Err: dialErr(timeoutErr{})}, api.SinkTimeout},

		// Telegram.
		{"telegram 429", tgErr(429, 429, "Too Many Requests: retry after 5"), api.SinkRateLimited},
		{"telegram 500", tgErr(500, 500, "Internal Server Error"), api.SinkServerError},
		{"telegram not an answer", tgErr(502, 0, "unreadable response"), api.SinkServerError},
		{"telegram 401", tgErr(401, 401, "Unauthorized"), api.SinkAuthFailed},
		{"telegram 403", tgErr(403, 403, "Forbidden: bot was kicked from the group chat"), api.SinkAuthFailed},
		{"telegram chat not found", tgErr(400, 400, "Bad Request: chat not found"), api.SinkNotFound},
		{"telegram 404", tgErr(404, 404, "Not Found"), api.SinkNotFound},
		{"telegram 400", tgErr(400, 400, "Bad Request: message text is empty"), api.SinkRejected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := sink.ErrorKindOf(tc.err); got != tc.want {
				t.Fatalf("ErrorKindOf(%v) = %q, want %q", tc.err, got, tc.want)
			}
		})
	}
}

// rateLimited is a 429 without any kind of its own.
type rateLimited struct{}

func (rateLimited) Error() string       { return "429" }
func (rateLimited) IsRateLimited() bool { return true }
func (rateLimited) IsUnavailable() bool { return true }

// Every kind classifies as itself through api, and SinkErrorKinds is the
// documented closed set.
func TestSinkErrorKindsClosed(t *testing.T) {
	want := "ok blocked_address unreachable timeout tls_error auth_failed not_found rate_limited rejected server_error invalid_config"
	var got []string
	for _, k := range api.SinkErrorKinds {
		if !k.Valid() {
			t.Errorf("%q not valid", k)
		}
		got = append(got, string(k))
	}
	if strings.Join(got, " ") != want {
		t.Fatalf("kinds = %v", got)
	}
	if api.SinkErrorKind("error").Valid() || api.SinkErrorKind("").Valid() {
		t.Fatal("an unknown kind is valid")
	}
}

// failingMailer fails every send with err.
type failingMailer struct{ err error }

func (m failingMailer) Send(context.Context, mail.Message) error { return m.err }

// recordingMailer records the sent messages.
type recordingMailer struct{ sent []mail.Message }

func (m *recordingMailer) Send(_ context.Context, msg mail.Message) error {
	m.sent = append(m.sent, msg)
	return nil
}

func newEmail(t *testing.T, m mail.Mailer, to ...string) *email.Sink {
	t.Helper()
	s, err := email.New(email.Options{Mailer: m, SinkID: "email:aaaaaaaaaaaaaaaaaaaaaaaaaa", MessageIDDomain: "example.com",
		Recipients: func(context.Context) ([]string, error) { return to, nil }})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The email sink's errors classify through its own seam (recipients,
// invalid message) and the mailer's (SMTP replies, dial causes).
func TestEmailErrorKinds(t *testing.T) {
	for _, tc := range []struct {
		name string
		m    mail.Mailer
		to   []string
		want api.SinkErrorKind
	}{
		{"no recipients", &recordingMailer{}, nil, api.SinkInvalidConfig},
		{"invalid recipients", &recordingMailer{}, []string{"not an address"}, api.SinkInvalidConfig},
		{"invalid message", failingMailer{fmt.Errorf("%w: header", mail.ErrInvalid)}, []string{"a@example.org"}, api.SinkInvalidConfig},
		{"535", failingMailer{smtpStep("AUTH", 535)}, []string{"a@example.org"}, api.SinkAuthFailed},
		{"blocked", failingMailer{&mail.StepError{Step: "connect x:465", Err: dialErr(guardRefusal{})}}, []string{"a@example.org"}, api.SinkBlockedAddress},
		{"refused", failingMailer{&mail.StepError{Step: "connect x:465", Err: dialErr(syscall.ECONNREFUSED)}}, []string{"a@example.org"}, api.SinkUnreachable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := newEmail(t, tc.m, tc.to...).SendTest(context.Background())
			if got := sink.ErrorKindOf(err); got != tc.want {
				t.Fatalf("ErrorKindOf(%v) = %q, want %q", err, got, tc.want)
			}
		})
	}
}

// The test mail goes to every recipient as an automatic mail that names
// no issue and joins no thread.
func TestEmailSendTest(t *testing.T) {
	m := &recordingMailer{}
	if err := newEmail(t, m, "a@example.org", "b@example.org").SendTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(m.sent) != 1 {
		t.Fatalf("%d mails", len(m.sent))
	}
	got := m.sent[0]
	if got.Subject != email.TestSubject || strings.Join(got.To, ",") != "a@example.org,b@example.org" ||
		got.MessageID != "" || got.InReplyTo != "" || len(got.References) != 0 || got.AutoSubmitted != mail.AutoGenerated ||
		!strings.Contains(got.Text, "test message") {
		t.Fatalf("test mail = %+v", got)
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("test mail invalid: %v", err)
	}
}

// The Telegram test is one loud sendMessage to the sink's chat; a Bot API
// refusal classifies like any other call's.
func TestTelegramSendTest(t *testing.T) {
	var (
		calls  []string
		bodies []string
		reply  = `{"ok":true,"result":{"message_id":7}}`
		status = http.StatusOK
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:])
		bodies = append(bodies, string(b))
		w.WriteHeader(status)
		_, _ = w.Write([]byte(reply))
	}))
	defer srv.Close()
	c, err := telegram.NewClient(telegram.ClientConfig{BotToken: "123:abc", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	s, err := telegram.NewSink(c, telegram.Options{ChatID: -100})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.SendTest(ctx); err != nil {
		t.Fatal(err)
	}
	if strings.Join(calls, ",") != "sendMessage" || !strings.Contains(bodies[0], `"chat_id":-100`) ||
		!strings.Contains(bodies[0], `"disable_notification":false`) || !strings.Contains(bodies[0], "test message") {
		t.Fatalf("calls %v, body %s", calls, bodies)
	}
	reply, status = `{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`, http.StatusForbidden
	if k := sink.ErrorKindOf(s.SendTest(ctx)); k != api.SinkAuthFailed {
		t.Fatalf("blocked bot: kind %q", k)
	}
}
