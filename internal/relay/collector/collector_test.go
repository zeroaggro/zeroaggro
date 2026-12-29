package collector_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

type nopCollector struct{}

func (nopCollector) Collect(context.Context, time.Time, collector.State) (collector.Result, error) {
	return collector.Result{}, nil
}

func validSpec() collector.Spec {
	return collector.Spec{ID: "mail", Name: "Mail", Interval: time.Minute, RouteTags: []string{"ops"}, Collector: nopCollector{}}
}

func TestSpecValidate(t *testing.T) {
	longest := strings.Repeat("a", collector.MaxCollectorIDLen)
	cases := []struct {
		name string
		edit func(*collector.Spec)
		ok   bool
	}{
		{"valid", func(*collector.Spec) {}, true},
		{"longest id", func(s *collector.Spec) { s.ID = longest }, true},
		{"id too long", func(s *collector.Spec) { s.ID = longest + "a" }, false},
		{"empty id", func(s *collector.Spec) { s.ID = "" }, false},
		{"slash in id", func(s *collector.Spec) { s.ID = "a/b" }, false},
		{"dot-dot id", func(s *collector.Spec) { s.ID = ".." }, false},
		{"colon in id", func(s *collector.Spec) { s.ID = "a:b" }, false},
		{"zero interval", func(s *collector.Spec) { s.Interval = 0 }, false},
		{"sub-second interval", func(s *collector.Spec) { s.Interval = time.Millisecond }, false},
		{"bad route tag", func(s *collector.Spec) { s.RouteTags = []string{"Ops"} }, false},
		{"no adapter", func(s *collector.Spec) { s.Collector = nil }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := validSpec()
			tc.edit(&s)
			if err := s.Validate(); (err == nil) != tc.ok {
				t.Fatalf("Validate() = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}

func TestSourceIDsOfLongestIDAreValid(t *testing.T) {
	id := strings.Repeat("x", collector.MaxCollectorIDLen)
	for _, src := range []protocol.SourceID{collector.SourceID(id), collector.HealthSourceID(id)} {
		if err := src.Validate(); err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		if !protocol.IsReservedSourceID(src) {
			t.Fatalf("%s is not reserved", src)
		}
	}
	if got := collector.SourceID("mail"); got != "zeroaggro/collector/mail" {
		t.Fatalf("SourceID = %s", got)
	}
	if got := collector.HealthSourceID("mail"); got != "zeroaggro/collector-health/mail" {
		t.Fatalf("HealthSourceID = %s", got)
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

func TestClassify(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want collector.FailureKind
	}{
		{"nil", nil, ""},
		{"classified", collector.Errorf(collector.KindAuth, "login refused"), collector.KindAuth},
		{"wrapped classified", fmt.Errorf("poll: %w", &collector.Error{Kind: collector.KindTLS, Err: errors.New("no STARTTLS")}), collector.KindTLS},
		{"deadline", fmt.Errorf("fetch: %w", context.DeadlineExceeded), collector.KindUnreachable},
		{"net error", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}, collector.KindUnreachable},
		{"net timeout", timeoutErr{}, collector.KindUnreachable},
		{"unknown CA", fmt.Errorf("handshake: %w", x509.UnknownAuthorityError{}), collector.KindTLS},
		{"hostname", x509.HostnameError{Host: "imap.example"}, collector.KindTLS},
		{"record header", tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}, collector.KindTLS},
		{"record header in url error", &url.Error{Op: "Get", URL: "https://ha.local", Err: tls.RecordHeaderError{Msg: "x"}}, collector.KindTLS},
		{"scheme mismatch", &url.Error{Op: "Get", URL: "https://ha.local", Err: http.ErrSchemeMismatch}, collector.KindTLS},
		{"remote alert", &net.OpError{Op: "remote error", Err: errors.New("tls: handshake failure")}, collector.KindTLS},
		{"other op error", &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset")}, collector.KindUnreachable},
		{"plain error", errors.New("unexpected reply"), collector.KindProtocol},
		{"invalid kind falls through", &collector.Error{Kind: "bogus", Err: errors.New("x")}, collector.KindProtocol},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := collector.Classify(tc.err); got != tc.want {
				t.Fatalf("Classify(%v) = %q, want %q", tc.err, got, tc.want)
			}
		})
	}
}

// The TLS failures crypto/tls really returns are classified as KindTLS,
// also through net/http's *url.Error (which is a net.Error).
func TestClassifyRealTLSFailures(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {})

	t.Run("tls dial to plain-HTTP port", func(t *testing.T) {
		srv := httptest.NewServer(ok)
		defer srv.Close()
		conn, err := tls.Dial("tcp", srv.Listener.Addr().String(), &tls.Config{ServerName: "localhost", MinVersion: tls.VersionTLS12})
		if err == nil {
			conn.Close()
			t.Fatal("handshake succeeded")
		}
		var rh tls.RecordHeaderError
		if !errors.As(err, &rh) {
			t.Fatalf("want tls.RecordHeaderError, got %#v", err)
		}
		if got := collector.Classify(err); got != collector.KindTLS {
			t.Fatalf("Classify(%v) = %q", err, got)
		}
	})

	t.Run("https client on plain-HTTP port", func(t *testing.T) {
		srv := httptest.NewServer(ok)
		defer srv.Close()
		_, err := tlsGet(t, "https://"+srv.Listener.Addr().String(), &tls.Config{MinVersion: tls.VersionTLS12})
		if got := collector.Classify(err); got != collector.KindTLS {
			t.Fatalf("Classify(%v) = %q", err, got)
		}
	})

	t.Run("server sends an alert", func(t *testing.T) {
		srv := httptest.NewUnstartedServer(ok)
		srv.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert, MinVersion: tls.VersionTLS12}
		srv.StartTLS()
		defer srv.Close()
		roots := x509.NewCertPool()
		roots.AddCert(srv.Certificate())
		_, err := tlsGet(t, srv.URL, &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12})
		var oe *net.OpError
		if !errors.As(err, &oe) || oe.Op != "remote error" {
			t.Fatalf("want a remote-error *net.OpError, got %#v", err)
		}
		if got := collector.Classify(err); got != collector.KindTLS {
			t.Fatalf("Classify(%v) = %q", err, got)
		}
	})

	t.Run("unknown certificate authority", func(t *testing.T) {
		srv := httptest.NewTLSServer(ok)
		defer srv.Close()
		_, err := tlsGet(t, srv.URL, &tls.Config{MinVersion: tls.VersionTLS12})
		if got := collector.Classify(err); got != collector.KindTLS {
			t.Fatalf("Classify(%v) = %q", err, got)
		}
	})
}

