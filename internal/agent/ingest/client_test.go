package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

const (
	primaryURL  = "https://cloud.test"
	fallbackURL = "http://relay.test"
)

// fakeTransport answers from a per-URL-prefix script; an exhausted script
// repeats its last entry. It records every call.
type fakeTransport struct {
	mu      sync.Mutex
	scripts map[string][]error
	calls   []call
	// onPost, if set, runs inside every valid Post (under the fake's lock).
	onPost func(url string)
}

type call struct {
	url, token string
	deadline   bool
	// budget is the time left until the deadline when Post ran.
	budget time.Duration
	// active is the body's heartbeat.active_endpoint.
	active protocol.ActiveEndpoint
	// reason is the body's heartbeat.failover_reason.
	reason protocol.FailoverReason
}

func (f *fakeTransport) Post(ctx context.Context, url, token string, body []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	dl, hasDeadline := ctx.Deadline()
	b, err := protocol.DecodeBatch(bytes.NewReader(body))
	f.calls = append(f.calls, call{url: url, token: token, deadline: hasDeadline, budget: time.Until(dl), active: b.Heartbeat.ActiveEndpoint, reason: b.Heartbeat.FailoverReason})
	if err != nil {
		return fmt.Errorf("fake: invalid body: %v", err)
	}
	if f.onPost != nil {
		f.onPost(url)
	}
	for prefix, script := range f.scripts {
		if !strings.HasPrefix(url, prefix) {
			continue
		}
		if len(script) == 0 {
			return nil
		}
		err := script[0]
		if len(script) > 1 {
			f.scripts[prefix] = script[1:]
		}
		return err
	}
	return errors.New("fake: no route")
}

func (f *fakeTransport) set(prefix string, errs ...error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.scripts[prefix] = errs
}

func (f *fakeTransport) take() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.calls
	f.calls = nil
	return c
}

// summary renders calls as "p p f" (primary / fallback).
func summary(calls []call) string {
	var s []string
	for _, c := range calls {
		if strings.HasPrefix(c.url, primaryURL) {
			s = append(s, "p")
		} else {
			s = append(s, "f")
		}
	}
	return strings.Join(s, " ")
}

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type harness struct {
	c      *Client
	tr     *fakeTransport
	clk    *clock
	logs   *bytes.Buffer
	sleeps *[]time.Duration
}

