package mail

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	netmail "net/mail"
	"net/smtp"
	"net/textproto"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
)

// TLSMode is how the SMTP mailer secures its connection. There is no
// plaintext mode: credentials and mail never cross the network unencrypted.
type TLSMode string

// TLS modes.
const (
	// TLSStartTLS connects in plaintext and upgrades with STARTTLS before
	// anything else (usually port 587). A server that does not offer
	// STARTTLS is refused: nothing is sent.
	TLSStartTLS TLSMode = "starttls"
	// TLSImplicit speaks TLS from the first byte (usually port 465).
	TLSImplicit TLSMode = "tls"
)

// ParseTLSMode parses "starttls" (also the default for "") or "tls".
func ParseTLSMode(s string) (TLSMode, error) {
	switch m := TLSMode(strings.ToLower(strings.TrimSpace(s))); m {
	case "", TLSStartTLS:
		return TLSStartTLS, nil
	case TLSImplicit:
		return m, nil
	}
	return "", fmt.Errorf("unknown TLS mode %q (want starttls or tls)", s)
}

// SMTP defaults.
const (
	DefaultDialTimeout = 10 * time.Second
	DefaultSendTimeout = 30 * time.Second
)

// SMTPConfig configures an SMTP mailer.
type SMTPConfig struct {
	// Addr is the server's host:port.
	Addr string
	// TLS is the connection security; default TLSStartTLS.
	TLS TLSMode
	// Username and Password, if set, authenticate with AUTH PLAIN, which
	// is only ever sent over TLS. Both or neither.
	Username string
	Password string
	// From is the sender, a bare address or "Name <address>".
	From string
	// DialTimeout bounds connecting (TCP and, for TLSImplicit, the TLS
	// handshake); default DefaultDialTimeout.
	DialTimeout time.Duration
	// DialContext, if set, opens the TCP connection to Addr for both TLS
	// modes (e.g. a dialer that refuses private addresses). The TLS
	// handshake runs over the returned connection and verifies the
	// certificate for Addr's host. nil = a net.Dialer.
	DialContext func(ctx context.Context, network, addr string) (net.Conn, error)
	// SendTimeout bounds one whole Send, dial included; default
	// DefaultSendTimeout. A shorter context deadline wins.
	SendTimeout time.Duration
	// RootCAs verifies the server certificate; nil = the system roots.
	RootCAs *x509.CertPool
	// ServerName, if set, is the name the server certificate is verified
	// for (e.g. a LAN server reached by IP address); "" = Addr's host.
	ServerName string
	// LocalName is the EHLO name; default "localhost".
	LocalName string
	// Now is the clock for the Date header; default time.Now.
	Now func() time.Time
}

// SMTP sends mail through one SMTP server, always over TLS (see TLSMode),
// one connection and one transaction per message: every recipient gets it,
// or (a refused RCPT TO) none does. It never logs or returns a message's
// text, and its errors never contain the password.
type SMTP struct {
	cfg  SMTPConfig
	host string
	from *netmail.Address
}

// NewSMTP checks cfg and returns the mailer. It does not connect.
func NewSMTP(cfg SMTPConfig) (*SMTP, error) {
	host, port, err := net.SplitHostPort(cfg.Addr)
	if err != nil || host == "" || port == "" {
		return nil, fmt.Errorf("mail: SMTP address %q must be host:port", cfg.Addr)
	}
	if cfg.TLS, err = ParseTLSMode(string(cfg.TLS)); err != nil {
		return nil, fmt.Errorf("mail: %w", err)
	}
	if (cfg.Username == "") != (cfg.Password == "") {
		return nil, errors.New("mail: SMTP username and password must be set together")
	}
	from, err := ParseAddress(cfg.From)
	if err != nil {
		return nil, fmt.Errorf("mail: sender: %w", err)
	}
	// The From header is one unfolded line: refuse a sender (a long display
	// name) that would push it past RFC 5322's 998-byte line limit.
	if n := len("From: ") + len(from.String()); n > maxLineBytes {
		return nil, fmt.Errorf("mail: sender: %w", invalidf("From header of %d bytes exceeds %d", n, maxLineBytes))
	}
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = DefaultDialTimeout
	}
	if cfg.SendTimeout <= 0 {
		cfg.SendTimeout = DefaultSendTimeout
	}
	if cfg.LocalName == "" {
		cfg.LocalName = "localhost"
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.DialContext == nil {
		cfg.DialContext = (&net.Dialer{}).DialContext
	}
	return &SMTP{cfg: cfg, host: host, from: from}, nil
}