func tlsGet(t *testing.T, u string, cfg *tls.Config) (*http.Response, error) {
	t.Helper()
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: cfg}}
	defer client.CloseIdleConnections()
	resp, err := client.Get(u)
	if err == nil {
		resp.Body.Close()
		t.Fatalf("GET %s succeeded", u)
	}
	return resp, err
}

func TestBackoff(t *testing.T) {
	iv := 5 * time.Minute
	cases := []struct {
		kind     collector.FailureKind
		failures int
		interval time.Duration
		want     time.Duration
	}{
		{collector.KindAuth, 1, iv, 10 * time.Minute},
		{collector.KindAuth, 2, iv, 20 * time.Minute},
		{collector.KindTLS, 1, iv, 10 * time.Minute},
		{collector.KindUnreachable, 1, iv, 0},
		{collector.KindUnreachable, 2, iv, 0},
		{collector.KindUnreachable, 3, iv, 10 * time.Minute},
		{collector.KindProtocol, 4, iv, 20 * time.Minute},
		{collector.KindProtocol, 5, iv, 40 * time.Minute},
		{collector.KindProtocol, 6, iv, time.Hour}, // 80m capped
		{collector.KindAuth, 1000, iv, time.Hour},
		// The cap is max(interval, MaxBackoff): a long interval is never cut.
		{collector.KindAuth, 1, 2 * time.Hour, 2 * time.Hour},
		{collector.KindAuth, 7, 2 * time.Hour, 2 * time.Hour},
		{collector.KindAuth, 0, iv, 0},
	}
	for _, tc := range cases {
		if got := collector.Backoff(tc.kind, tc.failures, tc.interval); got != tc.want {
			t.Errorf("Backoff(%s, %d, %s) = %s, want %s", tc.kind, tc.failures, tc.interval, got, tc.want)
		}
	}
}

func TestTimeout(t *testing.T) {
	if got := collector.Timeout(5 * time.Minute); got != time.Minute {
		t.Fatalf("Timeout(5m) = %s", got)
	}
	if got := collector.Timeout(30 * time.Second); got != 15*time.Second {
		t.Fatalf("Timeout(30s) = %s", got)
	}
}

func TestHealthObservation(t *testing.T) {
	first := time.Date(2026, 12, 11, 10, 0, 0, 123, time.FixedZone("CET", 3600))
	o := collector.HealthObservation(validSpec(), collector.KindAuth, first)
	if err := o.Validate(); err != nil {
		t.Fatal(err)
	}
	if o.StableKey != "health" || o.Severity != protocol.SeverityWarn || o.Title != "Mail: collector cannot check its source" {
		t.Fatalf("observation: %+v", o)
	}
	if o.Detail != "Failure: auth. Failing since 2026-12-11T09:00:00Z." {
		t.Fatalf("detail = %q", o.Detail)
	}
	if len(o.RouteTags) != 1 || o.RouteTags[0] != "ops" {
		t.Fatalf("route tags = %v", o.RouteTags)
	}

	s := validSpec()
	s.Name = " \x07 "
	if o := collector.HealthObservation(s, collector.KindTLS, first); !strings.HasPrefix(o.Title, "mail: ") {
		t.Fatalf("blank name: title %q", o.Title)
	}
	s.Name = strings.Repeat("ü", 500) + "\n"
	o = collector.HealthObservation(s, collector.KindTLS, first)
	if err := o.Validate(); err != nil {
		t.Fatalf("long name: %v", err)
	}
	if n := utf8.RuneCountInString(o.Title); n != protocol.MaxTitleLen || !strings.Contains(o.Title, "…: collector") {
		t.Fatalf("long name: %d runes, %q", n, o.Title)
	}
}