func newHarness(t *testing.T, withFallback bool, jitter float64) *harness {
	t.Helper()
	tr := &fakeTransport{scripts: map[string][]error{primaryURL: nil, fallbackURL: nil}}
	clk := &clock{now: t0}
	logs := &bytes.Buffer{}
	var mu sync.Mutex
	sleeps := &[]time.Duration{}
	opt := Options{
		Primary:               Endpoint{URL: primaryURL, Token: "tok-p"},
		RecoveryProbeInterval: time.Minute,
		Transport:             tr,
		Logger:                slog.New(slog.NewTextHandler(&lockedWriter{w: logs}, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Now:                   clk.Now,
		Sleep: func(ctx context.Context, d time.Duration) error {
			mu.Lock()
			*sleeps = append(*sleeps, d)
			mu.Unlock()
			clk.Advance(d)
			return ctx.Err()
		},
		Jitter: func() float64 { return jitter },
	}
	if withFallback {
		opt.Fallback = Endpoint{URL: fallbackURL, Token: "tok-f"}
	}
	c, err := NewClient(opt)
	if err != nil {
		t.Fatal(err)
	}
	return &harness{c: c, tr: tr, clk: clk, logs: logs, sleeps: sleeps}
}

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func (h *harness) send(t *testing.T) error {
	t.Helper()
	b, err := PackBatches(hb, t0, snaps(1), nil)
	if err != nil {
		t.Fatal(err)
	}
	return h.c.SendIngest(context.Background(), b[0])
}

func status(code int) error { return &HTTPError{Status: code} }

var netErr = errors.New("dial tcp: connection refused")

func TestFailover(t *testing.T) {
	cases := []struct {
		name         string
		fallback     bool
		primary      []error
		fb           []error
		wantCalls    string
		wantErr      []string // substrings; nil = success
		wantFallback bool
		wantLog      []string
	}{
		{name: "success", fallback: true, primary: []error{nil}, wantCalls: "p"},
		{name: "retry then success", fallback: true, primary: []error{status(503), netErr, nil}, wantCalls: "p p p"},
		{name: "5xx exhausted fails over", fallback: true, primary: []error{status(500)}, fb: []error{nil},
			wantCalls: "p p p p f", wantFallback: true, wantLog: []string{"failing over"}},
		{name: "408 and 429 are retryable", fallback: true, primary: []error{status(408), status(429), status(502), status(504)}, fb: []error{nil},
			wantCalls: "p p p p f", wantFallback: true},
		{name: "401 on primary: no retry, no failover", fallback: true, primary: []error{status(401)},
			wantCalls: "p", wantErr: []string{"primary endpoint", "401"}, wantLog: []string{"primary endpoint rejected the agent token", "primary_token"}},
		{name: "400 not retried", fallback: true, primary: []error{status(400)}, wantCalls: "p", wantErr: []string{"400"}},
		{name: "403 not retried, hint logged", fallback: true, primary: []error{status(403)}, wantCalls: "p",
			wantErr: []string{"403"}, wantLog: []string{"may belong to another agent", "set hostname"}},
		{name: "413 not retried", fallback: true, primary: []error{status(413)}, wantCalls: "p", wantErr: []string{"413"}},
		{name: "3xx not retried", fallback: true, primary: []error{status(308)}, wantCalls: "p", wantErr: []string{"308"}},
		{name: "both down: dropped", fallback: true, primary: []error{netErr}, fb: []error{status(503)},
			wantCalls: "p p p p f f f f", wantErr: []string{"dropped", "primary endpoint", "fallback endpoint"}, wantFallback: true},
		{name: "401 on fallback names fallback", fallback: true, primary: []error{status(500)}, fb: []error{status(401)},
			wantCalls: "p p p p f", wantErr: []string{"fallback endpoint", "401"}, wantFallback: true,
			wantLog: []string{"fallback endpoint rejected the agent token", "fallback_token"}},
		{name: "no fallback configured", fallback: false, primary: []error{netErr},
			wantCalls: "p p p p", wantErr: []string{"dropped", "primary endpoint"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, tc.fallback, 0)
			h.tr.set(primaryURL, tc.primary...)
			h.tr.set(fallbackURL, tc.fb...)
			err := h.send(t)
			calls := h.tr.take()
			if got := summary(calls); got != tc.wantCalls {
				t.Errorf("calls = %q, want %q", got, tc.wantCalls)
			}
			for _, c := range calls {
				want := "tok-p"
				if strings.HasPrefix(c.url, fallbackURL) {
					want = "tok-f"
				}
				if c.token != want || !strings.HasSuffix(c.url, IngestPath) {
					t.Errorf("call %+v: want token %s and path %s", c, want, IngestPath)
				}
			}
			if tc.wantErr == nil && err != nil {
				t.Fatalf("err = %v", err)
			}
			if tc.wantErr != nil {
				if err == nil {
					t.Fatal("err = nil")
				}
				for _, w := range tc.wantErr {
					if !strings.Contains(err.Error(), w) {
						t.Errorf("err %q missing %q", err, w)
					}
				}
			}
			if h.c.InFallback() != tc.wantFallback {
				t.Errorf("InFallback = %v, want %v", h.c.InFallback(), tc.wantFallback)
			}
			for _, w := range tc.wantLog {
				if !strings.Contains(h.logs.String(), w) {
					t.Errorf("log missing %q:\n%s", w, h.logs)
				}
			}
		})
	}
}

func TestBackoffSchedule(t *testing.T) {
	for _, tc := range []struct {
		jitter float64
		want   string
	}{
		{0, "[1s 2s 4s]"},
		{1, "[1.2s 2.4s 4.8s]"},
		{-1, "[800ms 1.6s 3.2s]"},
	} {
		h := newHarness(t, false, tc.jitter)
		h.tr.set(primaryURL, netErr)
		_ = h.send(t)
		if got := fmt.Sprint(*h.sleeps); got != tc.want {
			t.Errorf("jitter %v: sleeps = %s, want %s", tc.jitter, got, tc.want)
		}
	}
	// The cap applies to a single delay.
	h := newHarness(t, false, 0)
	if d := h.c.backoff(5, netErr); d != maxBackoff {
		t.Errorf("backoff(5) = %s, want %s", d, maxBackoff)
	}
}

func TestRetryAfter(t *testing.T) {
	h := newHarness(t, false, 0)
	h.tr.set(primaryURL,
		&HTTPError{Status: 429, RetryAfter: 7 * time.Second},
		&HTTPError{Status: 503, RetryAfter: 5 * time.Minute},
		&HTTPError{Status: 500, RetryAfter: 9 * time.Second}, // ignored on 500
		nil)
	if err := h.send(t); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(*h.sleeps); got != "[7s 30s 4s]" {
		t.Errorf("sleeps = %s, want [7s 30s 4s]", got)
	}
}

func TestRecoveryProbe(t *testing.T) {
	h := newHarness(t, true, 0)
	h.tr.set(primaryURL, netErr)
	h.tr.set(fallbackURL, nil)
	if err := h.send(t); err != nil {
		t.Fatal(err)
	}
	h.tr.take()
	if !h.c.InFallback() {
		t.Fatal("not in fallback")
	}

	// Before the probe interval: straight to fallback, primary untouched.
	h.clk.Advance(30 * time.Second)
	if err := h.send(t); err != nil {
		t.Fatal(err)
	}
	if got := summary(h.tr.take()); got != "f" {
		t.Fatalf("before interval: calls = %q, want f", got)
	}

	// After the interval, probe fails: one short primary attempt, then fallback.
	h.clk.Advance(31 * time.Second)
	if err := h.send(t); err != nil {
		t.Fatal(err)
	}
	calls := h.tr.take()
	if got := summary(calls); got != "p f" {
		t.Fatalf("failed probe: calls = %q, want \"p f\"", got)
	}
	if !calls[0].deadline {
		t.Error("probe attempt has no timeout")
	}
	if !h.c.InFallback() {
		t.Fatal("left fallback after failed probe")
	}

	// The probe clock restarted: the next send soon after does not probe.
	h.clk.Advance(10 * time.Second)
	_ = h.send(t)
	if got := summary(h.tr.take()); got != "f" {
		t.Fatalf("after failed probe: calls = %q, want f", got)
	}

	// Probe succeeds: the batch is delivered by primary and state is Primary.
	h.tr.set(primaryURL, nil)
	h.clk.Advance(time.Minute)
	if err := h.send(t); err != nil {
		t.Fatal(err)
	}
	if got := summary(h.tr.take()); got != "p" {
		t.Fatalf("successful probe: calls = %q, want p", got)
	}
	if h.c.InFallback() {
		t.Fatal("still in fallback after successful probe")
	}
	if !strings.Contains(h.logs.String(), "primary recovered") {
		t.Error("recovery not logged")
	}

	// Back in Primary: normal sends hit primary.
	_ = h.send(t)
	if got := summary(h.tr.take()); got != "p" {
		t.Fatalf("after recovery: calls = %q, want p", got)
	}
}

func TestProbeWhileFallbackDownDrops(t *testing.T) {
	h := newHarness(t, true, 0)
	h.tr.set(primaryURL, netErr)
	h.tr.set(fallbackURL, nil)
	_ = h.send(t)
	h.tr.take()
	h.tr.set(fallbackURL, netErr)
	h.clk.Advance(2 * time.Minute)
	err := h.send(t)
	if got := summary(h.tr.take()); got != "p f f f f" {
		t.Fatalf("calls = %q", got)
	}
	if err == nil || !strings.Contains(err.Error(), "dropped") {
		t.Fatalf("err = %v", err)
	}
}

func TestCancelledContextStopsWithoutFailover(t *testing.T) {
	h := newHarness(t, true, 0)
	h.tr.set(primaryURL, netErr)
	ctx, cancel := context.WithCancel(context.Background())
	h.c.opt.Sleep = func(context.Context, time.Duration) error { cancel(); return context.Canceled }
	b, _ := PackBatches(hb, t0, snaps(1), nil)
	err := h.c.SendIngest(ctx, b[0])
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if got := summary(h.tr.take()); got != "p" || h.c.InFallback() {
		t.Fatalf("calls = %q, fallback = %v", got, h.c.InFallback())
	}
}

func TestSendHeartbeat(t *testing.T) {
	var got protocol.Batch
	var path string
	tr := transportFunc(func(_ context.Context, url, _ string, body []byte) error {
		path = url
		var err error
		got, err = protocol.DecodeBatch(bytes.NewReader(body))
		return err
	})
	local := time.Date(2026, 12, 11, 15, 0, 0, 0, time.FixedZone("CET", 3600))
	c, err := NewClient(Options{Primary: Endpoint{URL: primaryURL, Token: "t"}, Transport: tr, Now: func() time.Time { return local }})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SendHeartbeat(context.Background(), hb); err != nil {
		t.Fatal(err)
	}
	if path != primaryURL+HeartbeatPath {
		t.Errorf("path = %s", path)
	}
	if got.Version != protocol.Version || !reflect.DeepEqual(got.Heartbeat, hb) || len(got.Snapshots)+len(got.Metrics) != 0 {
		t.Errorf("batch = %+v", got)
	}
	if !got.SentAt.Equal(local) || got.SentAt.Location() != time.UTC {
		t.Errorf("sent_at = %v", got.SentAt)
	}
	if err := c.SendHeartbeat(context.Background(), protocol.Heartbeat{}); err == nil {
		t.Error("invalid heartbeat accepted")
	}
}

type transportFunc func(ctx context.Context, url, token string, body []byte) error

func (f transportFunc) Post(ctx context.Context, url, token string, body []byte) error {
	return f(ctx, url, token, body)
}

func TestConcurrentUse(t *testing.T) {
	h := newHarness(t, true, 0)
	h.tr.set(primaryURL, netErr, netErr, nil)
	h.tr.set(fallbackURL, nil)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				if i%2 == 0 {
					_ = h.c.SendHeartbeat(context.Background(), hb)
				} else {
					_ = h.send(t)
				}
				h.clk.Advance(7 * time.Second)
				_ = h.c.InFallback()
			}
		}()
	}
	wg.Wait()
}