// errNoStartTLS: the server does not offer STARTTLS; nothing was sent.
var errNoStartTLS error = &refusal{msg: "mail: SMTP server does not offer STARTTLS; refusing to send in plaintext", kind: api.SinkTLSError}

// errNoAuth: credentials are configured but the server offers no AUTH.
var errNoAuth error = &refusal{msg: "mail: SMTP server does not offer AUTH", kind: api.SinkAuthFailed}

// StepError is a failed step of the SMTP conversation. Its Error text
// includes the server's reply, which can quote the recipient address: log
// it only through [LogAttrs].
type StepError struct {
	// Step is the SMTP step that failed: "connect <addr>", "SMTP greeting",
	// "EHLO", "STARTTLS", "AUTH", "MAIL FROM", "RCPT TO" or "DATA".
	Step string
	Err  error
}

func (e *StepError) Error() string { return "mail: " + e.Step + ": " + e.Err.Error() }

func (e *StepError) Unwrap() error { return e.Err }

// LogAttrs returns what may be logged about a failed send, as slog
// key-value pairs: the failed step, the SMTP reply code (0 without a
// reply), whether it was permanent and whether the send timed out or was
// cancelled. Never the error text: an SMTP reply, like a 550 to RCPT TO,
// can quote the recipient's address.
func LogAttrs(err error) []any {
	step := "other"
	var se *StepError
	switch {
	case errors.As(err, &se):
		step = se.Step
	case errors.Is(err, ErrInvalid):
		step = "invalid message"
	case errors.Is(err, errNoStartTLS):
		step = "STARTTLS offered"
	case errors.Is(err, errNoAuth):
		step = "AUTH offered"
	}
	code := 0
	var tpe *textproto.Error
	if errors.As(err, &tpe) {
		code = tpe.Code
	}
	var cve *tls.CertificateVerificationError
	return []any{
		"step", step,
		"code", code,
		"permanent", Permanent(err),
		"certificate", errors.As(err, &cve),
		"timeout", errors.Is(err, context.DeadlineExceeded),
		"cancelled", errors.Is(err, context.Canceled),
	}
}

// Send delivers m: validate, connect (TLS from the start or via required
// STARTTLS), authenticate if configured, then MAIL, one RCPT per recipient
// and DATA. If the server refuses any recipient, Send resets the
// transaction (RSET, QUIT) before DATA, so nobody gets the mail, and
// returns the RCPT TO step error.
func (s *SMTP) Send(ctx context.Context, m Message) error {
	if err := m.Validate(); err != nil {
		return err
	}
	to := make([]*netmail.Address, len(m.To))
	for i, addr := range m.To {
		to[i], _ = ParseRecipient(addr) // validated above
	}
	msg, err := s.compose(to, m)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.SendTimeout)
	defer cancel()

	serverName := s.host
	if s.cfg.ServerName != "" {
		serverName = s.cfg.ServerName
	}
	tlsCfg := &tls.Config{ServerName: serverName, RootCAs: s.cfg.RootCAs, MinVersion: tls.VersionTLS12}
	conn, err := s.connect(ctx, tlsCfg)
	if err != nil {
		return &StepError{Step: "connect " + s.cfg.Addr, Err: err}
	}
	// The deadline bounds every read and write; cancelling ctx closes the
	// connection, which unblocks them at once.
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	c, err := smtp.NewClient(conn, s.host)
	if err != nil {
		_ = conn.Close()
		return &StepError{Step: "SMTP greeting", Err: err}
	}
	defer c.Close()
	if err := s.dialog(c, tlsCfg, to, msg); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("mail: send: %w (%w)", ctx.Err(), err)
		}
		return err
	}
	return nil
}

