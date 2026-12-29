package imapcoll_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
	"github.com/zeroaggro/zeroaggro/internal/relay/collector/collectortest"
	"github.com/zeroaggro/zeroaggro/internal/relay/collector/imapcoll"
)

const (
	testUser     = "relay@example.org"
	testPassword = "s3cret-Pa55word-xyz"
)

// now is the test clock.
var now = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

// password is the test credential type.
type password = collectortest.Secret

// spy records what clients did to the mailbox. Any write or read-write
// SELECT is a violation of the read-only guarantee.
type spy struct {
	mu         sync.Mutex
	violations []string
	selects    int
	// bodyFetches counts FETCH commands that ask for a body section.
	bodyFetches int
}

func (s *spy) violate(what string) error {
	s.mu.Lock()
	s.violations = append(s.violations, what)
	s.mu.Unlock()
	return &imap.Error{Type: imap.StatusResponseTypeNo, Text: "read-only test server"}
}

// spySession wraps a memserver session and fails on every write.
type spySession struct {
	imapserver.Session
	spy      *spy
	echoPass bool
	// stall, if set, blocks every FETCH after the start of its first
	// response until the channel is closed.
	stall chan struct{}
}

func (s *spySession) Login(username, password string) error {
	if err := s.Session.Login(username, password); err != nil {
		if s.echoPass {
			// A hostile server echoing the credentials: the collector must
			// never repeat this text.
			return &imap.Error{Type: imap.StatusResponseTypeNo, Code: imap.ResponseCodeAuthenticationFailed,
				Text: "bad login " + username + " / " + password}
		}
		return err
	}
	return nil
}

func (s *spySession) Select(mailbox string, options *imap.SelectOptions) (*imap.SelectData, error) {
	s.spy.mu.Lock()
	s.spy.selects++
	s.spy.mu.Unlock()
	if options == nil || !options.ReadOnly {
		return nil, s.spy.violate("SELECT read-write " + mailbox)
	}
	return s.Session.Select(mailbox, options)
}

func (s *spySession) Create(string, *imap.CreateOptions) error { return s.spy.violate("CREATE") }
func (s *spySession) Delete(string) error                      { return s.spy.violate("DELETE") }
func (s *spySession) Rename(string, string, *imap.RenameOptions) error {
	return s.spy.violate("RENAME")
}
func (s *spySession) Append(string, imap.LiteralReader, *imap.AppendOptions) (*imap.AppendData, error) {
	return nil, s.spy.violate("APPEND")
}
func (s *spySession) Expunge(*imapserver.ExpungeWriter, *imap.UIDSet) error {
	return s.spy.violate("EXPUNGE")
}
func (s *spySession) Store(*imapserver.FetchWriter, imap.NumSet, *imap.StoreFlags, *imap.StoreOptions) error {
	return s.spy.violate("STORE")
}
func (s *spySession) Copy(imap.NumSet, string) (*imap.CopyData, error) {
	return nil, s.spy.violate("COPY")
}

// Fetch refuses a non-peek body fetch (it would set \Seen).
func (s *spySession) Fetch(w *imapserver.FetchWriter, numSet imap.NumSet, options *imap.FetchOptions) error {
	for _, bs := range options.BodySection {
		if !bs.Peek {
			return s.spy.violate("FETCH BODY without PEEK")
		}
	}
	if len(options.BodySection) > 0 {
		s.spy.mu.Lock()
		s.spy.bodyFetches++
		s.spy.mu.Unlock()
	}
	if s.stall != nil {
		w.CreateMessage(1).WriteUID(1) // a response begun, never finished
		<-s.stall
		return &imap.Error{Type: imap.StatusResponseTypeNo, Text: "stalled"}
	}
	return s.Session.Fetch(w, numSet, options)
}

type discardLogger struct{}

func (discardLogger) Printf(string, ...any) {}

// testServer is an in-process IMAP server over loopback.
type testServer struct {
	t    *testing.T
	ca   *collectortest.CA
	user *imapmemserver.User
	spy  *spy
	addr *net.TCPAddr
}

type serverOpts struct {
	starttls bool // plain listener with STARTTLS (else implicit TLS)
	noTLS    bool // plain listener without STARTTLS
	echoPass bool
	// stallFetch makes every FETCH hang mid-response.
	stallFetch bool
}