func TestHTTPTransport(t *testing.T) {
	type seen struct{ auth, ctype, ua, method string }
	var mu sync.Mutex
	var last seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		last = seen{r.Header.Get("Authorization"), r.Header.Get("Content-Type"), r.Header.Get("User-Agent"), r.Method}
		mu.Unlock()
		_, _ = io.Copy(io.Discard, r.Body)
		switch r.URL.Path {
		case "/ok":
			w.WriteHeader(http.StatusAccepted)
		case "/busy":
			w.Header().Set("Retry-After", "12")
			w.WriteHeader(http.StatusTooManyRequests)
		case "/big":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(strings.Repeat("e", 1<<20)))
		case "/redirect":
			http.Redirect(w, r, "/ok", http.StatusTemporaryRedirect)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	tr := NewHTTPTransport("1.2.3", 5*time.Second)
	ctx := context.Background()
	body, _ := json.Marshal(map[string]int{"version": 1})

	if err := tr.Post(ctx, srv.URL+"/ok", "secret", body); err != nil {
		t.Fatalf("ok: %v", err)
	}
	mu.Lock()
	if last != (seen{"Bearer secret", "application/json", "zeroaggro-agent/1.2.3", http.MethodPost}) {
		t.Errorf("request headers = %+v", last)
	}
	mu.Unlock()

	var he *HTTPError
	if err := tr.Post(ctx, srv.URL+"/busy", "s", body); !errors.As(err, &he) || he.Status != 429 || he.RetryAfter != 12*time.Second {
		t.Errorf("busy: %v", err)
	}
	if err := tr.Post(ctx, srv.URL+"/big", "s", body); !errors.As(err, &he) || he.Status != 400 || len(he.Body) > maxErrorBody {
		t.Errorf("big: %v (body %d bytes)", err, len(he.Body))
	}
	if err := tr.Post(ctx, srv.URL+"/redirect", "s", body); !errors.As(err, &he) || he.Status != http.StatusTemporaryRedirect {
		t.Errorf("redirect followed: %v", err)
	}
	if err := tr.Post(ctx, srv.URL+"/fail", "s", body); !errors.As(err, &he) || he.Status != 500 {
		t.Errorf("fail: %v", err)
	}
	srv.Close()
	if err := tr.Post(ctx, srv.URL+"/ok", "s", body); err == nil || errors.As(err, &he) {
		t.Errorf("closed server: %v", err)
	}
}