// connect opens the connection through cfg.DialContext within DialTimeout
// and, for TLSImplicit, completes the TLS handshake over it.
func (s *SMTP) connect(ctx context.Context, tlsCfg *tls.Config) (net.Conn, error) {
	dctx, cancel := context.WithTimeout(ctx, s.cfg.DialTimeout)
	defer cancel()
	conn, err := s.cfg.DialContext(dctx, "tcp", s.cfg.Addr)
	if err != nil {
		return nil, err
	}
	if s.cfg.TLS != TLSImplicit {
		return conn, nil
	}
	tc := tls.Client(conn, tlsCfg)
	if err := tc.HandshakeContext(dctx); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return tc, nil
}

// dialog runs the SMTP conversation after the greeting.
func (s *SMTP) dialog(c *smtp.Client, tlsCfg *tls.Config, to []*netmail.Address, msg []byte) error {
	if err := c.Hello(s.cfg.LocalName); err != nil {
		return &StepError{Step: "EHLO", Err: err}
	}
	if s.cfg.TLS == TLSStartTLS {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return errNoStartTLS
		}
		if err := c.StartTLS(tlsCfg); err != nil {
			return &StepError{Step: "STARTTLS", Err: err}
		}
	}
	if s.cfg.Username != "" {
		if ok, _ := c.Extension("AUTH"); !ok {
			return errNoAuth
		}
		// net/smtp's PLAIN refuses a connection without TLS, and the
		// connection is always TLS here.
		if err := c.Auth(smtp.PlainAuth("", s.cfg.Username, s.cfg.Password, s.host)); err != nil {
			return &StepError{Step: "AUTH", Err: err}
		}
	}
	if err := c.Mail(s.from.Address); err != nil {
		return &StepError{Step: "MAIL FROM", Err: err}
	}
	for _, a := range to {
		if err := c.Rcpt(a.Address); err != nil {
			// All or nothing: abort the transaction before DATA, so the
			// recipients accepted so far get nothing either.
			_ = c.Reset()
			_ = c.Quit()
			return &StepError{Step: "RCPT TO", Err: err}
		}
	}
	w, err := c.Data()
	if err != nil {
		return &StepError{Step: "DATA", Err: err}
	}
	if _, err := w.Write(msg); err != nil {
		return &StepError{Step: "DATA", Err: err}
	}
	if err := w.Close(); err != nil {
		return &StepError{Step: "DATA", Err: err}
	}
	_ = c.Quit() // the server has accepted the message
	return nil
}

// compose renders the RFC 5322 message: headers, then the body. Header
// values come only from validated input (Validate). Multi-value headers
// fold one value per line, and the subject folds between its RFC 2047
// encoded-words, so no line passes 998 bytes. The body is the text as
// quoted-printable UTF-8, or, with HTML, a multipart/alternative of the
// text and the HTML, each quoted-printable (see writeAlternative).
func (s *SMTP) compose(to []*netmail.Address, m Message) ([]byte, error) {
	msgID := m.MessageID
	if msgID == "" {
		var id [16]byte
		_, _ = rand.Read(id[:])
		domain := s.from.Address[strings.LastIndexByte(s.from.Address, '@')+1:]
		msgID = "<" + hex.EncodeToString(id[:]) + "@" + domain + ">"
	}
	rcpts := make([]string, len(to))
	for i, a := range to {
		rcpts[i] = a.String()
	}
	headers := [][2]string{
		{"From", s.from.String()},
		{"To", strings.Join(rcpts, ",\r\n ")},
		{"Subject", foldSubject(m.Subject)},
		{"Date", s.cfg.Now().Format(time.RFC1123Z)},
		{"Message-ID", msgID},
	}
	if m.InReplyTo != "" {
		headers = append(headers, [2]string{"In-Reply-To", m.InReplyTo})
	}
	if len(m.References) > 0 {
		headers = append(headers, [2]string{"References", strings.Join(m.References, "\r\n ")})
	}
	if m.AutoSubmitted != "" {
		headers = append(headers, [2]string{"Auto-Submitted", m.AutoSubmitted})
	}
	headers = append(headers, [2]string{"MIME-Version", "1.0"})
	var boundary string
	if m.HTML == "" {
		headers = append(headers,
			[2]string{"Content-Type", plainType},
			[2]string{"Content-Transfer-Encoding", "quoted-printable"},
		)
	} else {
		boundary = newBoundary()
		headers = append(headers, [2]string{"Content-Type", mime.FormatMediaType("multipart/alternative", map[string]string{"boundary": boundary})})
	}
	var b bytes.Buffer
	for _, h := range headers {
		b.WriteString(h[0] + ": " + h[1] + "\r\n")
	}
	b.WriteString("\r\n")
	var err error
	if boundary == "" {
		err = writeQP(&b, m.Text)
		b.WriteString("\r\n")
	} else {
		err = writeAlternative(&b, boundary, m.Text, m.HTML)
	}
	if err != nil {
		return nil, fmt.Errorf("mail: encode body: %w", err)
	}
	return b.Bytes(), nil
}