func newServer(t *testing.T, o serverOpts) *testServer {
	t.Helper()
	ts := &testServer{t: t, ca: collectortest.NewCA(t), spy: &spy{}}
	var stall chan struct{}
	if o.stallFetch {
		stall = make(chan struct{})
	}
	mem := imapmemserver.New()
	ts.user = imapmemserver.NewUser(testUser, testPassword)
	if err := ts.user.Create("INBOX", nil); err != nil {
		t.Fatal(err)
	}
	mem.AddUser(ts.user)
	tlsCfg := &tls.Config{Certificates: []tls.Certificate{ts.ca.Server}, MinVersion: tls.VersionTLS12}
	opts := &imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return &spySession{Session: mem.NewSession(), spy: ts.spy, echoPass: o.echoPass, stall: stall}, nil, nil
		},
		Caps:   imap.CapSet{imap.CapIMAP4rev1: {}},
		Logger: discardLogger{},
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case o.noTLS:
		opts.InsecureAuth = true
	case o.starttls:
		opts.TLSConfig = tlsCfg
	default:
		ln = tls.NewListener(ln, tlsCfg)
	}
	ts.addr = ln.Addr().(*net.TCPAddr)
	srv := imapserver.New(opts)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		if stall != nil {
			close(stall)
		}
		_ = srv.Close()
		ts.checkReadOnly()
	})
	return ts
}

// checkReadOnly fails the test if any client wrote to the mailbox.
func (ts *testServer) checkReadOnly() {
	ts.t.Helper()
	ts.spy.mu.Lock()
	defer ts.spy.mu.Unlock()
	if len(ts.spy.violations) > 0 {
		ts.t.Errorf("read-only violated: %v", ts.spy.violations)
	}
}

// mail is a test message.
type mail struct {
	from, subject string
	at            time.Time
	// raw replaces the generated message (headers + body) when set.
	raw  string
	body string
}

func (m mail) bytes() []byte {
	if m.raw != "" {
		return []byte(strings.ReplaceAll(m.raw, "\n", "\r\n"))
	}
	body := m.body
	if body == "" {
		body = "hello"
	}
	s := fmt.Sprintf("From: %s\nTo: %s\nSubject: %s\nDate: %s\nMessage-ID: <%d@test>\nContent-Type: text/plain; charset=utf-8\n\n%s\n",
		m.from, testUser, m.subject, m.at.Format(time.RFC1123Z), m.at.UnixNano(), body)
	return []byte(strings.ReplaceAll(s, "\n", "\r\n"))
}

// add appends mails to folder (bypassing the read-only spy).
func (ts *testServer) add(folder string, mails ...mail) {
	ts.t.Helper()
	for _, m := range mails {
		at := m.at
		if at.IsZero() {
			at = now.Add(-time.Hour)
		}
		if _, err := ts.user.Append(folder, bytes.NewReader(m.bytes()), &imap.AppendOptions{Time: at}); err != nil {
			ts.t.Fatal(err)
		}
	}
}

// recreate deletes and re-creates folder, which changes its UIDVALIDITY.
func (ts *testServer) recreate(folder string) {
	ts.t.Helper()
	if err := ts.user.Delete(folder); err != nil {
		ts.t.Fatal(err)
	}
	if err := ts.user.Create(folder, nil); err != nil {
		ts.t.Fatal(err)
	}
}

// unseen returns the number of mails in folder without \Seen.
func (ts *testServer) unseen(folder string) (unseen, total uint32) {
	ts.t.Helper()
	sd, err := ts.user.Status(folder, &imap.StatusOptions{NumUnseen: true, NumMessages: true})
	if err != nil {
		ts.t.Fatal(err)
	}
	return *sd.NumUnseen, *sd.NumMessages
}

// config returns a collector config for this server with rules.
func (ts *testServer) config(rules ...imapcoll.RuleConfig) imapcoll.Config {
	return imapcoll.Config{
		Host:     "127.0.0.1",
		Port:     ts.addr.Port,
		CAFile:   ts.ca.File,
		Username: testUser,
		Rules:    rules,
	}
}

// logBuf captures the collector's log output.
type logBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// newCollector compiles cfg with the test password.
func newCollector(t *testing.T, cfg imapcoll.Config, pw string, routeTags ...string) (*imapcoll.Collector, *logBuf) {
	t.Helper()
	s, err := cfg.Compile(password(pw))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	logs := &logBuf{}
	return imapcoll.New(s, routeTags, slog.New(slog.NewTextHandler(logs, nil))), logs
}

// collect runs one Collect with a bounded context.
func collect(t *testing.T, c *imapcoll.Collector, at time.Time, prev collector.State) (collector.Result, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return c.Collect(ctx, at, prev)
}

func mustCollect(t *testing.T, c *imapcoll.Collector, at time.Time, prev collector.State) collector.Result {
	t.Helper()
	res, err := collect(t, c, at, prev)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if !json.Valid(res.State) {
		t.Fatalf("state is not JSON: %s", res.State)
	}
	return res
}

func kindOf(err error) collector.FailureKind {
	var ce *collector.Error
	if errors.As(err, &ce) {
		return ce.Kind
	}
	return ""
}

func b64enc(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// wrap breaks s into lines of n bytes.
func wrap(s string, n int) string {
	var b strings.Builder
	for len(s) > n {
		b.WriteString(s[:n])
		b.WriteByte('\n')
		s = s[n:]
	}
	b.WriteString(s)
	return b.String()
}