// A 2xx answer's server_time reaches the ack observer with the agent's send
// and receive times; bodies without a usable server_time and non-2xx
// answers are skipped, and the result of Post does not change.
func TestHTTPTransportObservesAcks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		switch r.URL.Path {
		case "/ack":
			_, _ = io.WriteString(w, `{"accepted":true,"server_time":"2026-12-11T14:00:00.123456Z"}`)
		case "/empty":
			w.WriteHeader(http.StatusNoContent)
		case "/garbage":
			_, _ = io.WriteString(w, `<html>proxy says hi</html>`)
		case "/zero":
			_, _ = io.WriteString(w, `{"accepted":true}`)
		case "/badtime":
			_, _ = io.WriteString(w, `{"accepted":true,"server_time":"yesterday"}`)
		case "/error":
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"accepted":false,"server_time":"2026-12-11T14:00:00Z"}`)
		}
	}))
	defer srv.Close()
	tr := NewHTTPTransport("1.2.3", 5*time.Second)
	base := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	tick := 0
	tr.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		tick++
		return base.Add(time.Duration(tick) * time.Second)
	}
	type ack struct {
		receiver               string
		sent, received, server time.Time
	}
	var got []ack
	tr.ObserveAcks(func(receiver string, sent, received, server time.Time) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, ack{receiver, sent, received, server})
	})
	ctx := context.Background()

	if err := tr.Post(ctx, srv.URL+"/ack", "s", []byte("{}")); err != nil {
		t.Fatal(err)
	}
	want := ack{srv.URL, base.Add(time.Second), base.Add(2 * time.Second), time.Date(2026, 12, 11, 14, 0, 0, 123456000, time.UTC)}
	if len(got) != 1 || got[0].receiver != want.receiver || !got[0].sent.Equal(want.sent) || !got[0].received.Equal(want.received) || !got[0].server.Equal(want.server) {
		t.Fatalf("observed %+v, want %+v", got, want)
	}
	for _, path := range []string{"/empty", "/garbage", "/zero", "/badtime"} {
		if err := tr.Post(ctx, srv.URL+path, "s", []byte("{}")); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
	var he *HTTPError
	if err := tr.Post(ctx, srv.URL+"/error", "s", []byte("{}")); !errors.As(err, &he) || he.Status != http.StatusTooManyRequests {
		t.Errorf("error: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("observed answers without a usable server_time: %+v", got[1:])
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cases := map[string]time.Duration{
		"":                              0,
		"5":                             5 * time.Second,
		"0":                             0,
		"-3":                            0,
		"junk":                          0,
		"99999999":                      time.Hour,
		"Fri, 11 Dec 2026 12:00:20 GMT": 20 * time.Second,
		"Fri, 11 Dec 2026 11:00:00 GMT": 0,
	}
	for in, want := range cases {
		if got := parseRetryAfter(in, now); got != want {
			t.Errorf("parseRetryAfter(%q) = %s, want %s", in, got, want)
		}
	}
}

// enterFallbackState fails primary once so the harness sits in Fallback,
// then clears the recorded calls and restores healthy scripts.
func (h *harness) enterFallbackState(t *testing.T) {
	t.Helper()
	h.tr.set(primaryURL, netErr)
	h.tr.set(fallbackURL, nil)
	if err := h.send(t); err != nil {
		t.Fatal(err)
	}
	if !h.c.InFallback() {
		t.Fatal("not in fallback")
	}
	h.tr.take()
}

func TestFallbackFailureTriesPrimaryOnce(t *testing.T) {
	h := newHarness(t, true, 0)
	h.enterFallbackState(t)
	h.tr.set(fallbackURL, status(503))
	h.tr.set(primaryURL, nil)
	h.clk.Advance(10 * time.Second) // no probe due
	if err := h.send(t); err != nil {
		t.Fatalf("err = %v", err)
	}
	calls := h.tr.take()
	if got := summary(calls); got != "f f f f p" {
		t.Fatalf("calls = %q, want \"f f f f p\"", got)
	}
	if !calls[4].deadline || calls[4].token != "tok-p" {
		t.Errorf("primary attempt %+v: want a deadline and the primary token", calls[4])
	}
	if h.c.InFallback() {
		t.Fatal("still in fallback after primary accepted the batch")
	}
}

func TestFallbackAndPrimaryDownDrops(t *testing.T) {
	h := newHarness(t, true, 0)
	h.enterFallbackState(t)
	h.tr.set(fallbackURL, netErr)
	h.tr.set(primaryURL, status(503))
	h.clk.Advance(10 * time.Second)
	err := h.send(t)
	if got := summary(h.tr.take()); got != "f f f f p" {
		t.Fatalf("calls = %q", got)
	}
	if err == nil || !strings.Contains(err.Error(), "dropped") ||
		!strings.Contains(err.Error(), "fallback endpoint") || !strings.Contains(err.Error(), "primary endpoint") {
		t.Fatalf("err = %v", err)
	}
	if !h.c.InFallback() {
		t.Fatal("left fallback although primary failed")
	}
}

func TestProbeRejectionIsLoggedAsRejection(t *testing.T) {
	h := newHarness(t, true, 0)
	h.enterFallbackState(t)
	h.tr.set(primaryURL, status(401))
	h.clk.Advance(2 * time.Minute) // probe due
	if err := h.send(t); err != nil {
		t.Fatalf("err = %v", err)
	}
	if got := summary(h.tr.take()); got != "p f" {
		t.Fatalf("calls = %q, want \"p f\"", got)
	}
	if !strings.Contains(h.logs.String(), "primary endpoint rejected the agent token") {
		t.Errorf("probe 401 not logged as a token rejection:\n%s", h.logs)
	}
}

func TestConcurrentSendsProbeOnce(t *testing.T) {
	h := newHarness(t, true, 0)
	h.enterFallbackState(t)
	h.tr.set(primaryURL, netErr)
	h.clk.Advance(2 * time.Minute) // one probe due
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := h.send(t); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	calls := h.tr.take()
	var p, f int
	for _, c := range calls {
		if strings.HasPrefix(c.url, primaryURL) {
			p++
		} else {
			f++
		}
	}
	if p != 1 || f != 8 {
		t.Fatalf("primary calls = %d, fallback calls = %d; want 1 and 8", p, f)
	}
}

// TestStaleFailureDoesNotReenterFallback drives the public API against real
// HTTP endpoints. A heartbeat's primary request hangs while an ingest send
// fails over and a later one recovers primary through the probe; when the
// hung request then fails, that stale failure must not switch the client
// back to Fallback.
func TestStaleFailureDoesNotReenterFallback(t *testing.T) {
	hbArrived := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var mu sync.Mutex
	primaryIngestUp := false
	var primaryIngest, fallbackHits int
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.URL.Path == HeartbeatPath {
			// Only the first heartbeat attempt hangs; every attempt fails.
			first := false
			once.Do(func() { first = true })
			if first {
				close(hbArrived)
				<-release
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		mu.Lock()
		up := primaryIngestUp
		if up {
			primaryIngest++
		}
		mu.Unlock()
		if !up {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer primary.Close()
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		fallbackHits++
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer fallback.Close()
	releaseOnce := sync.OnceFunc(func() { close(release) })
	defer releaseOnce() // never leave the handler blocked on a failed test

	clk := &clock{now: t0}
	c, err := NewClient(Options{
		Primary:               Endpoint{URL: primary.URL, Token: "tok-p"},
		Fallback:              Endpoint{URL: fallback.URL, Token: "tok-f"},
		RecoveryProbeInterval: time.Minute,
		Transport:             NewHTTPTransport("test", 10*time.Second),
		Logger:                slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:                   clk.Now,
		Sleep:                 func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	batch, err := PackBatches(hb, t0, snaps(1), nil)
	if err != nil {
		t.Fatal(err)
	}

	// 1. The heartbeat starts in Primary; its first primary attempt hangs.
	hbDone := make(chan error, 1)
	go func() { hbDone <- c.SendHeartbeat(ctx, hb) }()
	<-hbArrived

	// 2. An ingest send finds primary down and fails over.
	if err := c.SendIngest(ctx, batch[0]); err != nil || !c.InFallback() {
		t.Fatalf("failover: err=%v inFallback=%v", err, c.InFallback())
	}

	// 3. After the probe interval primary is back; the probe recovers it.
	mu.Lock()
	primaryIngestUp = true
	mu.Unlock()
	clk.Advance(time.Minute)
	if err := c.SendIngest(ctx, batch[0]); err != nil || c.InFallback() {
		t.Fatalf("recovery: err=%v inFallback=%v", err, c.InFallback())
	}

	// 4. The hung heartbeat's primary attempts now fail. It started before
	// the failover and the recovery, so it goes to the fallback but must
	// leave the client in Primary.
	releaseOnce()
	if err := <-hbDone; err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if c.InFallback() {
		t.Fatal("stale primary failure switched the client back to Fallback")
	}

	// 5. The next batch goes to primary, not the fallback.
	mu.Lock()
	beforeP, beforeF := primaryIngest, fallbackHits
	mu.Unlock()
	if err := c.SendIngest(ctx, batch[0]); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if primaryIngest != beforeP+1 || fallbackHits != beforeF {
		t.Errorf("after recovery: primary ingest %d->%d, fallback %d->%d; want primary +1, fallback unchanged",
			beforeP, primaryIngest, beforeF, fallbackHits)
	}
}