// maxLineBytes is RFC 5322's limit on one line, CRLF excluded.
const maxLineBytes = 998

// Content types of the body parts.
const (
	plainType = "text/plain; charset=utf-8"
	htmlType  = "text/html; charset=utf-8"
)

// boundaryPrefix starts every multipart boundary. Its "=_" can never
// occur in a quoted-printable body, which spells "=" as "=3D", so no body
// line can be mistaken for a boundary (RFC 2045 6.7, RFC 2046 5.1.1).
const boundaryPrefix = "=_za_"

// newBoundary returns a fresh multipart boundary: boundaryPrefix and 128
// random bits in hex, 37 characters (RFC 2046 allows 70).
func newBoundary() string {
	var r [16]byte
	_, _ = rand.Read(r[:]) // crypto/rand.Read never fails (Go 1.24+)
	return boundaryPrefix + hex.EncodeToString(r[:])
}

// writeAlternative writes the multipart/alternative body: the text part,
// then the HTML part (RFC 2046 5.1.4: the preferred, richest last), each
// quoted-printable UTF-8, so no line passes 76 characters however long
// the HTML's lines are.
func writeAlternative(w io.Writer, boundary, text, html string) error {
	mw := multipart.NewWriter(w)
	if err := mw.SetBoundary(boundary); err != nil {
		return err
	}
	for _, p := range [...]struct{ ctype, body string }{{plainType, text}, {htmlType, html}} {
		pw, err := mw.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {p.ctype},
			"Content-Transfer-Encoding": {"quoted-printable"},
		})
		if err != nil {
			return err
		}
		if err := writeQP(pw, p.body); err != nil {
			return err
		}
	}
	return mw.Close()
}

// writeQP writes s quoted-printable with CRLF line breaks ("\n" and
// "\r\n" in s both become one CRLF).
func writeQP(w io.Writer, s string) error {
	qp := quotedprintable.NewWriter(w)
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\n", "\r\n")
	if _, err := io.WriteString(qp, s); err != nil {
		return err
	}
	return qp.Close()
}

// foldSubject RFC 2047-encodes subject and folds the result between its
// encoded-words. The encoder already splits a long non-ASCII subject into
// encoded-words of at most 75 bytes joined by spaces; folding inserts CRLF
// before those spaces. Unfolding removes only the CRLF, so readers decode
// the same subject. An ASCII subject is left as is: MaxSubjectRunes keeps
// it far below the line limit.
func foldSubject(subject string) string {
	return strings.ReplaceAll(mime.QEncoding.Encode("utf-8", subject), "?= =?", "?=\r\n =?")
}

// Permanent reports whether err means a retry cannot help: an invalid
// message, a server without STARTTLS or AUTH, a certificate that does not
// verify, a 5xx SMTP reply (e.g. bad credentials, unknown recipient), or
// an error in the chain that reports IsPermanent() true (e.g. a dialer
// that refuses a blocked address). Everything else (network errors,
// timeouts, 4xx replies) is temporary.
// Permanence is decided by explicit refusal types only, never by
// net.Error.Temporary (see .agents/mind/gotchas.md).
func Permanent(err error) bool {
	var tpe *textproto.Error
	var cve *tls.CertificateVerificationError
	var perm interface{ IsPermanent() bool }
	switch {
	case errors.Is(err, ErrInvalid), errors.Is(err, errNoStartTLS), errors.Is(err, errNoAuth):
		return true
	case errors.As(err, &cve):
		return true
	case errors.As(err, &perm) && perm.IsPermanent():
		return true
	case errors.As(err, &tpe):
		return tpe.Code >= 500
	}
	return false
}
