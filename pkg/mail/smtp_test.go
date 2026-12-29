package mail

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/quotedprintable"
	"net"
	netmail "net/mail"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/mail/mailtest"
)

// fakeSMTP is the shared fake SMTP server (mailtest.Server).
type fakeSMTP = mailtest.Server

type fakeCmd = mailtest.Command

func newFakeSMTP(t *testing.T, startTLS, implicit bool) *fakeSMTP {
	t.Helper()
	return mailtest.NewServer(t, mailtest.Options{StartTLS: startTLS, Implicit: implicit})
}

func fakeMailer(t *testing.T, f *fakeSMTP, mode TLSMode) *SMTP {
	t.Helper()
	m, err := NewSMTP(SMTPConfig{
		Addr: f.Addr(), TLS: mode, Username: "user", Password: "s3cret-pw",
		From: "ZeroAggro <noreply@example.com>", RootCAs: f.Pool(), SendTimeout: 10 * time.Second,
		Now: func() time.Time { return time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

var testMsg = Message{To: []string{"alice@example.com"}, Subject: "Bitte bestätigen", Text: "Hällo Alice,\n.leading dot line\n" + strings.Repeat("x", 120) + "\nza_v_token\n"}

// The STARTTLS happy path: plain greeting and EHLO, then STARTTLS, and
// everything after it (AUTH, MAIL, RCPT, DATA) over TLS.
func TestSMTPStartTLS(t *testing.T) {
	f := newFakeSMTP(t, true, false)
	if err := fakeMailer(t, f, TLSStartTLS).Send(context.Background(), testMsg); err != nil {
		t.Fatalf("Send: %v", err)
	}
	cmds := f.Commands()
	sawStartTLS := false
	for _, c := range cmds {
		verb := strings.ToUpper(strings.SplitN(c.Line, " ", 2)[0])
		if verb == "STARTTLS" {
			sawStartTLS = true
			continue
		}
		if verb == "AUTH" || verb == "MAIL" || verb == "RCPT" || verb == "DATA" {
			if !c.TLS {
				t.Fatalf("%q sent before TLS; commands %+v", verb, cmds)
			}
		}
	}
	if !sawStartTLS {
		t.Fatalf("no STARTTLS in %+v", cmds)
	}
	wantAuth(t, cmds)
	checkMessage(t, f.Messages())
}

// A server that does not offer STARTTLS gets nothing: no AUTH (the
// password), no MAIL, no DATA.
func TestSMTPRefusesWithoutStartTLS(t *testing.T) {
	f := newFakeSMTP(t, false, false)
	err := fakeMailer(t, f, TLSStartTLS).Send(context.Background(), testMsg)
	if !errors.Is(err, errNoStartTLS) || !Permanent(err) {
		t.Fatalf("Send to a server without STARTTLS: %v; want the permanent no-STARTTLS error", err)
	}
	for _, c := range f.Commands() {
		verb := strings.ToUpper(strings.SplitN(c.Line, " ", 2)[0])
		if verb != "EHLO" && verb != "HELO" && verb != "QUIT" {
			t.Fatalf("sent %q to a server without STARTTLS", c.Line)
		}
		if strings.Contains(c.Line, base64.StdEncoding.EncodeToString([]byte("s3cret-pw"))) {
			t.Fatal("password crossed the wire")
		}
	}
	if len(f.Messages()) != 0 {
		t.Fatal("message sent without TLS")
	}
}

func TestSMTPImplicitTLS(t *testing.T) {
	f := newFakeSMTP(t, false, true)
	if err := fakeMailer(t, f, TLSImplicit).Send(context.Background(), testMsg); err != nil {
		t.Fatalf("Send: %v", err)
	}
	for _, c := range f.Commands() {
		if !c.TLS {
			t.Fatalf("%q not over TLS", c.Line)
		}
		if strings.EqualFold(c.Line, "STARTTLS") {
			t.Fatal("STARTTLS on an implicit TLS connection")
		}
	}
	wantAuth(t, f.Commands())
	checkMessage(t, f.Messages())
}

// A certificate the client does not trust is a permanent failure, and no
// credentials are sent.
func TestSMTPUntrustedCertificate(t *testing.T) {
	f := newFakeSMTP(t, true, false)
	m := fakeMailer(t, f, TLSStartTLS)
	m.cfg.RootCAs = x509.NewCertPool()
	err := m.Send(context.Background(), testMsg)
	if err == nil || !Permanent(err) {
		t.Fatalf("Send with an untrusted certificate: %v; want a permanent error", err)
	}
	for _, c := range f.Commands() {
		if strings.HasPrefix(strings.ToUpper(c.Line), "AUTH") {
			t.Fatal("AUTH sent after a failed handshake")
		}
	}
}

func wantAuth(t *testing.T, cmds []fakeCmd) {
	t.Helper()
	want := "AUTH PLAIN " + base64.StdEncoding.EncodeToString([]byte("\x00user\x00s3cret-pw"))
	for _, c := range cmds {
		if c.Line == want {
			return
		}
	}
	t.Fatalf("no %q in %+v", want, cmds)
}

// checkMessage parses the one received message and checks its headers and
// that the quoted-printable body decodes to the text with CRLF breaks.
func checkMessage(t *testing.T, got []string) {
	t.Helper()
	if len(got) != 1 {
		t.Fatalf("got %d messages, want 1", len(got))
	}
	for _, line := range strings.Split(got[0], "\r\n") {
		if len(line) > 998 {
			t.Fatalf("line of %d bytes", len(line))
		}
	}
	msg, err := netmail.ReadMessage(strings.NewReader(got[0]))
	if err != nil {
		t.Fatalf("parse message: %v\n%s", err, got[0])
	}
	h := msg.Header
	subject, err := new(mime.WordDecoder).DecodeHeader(h.Get("Subject"))
	if err != nil || subject != testMsg.Subject {
		t.Fatalf("Subject %q (%v), want %q", h.Get("Subject"), err, testMsg.Subject)
	}
	if strings.ContainsFunc(h.Get("Subject"), func(r rune) bool { return r > 127 }) {
		t.Fatalf("Subject header not encoded: %q", h.Get("Subject"))
	}
	for k, want := range map[string]string{
		"From":                      `"ZeroAggro" <noreply@example.com>`,
		"To":                        "<alice@example.com>",
		"Date":                      "Sat, 12 Dec 2026 10:00:00 +0000",
		"Mime-Version":              "1.0",
		"Content-Type":              "text/plain; charset=utf-8",
		"Content-Transfer-Encoding": "quoted-printable",
	} {
		if got := h.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if id := h.Get("Message-Id"); !strings.HasPrefix(id, "<") || !strings.HasSuffix(id, "@example.com>") {
		t.Errorf("Message-ID %q", id)
	}
	body, err := io.ReadAll(quotedprintable.NewReader(msg.Body))
	if err != nil {
		t.Fatal(err)
	}
	want := strings.ReplaceAll(testMsg.Text, "\n", "\r\n")
	if strings.TrimRight(string(body), "\r\n") != strings.TrimRight(want, "\r\n") {
		t.Fatalf("body %q, want %q", body, want)
	}
}

// Header injection: CR/LF or other control characters in To, Subject or
// From are refused before any connection is made.
func TestHeaderInjectionRefused(t *testing.T) {
	f := newFakeSMTP(t, true, false)
	m := fakeMailer(t, f, TLSStartTLS)
	for _, msg := range []Message{
		{To: []string{"alice@example.com\r\nBcc: eve@example.com"}, Subject: "x", Text: "x"},
		{To: []string{"alice@example.com\nBcc: eve@example.com"}, Subject: "x", Text: "x"},
		{To: []string{"Alice <alice@example.com>"}, Subject: "x", Text: "x"},
		{To: []string{"alice@example.com, eve@example.com"}, Subject: "x", Text: "x"},
		{To: []string{"not an address"}, Subject: "x", Text: "x"},
		{To: []string{"alice@example.com"}, Subject: "hi\r\nBcc: eve@example.com", Text: "x"},
		{To: []string{"alice@example.com"}, Subject: "tab\tin subject", Text: "x"},
		{To: []string{"alice@example.com"}, Subject: "bad \xff utf8", Text: "x"},
		{To: []string{"alice@example.com"}, Subject: "x", Text: "nul \x00 byte"},
	} {
		if err := m.Send(context.Background(), msg); !errors.Is(err, ErrInvalid) || !Permanent(err) {
			t.Errorf("Send(%q, %q): %v; want ErrInvalid", msg.To, msg.Subject, err)
		}
	}
	if cmds := f.Commands(); len(cmds) != 0 {
		t.Fatalf("invalid messages reached the server: %+v", cmds)
	}
	for _, from := range []string{"noreply@example.com\r\nBcc: eve@example.com", "a@b, c@d", "nobody"} {
		if _, err := NewSMTP(SMTPConfig{Addr: "smtp.example.com:587", From: from}); err == nil {
			t.Errorf("NewSMTP accepted sender %q", from)
		}
	}
}

func TestNewSMTPConfig(t *testing.T) {
	ok := SMTPConfig{Addr: "smtp.example.com:587", From: "noreply@example.com"}
	if s, err := NewSMTP(ok); err != nil || s.cfg.TLS != TLSStartTLS {
		t.Fatalf("NewSMTP(%+v) = %v, TLS %q; want starttls by default", ok, err, s.cfg.TLS)
	}
	for _, c := range []SMTPConfig{
		{Addr: "smtp.example.com", From: "noreply@example.com"},
		{Addr: "smtp.example.com:465", TLS: "none", From: "noreply@example.com"},
		{Addr: "smtp.example.com:465", TLS: "plain", From: "noreply@example.com"},
		{Addr: "smtp.example.com:587", Username: "u", From: "noreply@example.com"},
		{Addr: "smtp.example.com:587", Password: "only-password", From: "noreply@example.com"},
	} {
		_, err := NewSMTP(c)
		if err == nil {
			t.Errorf("NewSMTP(%+v) accepted", c)
		} else if strings.Contains(err.Error(), "only-password") {
			t.Errorf("error leaks the password: %v", err)
		}
	}
}

// A cancelled context ends a Send stuck on a server that never answers.
func TestSMTPContextCancel(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err == nil {
			accepted <- c // never greets
		}
	}()
	m, err := NewSMTP(SMTPConfig{Addr: ln.Addr().String(), From: "noreply@example.com", SendTimeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- m.Send(ctx, testMsg) }()
	c := <-accepted
	defer c.Close()
	cancel()
	select {
	case err := <-done:
		if err == nil || Permanent(err) {
			t.Fatalf("cancelled Send: %v; want a temporary error", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Send ignored the cancelled context")
	}
}

func TestLogMailer(t *testing.T) {
	var buf strings.Builder
	var mu sync.Mutex
	l := Log{Logger: newTestLogger(&buf, &mu)}
	if err := l.Send(context.Background(), testMsg); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	out := buf.String()
	mu.Unlock()
	for _, want := range []string{`"msg":"` + LogMessage + `"`, `"to":"alice@example.com"`, `"text":`, "za_v_token"} {
		if !strings.Contains(out, want) {
			t.Fatalf("log %s lacks %s", out, want)
		}
	}
	if err := l.Send(context.Background(), Message{To: []string{"a@example.com\r\nBcc: x@y"}, Subject: "x"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Log accepted an injected header: %v", err)
	}
}

// A refused recipient is a permanent failure that LogAttrs reports by step
// and reply code only: the server's 550 text quotes the address, which must
// never reach a log. (The cloud Outbox test checks its log line.)
func TestSMTPRejectedRecipientLogsNoAddress(t *testing.T) {
	f := newFakeSMTP(t, true, false)
	f.RejectRcpt = true
	m := fakeMailer(t, f, TLSStartTLS)
	err := m.Send(context.Background(), testMsg)
	var se *StepError
	if !errors.As(err, &se) || se.Step != "RCPT TO" || !Permanent(err) {
		t.Fatalf("Send to a refused recipient: %v; want a permanent RCPT TO step error", err)
	}
	if !strings.Contains(err.Error(), "alice@example.com") {
		t.Fatalf("error %q does not quote the address; the test no longer covers the leak", err)
	}
	if out := fmt.Sprint(LogAttrs(err)...); strings.Contains(out, "alice@example.com") || strings.Contains(out, "recipient unknown") || !strings.Contains(out, "550") {
		t.Fatalf("LogAttrs %s: want the code, not the reply", out)
	}
}

func newTestLogger(w io.Writer, mu *sync.Mutex) *slog.Logger {
	return slog.New(slog.NewJSONHandler(lockedWriter{mu: mu, w: w}, nil))
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// verbs returns the command verbs f got, in order.
func verbs(f *fakeSMTP) []string {
	var out []string
	for _, c := range f.Commands() {
		out = append(out, strings.ToUpper(strings.SplitN(c.Line, " ", 2)[0]))
	}
	return out
}

func count(xs []string, x string) int {
	n := 0
	for _, v := range xs {
		if v == x {
			n++
		}
	}
	return n
}

var threeRcpts = []string{"alice@example.com", "bob@example.com", "carol@example.org"}

// Several recipients go out in one transaction: one MAIL, one RCPT each,
// one DATA, and the To header names all of them.
func TestSMTPMultipleRecipientsOneTransaction(t *testing.T) {
	f := newFakeSMTP(t, true, false)
	m := testMsg
	m.To = threeRcpts
	if err := fakeMailer(t, f, TLSStartTLS).Send(context.Background(), m); err != nil {
		t.Fatalf("Send: %v", err)
	}
	v := verbs(f)
	if count(v, "MAIL") != 1 || count(v, "RCPT") != 3 || count(v, "DATA") != 1 {
		t.Fatalf("commands %v; want one MAIL, three RCPT, one DATA", v)
	}
	for _, c := range f.Commands() {
		if strings.HasPrefix(strings.ToUpper(c.Line), "RCPT") && !strings.Contains(c.Line, "@example.") {
			t.Fatalf("odd RCPT %q", c.Line)
		}
	}
	msgs := f.Messages()
	if len(msgs) != 1 {
		t.Fatalf("%d messages, want 1", len(msgs))
	}
	parsed, err := netmail.ReadMessage(strings.NewReader(msgs[0]))
	if err != nil {
		t.Fatal(err)
	}
	list, err := parsed.Header.AddressList("To")
	if err != nil || len(list) != 3 {
		t.Fatalf("To header %q (%v), want three addresses", parsed.Header.Get("To"), err)
	}
	for i, a := range list {
		if a.Address != threeRcpts[i] {
			t.Errorf("To[%d] = %q, want %q", i, a.Address, threeRcpts[i])
		}
	}
}

// All or nothing: when the server refuses one recipient, the transaction is
// reset before DATA, so the accepted recipients get nothing either, and
// Send fails with the permanent RCPT TO step error.
func TestSMTPRefusedRecipientAbortsBeforeData(t *testing.T) {
	f := newFakeSMTP(t, true, false)
	f.RejectAddr = "bob@example.com"
	m := testMsg
	m.To = threeRcpts
	err := fakeMailer(t, f, TLSStartTLS).Send(context.Background(), m)
	var se *StepError
	if !errors.As(err, &se) || se.Step != "RCPT TO" || !Permanent(err) {
		t.Fatalf("Send: %v; want a permanent RCPT TO step error", err)
	}
	v := verbs(f)
	if count(v, "DATA") != 0 || len(f.Messages()) != 0 {
		t.Fatalf("commands %v: DATA sent after a refused recipient", v)
	}
	if count(v, "RCPT") != 2 {
		t.Fatalf("commands %v: want RCPT to stop at the refused one", v)
	}
	if count(v, "RSET") != 1 || v[len(v)-1] != "QUIT" {
		t.Fatalf("commands %v: want RSET then QUIT", v)
	}
	if strings.Contains(err.Error(), "Hällo") || strings.Contains(err.Error(), "s3cret-pw") {
		t.Fatalf("error leaks text or password: %v", err)
	}
}

func TestValidateRecipients(t *testing.T) {
	many := make([]string, MaxRecipients+1)
	for i := range many {
		many[i] = fmt.Sprintf("u%d@example.com", i)
	}
	long := strings.Repeat("a", MaxAddressBytes) + "@example.com"
	for name, to := range map[string][]string{
		"none":          nil,
		"empty list":    {},
		"too many":      many,
		"duplicate":     {"alice@example.com", "bob@example.com", "Alice@example.com"},
		"one bad":       {"alice@example.com", "Eve <eve@example.com>"},
		"injected":      {"alice@example.com", "bob@example.com\r\nBcc: eve@example.com"},
		"too long":      {long},
		"empty address": {""},
		"ip literal":    {"alice@[127.0.0.1]"},
		"ipv6 literal":  {"alice@[IPv6:::1]"},
		"zero width":    {"ali\u200bce@example.com"},
		"line sep":      {"alice@example.com\u2028"},
		"nbsp":          {"alice\u00a0@example.com"},
		"bom":           {"\ufeffalice@example.com"},
	} {
		m := testMsg
		m.To = to
		if err := m.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: Validate = %v, want ErrInvalid", name, err)
		}
	}
	m := testMsg
	m.To = many[:MaxRecipients]
	if err := m.Validate(); err != nil {
		t.Fatalf("%d recipients: %v", MaxRecipients, err)
	}
}

// Message IDs and Auto-Submitted must not carry anything that could inject
// a header: they are refused before any connection.
func TestThreadingHeaderInjectionRefused(t *testing.T) {
	f := newFakeSMTP(t, true, false)
	mailer := fakeMailer(t, f, TLSStartTLS)
	refs := make([]string, MaxReferences+1)
	for i := range refs {
		refs[i] = fmt.Sprintf("<r%d@example.com>", i)
	}
	bad := []string{
		"",
		"plain@example.com",
		"<no-at>",
		"<@example.com>",
		"<left@>",
		"<a@b>\r\nBcc: eve@example.com",
		"<a@b\r\nBcc: eve@example.com>",
		"<a\n@b>",
		"<a b@c>",
		"<a@b> <c@d>",
		"<a@@b>",
		"<a..b@c>",
		"<.a@b>",
		"<a@b.>",
		"<a@[127.0.0.1]>",
		"<a\x00@b>",
		"<ä@b>",
		"<" + strings.Repeat("a", MaxMessageIDBytes) + "@b>",
	}
	for _, id := range bad {
		for _, set := range []func(*Message){
			func(m *Message) { m.MessageID = id },
			func(m *Message) { m.InReplyTo = id },
			func(m *Message) { m.References = []string{"<ok@example.com>", id} },
		} {
			m := testMsg
			set(&m)
			if m.MessageID == "" && m.InReplyTo == "" && len(m.References) == 0 {
				continue // "" means "no header" for the single-ID fields
			}
			if err := mailer.Send(context.Background(), m); !errors.Is(err, ErrInvalid) || !Permanent(err) {
				t.Errorf("Send with ID %q: %v; want ErrInvalid", id, err)
			} else if strings.Contains(err.Error(), "eve@example.com") {
				t.Errorf("error quotes the bad ID: %v", err)
			}
		}
	}
	for _, m := range []Message{
		func() Message { m := testMsg; m.References = refs; return m }(),
		func() Message { m := testMsg; m.AutoSubmitted = "auto-replied"; return m }(),
		func() Message { m := testMsg; m.AutoSubmitted = "auto-generated\r\nBcc: eve@example.com"; return m }(),
	} {
		if err := mailer.Send(context.Background(), m); !errors.Is(err, ErrInvalid) {
			t.Errorf("Send(%+v): %v; want ErrInvalid", m.AutoSubmitted, err)
		}
	}
	if cmds := f.Commands(); len(cmds) != 0 {
		t.Fatalf("invalid messages reached the server: %+v", cmds)
	}
}

// The threading headers are rendered as given; Message-ID is the given one
// instead of a random one.
func TestThreadingHeadersRendered(t *testing.T) {
	f := newFakeSMTP(t, false, true)
	m := testMsg
	m.MessageID = "<za-0123abcd@example.com>"
	m.InReplyTo = "<za-root@example.com>"
	m.References = make([]string, MaxReferences)
	for i := range m.References {
		m.References[i] = fmt.Sprintf("<za-%02d.%s@mail.example.com>", i, strings.Repeat("x", 180))
	}
	m.AutoSubmitted = AutoGenerated
	if err := fakeMailer(t, f, TLSImplicit).Send(context.Background(), m); err != nil {
		t.Fatalf("Send: %v", err)
	}
	got := f.Messages()
	for _, line := range strings.Split(got[0], "\r\n") {
		if len(line) > 998 {
			t.Fatalf("line of %d bytes", len(line))
		}
	}
	parsed, err := netmail.ReadMessage(strings.NewReader(got[0]))
	if err != nil {
		t.Fatal(err)
	}
	h := parsed.Header
	if id := h.Get("Message-Id"); id != m.MessageID {
		t.Errorf("Message-ID %q, want %q", id, m.MessageID)
	}
	if v := h.Get("In-Reply-To"); v != m.InReplyTo {
		t.Errorf("In-Reply-To %q, want %q", v, m.InReplyTo)
	}
	if v := strings.Fields(h.Get("References")); strings.Join(v, " ") != strings.Join(m.References, " ") {
		t.Errorf("References %q, want %q", v, m.References)
	}
	if v := h.Get("Auto-Submitted"); v != AutoGenerated {
		t.Errorf("Auto-Submitted %q", v)
	}
	// Without them: a random Message-ID and none of the optional headers.
	f2 := newFakeSMTP(t, false, true)
	if err := fakeMailer(t, f2, TLSImplicit).Send(context.Background(), testMsg); err != nil {
		t.Fatal(err)
	}
	checkMessage(t, f2.Messages())
	plain, _ := netmail.ReadMessage(strings.NewReader(f2.Messages()[0]))
	for _, k := range []string{"In-Reply-To", "References", "Auto-Submitted"} {
		if _, ok := plain.Header[k]; ok {
			t.Errorf("unset %s rendered", k)
		}
	}
}

// SMTPConfig.DialContext opens the connection in both TLS modes, and TLS
// verifies the certificate for the configured host, not for whatever the
// dialer connected to.
func TestSMTPCustomDialer(t *testing.T) {
	for _, mode := range []TLSMode{TLSStartTLS, TLSImplicit} {
		t.Run(string(mode), func(t *testing.T) {
			f := newFakeSMTP(t, mode == TLSStartTLS, mode == TLSImplicit)
			_, port, _ := net.SplitHostPort(f.Addr())
			var mu sync.Mutex
			var dialed []string
			cfg := SMTPConfig{
				// The certificate names "localhost"; the dialer routes it to
				// the fake server's loopback address.
				Addr: net.JoinHostPort("localhost", port), TLS: mode, From: "noreply@example.com",
				RootCAs: f.Pool(), SendTimeout: 10 * time.Second,
				DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
					mu.Lock()
					dialed = append(dialed, network+" "+addr)
					mu.Unlock()
					return (&net.Dialer{}).DialContext(ctx, network, f.Addr())
				},
			}
			m, err := NewSMTP(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := m.Send(context.Background(), testMsg); err != nil {
				t.Fatalf("Send: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if want := "tcp " + cfg.Addr; len(dialed) != 1 || dialed[0] != want {
				t.Fatalf("dialed %v, want [%s]", dialed, want)
			}
			if len(f.Messages()) != 1 {
				t.Fatal("no message through the custom dialer")
			}
		})
	}
	for _, mode := range []TLSMode{TLSStartTLS, TLSImplicit} {
		t.Run("certificate for another host/"+string(mode), func(t *testing.T) {
			f := newFakeSMTP(t, mode == TLSStartTLS, mode == TLSImplicit)
			m, err := NewSMTP(SMTPConfig{
				Addr: "mail.example.net:465", TLS: mode, From: "noreply@example.com", RootCAs: f.Pool(),
				DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, network, f.Addr())
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := m.Send(context.Background(), testMsg); err == nil || !Permanent(err) {
				t.Fatalf("Send to a host the certificate does not name: %v; want a permanent error", err)
			}
			if len(f.Messages()) != 0 {
				t.Fatal("message sent over an unverified connection")
			}
			for _, c := range f.Commands() {
				if v := strings.ToUpper(strings.SplitN(c.Line, " ", 2)[0]); v == "AUTH" || v == "MAIL" {
					t.Fatalf("%s sent over an unverified connection", v)
				}
			}
		})
	}
	for _, mode := range []TLSMode{TLSStartTLS, TLSImplicit} {
		t.Run("server name overrides the host/"+string(mode), func(t *testing.T) {
			f := newFakeSMTP(t, mode == TLSStartTLS, mode == TLSImplicit)
			m, err := NewSMTP(SMTPConfig{
				Addr: "mail.example.net:465", TLS: mode, From: "noreply@example.com", RootCAs: f.Pool(),
				ServerName: "localhost", // the certificate's name
				DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, network, f.Addr())
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := m.Send(context.Background(), testMsg); err != nil {
				t.Fatalf("Send verified as the server name: %v", err)
			}
		})
	}
	t.Run("dialer error", func(t *testing.T) {
		refused := errors.New("dial refused by policy")
		m, err := NewSMTP(SMTPConfig{
			Addr: "mail.example.net:587", From: "noreply@example.com",
			DialContext: func(context.Context, string, string) (net.Conn, error) { return nil, refused },
		})
		if err != nil {
			t.Fatal(err)
		}
		err = m.Send(context.Background(), testMsg)
		var se *StepError
		if !errors.Is(err, refused) || !errors.As(err, &se) || !strings.HasPrefix(se.Step, "connect ") {
			t.Fatalf("Send: %v; want the dialer's error as the connect step", err)
		}
	})
}

func TestSMTPTemporaryRecipientRefusal(t *testing.T) {
	f := newFakeSMTP(t, true, false)
	f.RejectAddr = "bob@example.com"
	f.RejectCode = "450 4.2.1"
	m := testMsg
	m.To = threeRcpts
	err := fakeMailer(t, f, TLSStartTLS).Send(context.Background(), m)
	var se *StepError
	if !errors.As(err, &se) || se.Step != "RCPT TO" || Permanent(err) {
		t.Fatalf("Send: %v; want a temporary RCPT TO step error", err)
	}
	if v := verbs(f); count(v, "DATA") != 0 || len(f.Messages()) != 0 {
		t.Fatalf("commands %v: DATA sent after a refused recipient", v)
	}
}

// A long non-ASCII subject is folded between its encoded-words: every
// header line stays short, and unfolding then decoding gives it back.
func TestSMTPLongSubjectFolded(t *testing.T) {
	for name, subject := range map[string]string{
		"non-ascii": strings.Repeat("\u00e4", MaxSubjectRunes),
		"mixed":     strings.Repeat("Disk f\u00fcll on host-", MaxSubjectRunes/23),
		"ascii":     strings.Repeat("a", MaxSubjectRunes),
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeSMTP(t, true, false)
			m := testMsg
			m.Subject = subject
			if err := m.Validate(); err != nil {
				t.Fatal(err)
			}
			if err := fakeMailer(t, f, TLSStartTLS).Send(context.Background(), m); err != nil {
				t.Fatalf("Send: %v", err)
			}
			raw := f.Messages()[0]
			head, _, _ := strings.Cut(raw, "\r\n\r\n")
			for _, line := range strings.Split(head, "\r\n") {
				if len(line) > 998 {
					t.Fatalf("header line of %d bytes: %.60q...", len(line), line)
				}
			}
			msg, err := netmail.ReadMessage(strings.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			got, err := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
			if err != nil || got != subject {
				t.Fatalf("decoded subject %q (%v), want %q", got, err, subject)
			}
		})
	}
}

type permanentErr struct{ permanent bool }

func (e permanentErr) Error() string     { return "classified" }
func (e permanentErr) IsPermanent() bool { return e.permanent }

func TestPermanentHonoursIsPermanent(t *testing.T) {
	wrap := func(e error) error { return &StepError{Step: "connect mail.example.net:25", Err: e} }
	if !Permanent(wrap(permanentErr{true})) {
		t.Error("IsPermanent() true in the chain: want permanent")
	}
	if Permanent(wrap(permanentErr{false})) {
		t.Error("IsPermanent() false in the chain: want temporary")
	}
}
