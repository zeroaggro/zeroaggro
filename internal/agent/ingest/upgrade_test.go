package ingest

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// upgrade is a receiver's 426 upgrade_required answer naming minVer.
func upgrade(minVer int) error {
	return &HTTPError{Status: http.StatusUpgradeRequired, Code: api.CodeUpgradeRequired, MinVersion: minVer}
}

// errorLogs counts the client's upgrade-required ERROR lines.
func (h *harness) errorLogs() int {
	return strings.Count(h.logs.String(), "no longer accepts this agent's protocol version")
}

// mustSend sends a collect batch (SendIngest) and checks the requests made.
func (h *harness) mustSend(t *testing.T, wantCalls string) error {
	t.Helper()
	err := h.send(t)
	if got := summary(h.tr.take()); got != wantCalls {
		t.Fatalf("ingest calls = %q, want %q (err %v)", got, wantCalls, err)
	}
	return err
}

// mustBeat sends a heartbeat (SendHeartbeat, with its mirror) and checks
// the requests made.
func (h *harness) mustBeat(t *testing.T, wantCalls string) error {
	t.Helper()
	err := h.sendHeartbeat(t)
	if got := summary(h.tr.take()); got != wantCalls {
		t.Fatalf("heartbeat calls = %q, want %q (err %v)", got, wantCalls, err)
	}
	return err
}

// A primary that answers 426 is not retried; the batch goes to the fallback
// at once, and the primary gets no request until its backoff ends, however
// often RecoveryProbeInterval passes. Then a heartbeat probes it, never a
// collect batch. Each further 426 doubles the backoff (15 min, 30 min, ...
// capped at 6 h); the first 2xx returns to the primary.
func TestUpgradeRequiredFailsOverWithBackoff(t *testing.T) {
	h := newHarness(t, true, 0)
	h.tr.set(primaryURL, upgrade(2))
	h.tr.set(fallbackURL, nil)

	if err := h.mustSend(t, "p f"); err != nil {
		t.Fatalf("delivered to the fallback, err = %v", err)
	}
	if !h.c.InFallback() {
		t.Fatal("not in fallback after a primary 426")
	}
	st := h.c.UpgradeStatus()
	if !st.HasFallback || len(st.Rejecting) != 1 || st.Rejecting[0] != (UpgradeRejection{Endpoint: "primary", URL: primaryURL, MinVersion: 2}) {
		t.Fatalf("UpgradeStatus = %+v", st)
	}
	if n := h.errorLogs(); n != 1 {
		t.Fatalf("%d ERROR lines, want 1:\n%s", n, h.logs)
	}
	if strings.Contains(h.logs.String(), "failing over") || strings.Contains(h.logs.String(), "rejected the batch") {
		t.Errorf("a 426 is logged as an outage or a plain rejection:\n%s", h.logs)
	}

	elapsed := time.Duration(0)
	for _, backoff := range []time.Duration{15, 30, 60, 120, 240, 360, 360} {
		backoff *= time.Minute
		// Just before the backoff ends: fallback only, every probe interval.
		for elapsed+time.Minute < backoff {
			h.clk.Advance(time.Minute)
			elapsed += time.Minute
			h.mustSend(t, "f")
		}
		h.clk.Advance(backoff - elapsed)
		elapsed = 0
		// The backoff is over: a collect batch still goes to the fallback
		// only, the next heartbeat makes one short probe, refused again.
		h.mustSend(t, "f")
		h.mustBeat(t, "p f")
	}
	if n := h.errorLogs(); n != 1 {
		t.Errorf("%d ERROR lines within a day, want 1", n)
	}

	// The primary accepts again (the agent was not even upgraded: the
	// receiver changed): the heartbeat probe returns to Primary (and is
	// mirrored), the status clears.
	h.tr.set(primaryURL, nil)
	h.clk.Advance(UpgradeBackoffMax)
	h.mustSend(t, "f")
	if err := h.mustBeat(t, "p f"); err != nil {
		t.Fatal(err)
	}
	// The round that read the status above named the refusal: its batches
	// are dropped, the next round's go to the primary.
	if err := h.mustSend(t, ""); !errors.Is(err, errStaleRound) || !OnlyUpgradeRequired(err) {
		t.Fatalf("stale round: err = %v", err)
	}
	if h.c.InFallback() || len(h.c.UpgradeStatus().Rejecting) != 0 {
		t.Fatalf("after a 2xx: InFallback %v, status %+v", h.c.InFallback(), h.c.UpgradeStatus())
	}
	if !strings.Contains(h.logs.String(), "primary endpoint accepts this agent's protocol version again") {
		t.Errorf("recovery not logged:\n%s", h.logs)
	}
	h.mustSend(t, "p")
	// More than a day after the first ERROR, a fresh 426 starts over at the
	// minimum backoff and logs at ERROR again.
	h.tr.set(primaryURL, upgrade(2))
	h.mustSend(t, "p f")
	h.clk.Advance(UpgradeBackoffMin)
	h.mustBeat(t, "p f")
	if n := h.errorLogs(); n != 2 {
		t.Errorf("%d ERROR lines, want 2 (a day apart)", n)
	}
}

// An endpoint that flaps between 426 and 2xx (a rolling deploy, one bad pod
// behind a load balancer) logs at ERROR at most once a day; each new
// refusal in between is an INFO line.
func TestUpgradeRequiredFlapKeepsTheDailyErrorLimit(t *testing.T) {
	h := newHarness(t, true, 0)
	h.tr.set(fallbackURL, nil)
	for range 4 {
		h.tr.set(primaryURL, upgrade(2))
		h.mustSend(t, "p f")
		h.clk.Advance(UpgradeBackoffMin)
		h.tr.set(primaryURL, nil)
		h.mustBeat(t, "p f") // the probe lands on a good pod, then the mirror
		h.clk.Advance(time.Minute)
	}
	if n := h.errorLogs(); n != 1 {
		t.Errorf("%d ERROR lines for 4 flaps within an hour and a half, want 1:\n%s", n, h.logs)
	}
	if n := strings.Count(h.logs.String(), "refuses this agent's protocol version again"); n != 3 {
		t.Errorf("%d INFO lines for the 3 later refusals, want 3:\n%s", n, h.logs)
	}
	// A day after the ERROR, the next refusal is an ERROR again.
	h.clk.Advance(upgradeLogEvery)
	h.tr.set(primaryURL, upgrade(2))
	h.mustSend(t, "p f")
	if n := h.errorLogs(); n != 2 {
		t.Errorf("%d ERROR lines a day later, want 2", n)
	}
}

// Without a fallback, a 426 parks the agent: every send until the backoff
// ends returns ErrUpgradeRequired without a single request.
func TestUpgradeRequiredWithoutFallbackSendsNothing(t *testing.T) {
	h := newHarness(t, false, 0)
	h.tr.set(primaryURL, upgrade(0))
	err := h.mustSend(t, "p")
	if !errors.Is(err, ErrUpgradeRequired) || !IsUpgradeRequired(err) {
		t.Fatalf("err = %v, want ErrUpgradeRequired", err)
	}
	for range 100 {
		h.clk.Advance(8 * time.Second)
		if err := h.mustSend(t, ""); !errors.Is(err, ErrUpgradeRequired) {
			t.Fatalf("err = %v", err)
		}
		if err := h.c.SendHeartbeat(context.Background(), hb); !errors.Is(err, ErrUpgradeRequired) {
			t.Fatalf("heartbeat err = %v", err)
		}
	}
	if got := summary(h.tr.take()); got != "" {
		t.Fatalf("heartbeats during the backoff made calls %q", got)
	}
	if len(*h.sleeps) != 0 {
		t.Errorf("slept %v: a 426 is never retried", *h.sleeps)
	}
	h.clk.Advance(UpgradeBackoffMin - 800*time.Second)
	// Due: a collect batch still sends nothing, the heartbeat probes.
	h.mustSend(t, "")
	h.mustBeat(t, "p")
	if n := h.errorLogs(); n != 1 {
		t.Errorf("%d ERROR lines, want 1", n)
	}
	st := h.c.UpgradeStatus()
	if st.HasFallback || len(st.Rejecting) != 1 || st.Rejecting[0].MinVersion != 0 {
		t.Errorf("status %+v", st)
	}
}

// Both endpoints answer 426: no request at all until one of the backoffs
// ends, then only that endpoint is asked.
func TestUpgradeRequiredOnBothEndpointsCoolsDown(t *testing.T) {
	h := newHarness(t, true, 0)
	h.tr.set(primaryURL, upgrade(2))
	h.tr.set(fallbackURL, upgrade(2))
	if err := h.mustSend(t, "p f"); !errors.Is(err, ErrUpgradeRequired) {
		t.Fatalf("err = %v", err)
	}
	if st := h.c.UpgradeStatus(); len(st.Rejecting) != 2 || st.Rejecting[0].Endpoint != "primary" || st.Rejecting[1].Endpoint != "fallback" {
		t.Fatalf("status %+v", st)
	}
	for range 14 {
		h.clk.Advance(time.Minute)
		if err := h.mustSend(t, ""); !errors.Is(err, ErrUpgradeRequired) || !strings.Contains(err.Error(), "no request sent") {
			t.Fatalf("err = %v", err)
		}
	}
	// Both backoffs end together; a collect batch asks neither, the
	// heartbeat probes the primary first, then the fallback once.
	h.clk.Advance(time.Minute)
	h.mustSend(t, "")
	h.mustBeat(t, "p f")
	h.clk.Advance(time.Minute)
	h.mustSend(t, "")
	h.mustBeat(t, "")
	// The fallback is upgraded first: it takes batches again.
	h.tr.set(fallbackURL, nil)
	h.clk.Advance(29 * time.Minute)
	h.mustSend(t, "")
	if err := h.mustBeat(t, "p f"); err != nil {
		t.Fatalf("err = %v", err)
	}
	// The round under way read both refusals: dropped. The next round's
	// batches go to the fallback.
	h.mustSend(t, "")
	h.c.UpgradeStatus()
	h.clk.Advance(time.Minute)
	h.mustSend(t, "f")
	if n := h.errorLogs(); n != 2 {
		t.Errorf("%d ERROR lines, want 2 (one per endpoint)", n)
	}
}

// A fallback that answers 426 (to the heartbeat mirror) gets no mirrors
// until its backoff ends, and a primary outage meanwhile does not fail over
// to it: the agent keeps trying its primary, which never stops.
func TestUpgradeRequiredOnFallbackKeepsPrimary(t *testing.T) {
	h := newHarness(t, true, 0)
	h.tr.set(primaryURL, nil)
	h.tr.set(fallbackURL, upgrade(3))
	if err := h.c.SendHeartbeat(context.Background(), hb); err != nil {
		t.Fatal(err)
	}
	if got := summary(h.tr.take()); got != "p f" {
		t.Fatalf("heartbeat + mirror: %q", got)
	}
	if st := h.c.UpgradeStatus(); len(st.Rejecting) != 1 || st.Rejecting[0] != (UpgradeRejection{Endpoint: "fallback", URL: fallbackURL, MinVersion: 3}) {
		t.Fatalf("status %+v", st)
	}
	if n := h.errorLogs(); n != 1 {
		t.Fatalf("the mirror's 426 is not logged at ERROR:\n%s", h.logs)
	}
	h.clk.Advance(time.Minute)
	if err := h.c.SendHeartbeat(context.Background(), hb); err != nil {
		t.Fatal(err)
	}
	if got := summary(h.tr.take()); got != "p" {
		t.Fatalf("mirror during the fallback's backoff: %q", got)
	}
	// The primary goes down: retried, never failed over to the refusing
	// fallback.
	h.tr.set(primaryURL, netErr)
	h.mustSend(t, "p p p p")
	if h.c.InFallback() {
		t.Fatal("failed over to a fallback that refuses the protocol version")
	}
	h.tr.set(primaryURL, nil)
	h.mustSend(t, "p")
	// The fallback's backoff ends: the next mirror asks it again, and a 2xx
	// clears it.
	h.tr.set(fallbackURL, nil)
	h.clk.Advance(UpgradeBackoffMin)
	if err := h.c.SendHeartbeat(context.Background(), hb); err != nil {
		t.Fatal(err)
	}
	if got := summary(h.tr.take()); got != "p f" {
		t.Fatalf("mirror after the backoff: %q", got)
	}
	if st := h.c.UpgradeStatus(); len(st.Rejecting) != 0 {
		t.Fatalf("status %+v", st)
	}
}

// In Fallback after a primary outage, a fallback 426 sends the client back
// to its primary with full retries, and the batch gets one primary attempt
// at once.
func TestUpgradeRequiredOnFallbackDuringOutageReturnsToPrimary(t *testing.T) {
	h := newHarness(t, true, 0)
	h.tr.set(primaryURL, netErr)
	h.tr.set(fallbackURL, nil)
	h.mustSend(t, "p p p p f")
	h.tr.set(fallbackURL, upgrade(2))
	h.clk.Advance(10 * time.Second)
	h.mustSend(t, "f p")
	h.clk.Advance(10 * time.Second)
	if h.mustSend(t, "p p p p") == nil {
		t.Fatal("primary down and fallback refusing: want a dropped batch")
	}
	if h.c.InFallback() {
		t.Fatal("still in Fallback with a refusing fallback")
	}
	h.tr.set(primaryURL, nil)
	if err := h.mustSend(t, "p"); err != nil {
		t.Fatal(err)
	}
}

// A 426 without the upgrade_required code (a proxy, a misconfigured
// endpoint) is an ordinary rejection: no backoff, no failover.
func TestBare426IsAPlainRejection(t *testing.T) {
	h := newHarness(t, true, 0)
	h.tr.set(primaryURL, &HTTPError{Status: http.StatusUpgradeRequired})
	err := h.mustSend(t, "p")
	if err == nil || IsUpgradeRequired(err) {
		t.Fatalf("err = %v", err)
	}
	if h.c.InFallback() || len(h.c.UpgradeStatus().Rejecting) != 0 {
		t.Fatal("a bare 426 started the upgrade backoff")
	}
	h.mustSend(t, "p")
}

// The backoff is jittered by ±10 %, and the ERROR is repeated at most once
// per day while the endpoint keeps refusing.
func TestUpgradeRequiredJitterAndDailyLog(t *testing.T) {
	h := newHarness(t, false, 1)
	h.tr.set(primaryURL, upgrade(2))
	h.mustSend(t, "p")
	h.clk.Advance(UpgradeBackoffMin + UpgradeBackoffMin/10 - time.Second)
	h.mustBeat(t, "")
	h.clk.Advance(time.Second)
	h.mustBeat(t, "p")
	for range 5 { // 33, 66, 132, 264, 396 min: past a day
		h.clk.Advance(UpgradeBackoffMax + UpgradeBackoffMax/10)
		h.mustBeat(t, "p")
	}
	if n := h.errorLogs(); n != 2 {
		t.Errorf("%d ERROR lines over a day of refusals, want 2:\n%s", n, h.logs)
	}
}

// A wall clock set back (the test clock has no monotonic reading) must not
// park an endpoint for the size of the jump: a next more than one backoff
// ahead counts as due.
func TestUpgradeRequiredClockSetBack(t *testing.T) {
	h := newHarness(t, false, 0)
	h.tr.set(primaryURL, upgrade(2))
	h.mustSend(t, "p")
	h.clk.Advance(-24 * time.Hour)
	h.mustSend(t, "")
	h.mustBeat(t, "p")
	h.mustBeat(t, "")
}

// The gate counts concurrent 426s of one state once, so they double the
// backoff once, and a probe that gets no answer still waits a backoff.
// Only a heartbeat claims a set gate; a clear one takes any batch.
func TestGateSequencing(t *testing.T) {
	var g gate
	seqA, okA := g.claim(t0, HeartbeatPath)
	seqB, okB := g.claim(t0, IngestPath)
	if !okA || !okB {
		t.Fatal("an unset gate refused a claim")
	}
	if changed, began, log := g.reject(t0, seqA, 2, 0); !changed || !began || !log {
		t.Fatalf("first 426: changed %v log %v", changed, log)
	}
	if changed, _, _ := g.reject(t0, seqB, 2, 0); changed || g.backoff != UpgradeBackoffMin {
		t.Fatalf("second concurrent 426: changed %v, backoff %v", changed, g.backoff)
	}
	if _, ok := g.claim(t0.Add(UpgradeBackoffMin-time.Second), HeartbeatPath); ok {
		t.Fatal("claimed during the backoff")
	}
	due := t0.Add(UpgradeBackoffMin)
	for _, at := range []time.Time{due, due.Add(24 * time.Hour), t0.Add(-24 * time.Hour)} {
		if _, ok := g.claim(at, IngestPath); ok || !g.closed(at, IngestPath) {
			t.Fatalf("a collect batch claimed the set gate at %v", at)
		}
	}
	seq, ok := g.claim(due, HeartbeatPath)
	if !ok {
		t.Fatal("not claimable once due")
	}
	if _, ok := g.claim(due, HeartbeatPath); ok {
		t.Fatal("a due gate was claimed twice")
	}
	// No answer to the probe: the gate waits another backoff.
	if _, ok := g.claim(due.Add(UpgradeBackoffMin-time.Second), HeartbeatPath); ok {
		t.Fatal("claimed before the unanswered probe's wait ended")
	}
	if changed, began, log := g.reject(due, seq, 2, 0); !changed || began || log || g.backoff != 2*UpgradeBackoffMin {
		t.Fatalf("426 to the probe: changed %v began %v log %v backoff %v", changed, began, log, g.backoff)
	}
	if !g.accept() || g.active || g.accept() {
		t.Fatal("accept did not clear exactly once")
	}
	if _, ok := g.claim(due, IngestPath); !ok {
		t.Fatal("a cleared gate refused a collect batch")
	}
}

// HTTPTransport reads the code and the oldest accepted version from the
// body of a receiver's 426 (as the receivers write it,
// api.WriteUpgradeRequired), never from the Upgrade header; a bare 426 has
// no code and is no upgrade-required answer. A malformed
// min_protocol_version reads as 0 and keeps the code.
func TestHTTPTransportUpgradeRequired(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if v, ok := strings.CutPrefix(r.URL.Path, "/field/"); ok {
			// A receiver (or something in front of it) that writes the
			// field as another JSON type.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUpgradeRequired)
			fmt.Fprintf(w, `{"error":{"code":"upgrade_required","message":"too old"},"min_protocol_version":%s}`, v)
			return
		}
		switch r.URL.Path {
		case "/bare":
			w.Header().Set("Upgrade", "zeroaggro-protocol/2")
			w.WriteHeader(http.StatusUpgradeRequired)
		case "/header-only":
			// The code without min_protocol_version: the header is ignored.
			w.Header().Set("Upgrade", "zeroaggro-protocol/2")
			api.WriteError(w, api.CodeUpgradeRequired, "too old", "version")
		case "/implausible":
			api.WriteUpgradeRequired(w, "too old", api.MaxProtocolVersion+1)
		default:
			api.WriteUpgradeRequired(w, "protocol version 1 is no longer supported", 2)
		}
	}))
	defer srv.Close()
	tr := NewHTTPTransport("test", time.Second)
	body := []byte(`{}`)
	for _, tc := range []struct {
		path string
		min  int
	}{
		{"/x", 2}, {"/header-only", 0}, {"/implausible", 0},
		{"/field/4", 4}, {`/field/"3"`, 0}, {"/field/2.5", 0}, {"/field/1e30", 0}, {"/field/-1", 0},
		{"/field/null", 0}, {"/field/99999999999999999999", 0}, {"/field/[2]", 0},
	} {
		err := tr.Post(context.Background(), srv.URL+tc.path, "tok", body)
		var he *HTTPError
		if !errors.As(err, &he) || !he.UpgradeRequired() || he.MinVersion != tc.min || he.Code != api.CodeUpgradeRequired || !IsUpgradeRequired(err) {
			t.Fatalf("%s: err = %#v, want upgrade required with MinVersion %d", tc.path, err, tc.min)
		}
	}
	err := tr.Post(context.Background(), srv.URL+"/bare", "tok", body)
	var he *HTTPError
	if !errors.As(err, &he) || he.UpgradeRequired() || he.Code != "" || he.MinVersion != 0 || IsUpgradeRequired(err) {
		t.Fatalf("bare 426: err = %#v", err)
	}
	// Another status with the code is not an upgrade-required answer.
	if (&HTTPError{Status: 400, Code: api.CodeUpgradeRequired}).UpgradeRequired() {
		t.Fatal("a 400 counted as upgrade required")
	}
}

// Over HTTP/2 with TLS, the production path to an https cloud, the Upgrade
// header does not arrive (it is hop by hop), and the agent still learns the
// oldest accepted version from the body.
func TestHTTPTransportUpgradeRequiredOverHTTP2(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("request over %s, want HTTP/2", r.Proto)
		}
		api.WriteUpgradeRequired(w, "protocol version 1 is no longer supported", 3)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	tr := NewHTTPTransport("test", 5*time.Second)
	// The agent's own transport (http.DefaultTransport, which negotiates
	// HTTP/2), trusting only the test server's certificate.
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	tr.client.Transport = base
	defer base.CloseIdleConnections()

	err := tr.Post(context.Background(), srv.URL+IngestPath, "tok", []byte(`{}`))
	var he *HTTPError
	if !errors.As(err, &he) || !he.UpgradeRequired() || he.MinVersion != 3 {
		t.Fatalf("err = %#v, want upgrade required with MinVersion 3", err)
	}
}

// The real client against a receiver that cuts the agent's version off:
// the agent fails over and sends the primary nothing more.
func TestUpgradeRequiredEndToEndOverHTTP(t *testing.T) {
	var primaryCalls, fallbackCalls int
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryCalls++
		if _, err := protocol.DecodeBatchWithRange(r.Body, protocol.Version+1, protocol.Version); errors.Is(err, protocol.ErrUpgradeRequired) {
			api.WriteUpgradeRequired(w, err.Error(), protocol.Version+1)
			return
		}
		t.Errorf("primary decoded a batch: want a 426")
	}))
	defer primary.Close()
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fallbackCalls++
		api.WriteJSON(w, http.StatusOK, api.IngestAck{Accepted: true, ServerTime: time.Now()})
	}))
	defer fallback.Close()
	c, err := NewClient(Options{
		Primary:   Endpoint{URL: primary.URL, Token: "p"},
		Fallback:  Endpoint{URL: fallback.URL, Token: "f"},
		Transport: NewHTTPTransport("test", 5*time.Second),
		Logger:    slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if err := c.SendHeartbeat(context.Background(), hb); err != nil {
			t.Fatal(err)
		}
	}
	if primaryCalls != 1 || fallbackCalls != 5 {
		t.Fatalf("primary %d calls, fallback %d; want 1 and 5", primaryCalls, fallbackCalls)
	}
	if st := c.UpgradeStatus(); len(st.Rejecting) != 1 || st.Rejecting[0].MinVersion != protocol.Version+1 {
		t.Fatalf("status %+v", st)
	}
}

// reasons renders the fallback calls' failover_reason, "-" when omitted.
func reasons(calls []call) string {
	var s []string
	for _, c := range calls {
		if !strings.HasPrefix(c.url, fallbackURL) {
			continue
		}
		r := string(c.reason)
		if r == "" {
			r = "-"
		}
		s = append(s, r)
	}
	return strings.Join(s, " ")
}

// While the primary refuses the agent's protocol version, every batch the
// fallback gets says why (failover_reason "upgrade_required"), so the relay
// does not page "ZeroAggro Cloud unreachable" for a reachable cloud. An
// ordinary outage failover and the heartbeat mirror carry no reason.
func TestFallbackBatchesCarryTheFailoverReason(t *testing.T) {
	h := newHarness(t, true, 0)
	h.tr.set(primaryURL, upgrade(2))
	h.tr.set(fallbackURL, nil)
	h.send(t)
	if got := reasons(h.tr.take()); got != "upgrade_required" {
		t.Fatalf("ingest after a primary 426: reasons %q", got)
	}
	h.clk.Advance(time.Minute)
	h.sendHeartbeat(t)
	if got := reasons(h.tr.take()); got != "upgrade_required" {
		t.Fatalf("heartbeat in the cooldown: reasons %q", got)
	}

	// The primary takes the agent again: the heartbeat probe finds it so;
	// its mirror, liveness only until the primary has the snapshots,
	// carries no reason, nor do later ones.
	h.tr.set(primaryURL, nil)
	h.clk.Advance(UpgradeBackoffMin)
	h.sendHeartbeat(t)
	if calls := h.tr.take(); render(t, calls, HeartbeatPath) != "p: f:fallback" || reasons(calls) != "-" {
		t.Fatalf("recovery probe: calls %q, reasons %q", render(t, calls, HeartbeatPath), reasons(calls))
	}
	h.send(t)
	h.tr.take()
	h.sendHeartbeat(t)
	if got := render(t, h.tr.take(), HeartbeatPath); got != "p: f:primary" {
		t.Fatalf("after recovery: calls %q", got)
	}

	// An outage is an ordinary failover: no reason.
	h.tr.set(primaryURL, status(503))
	h.send(t)
	if got := reasons(h.tr.take()); got != "-" {
		t.Fatalf("outage failover: reasons %q", got)
	}
	h.sendHeartbeat(t)
	if got := reasons(h.tr.take()); got != "-" {
		t.Fatalf("heartbeat in an outage: reasons %q", got)
	}
}

func TestOnlyUpgradeRequired(t *testing.T) {
	refused := &HTTPError{Status: http.StatusUpgradeRequired, Code: api.CodeUpgradeRequired}
	other := &HTTPError{Status: http.StatusServiceUnavailable}
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"sentinel", ErrUpgradeRequired, true},
		{"backoff wait", errUpgradeWait, true},
		{"426 answer", refused, true},
		{"wrapped 426", &EndpointError{Endpoint: "primary", Err: refused}, true},
		{"join of 426s", errors.Join(refused, fmt.Errorf("x: %w", errUpgradeWait)), true},
		{"bare 426", &HTTPError{Status: http.StatusUpgradeRequired}, false},
		{"other", other, false},
		{"join with other", errors.Join(refused, other), false},
		{"nested join with other", fmt.Errorf("batch: %w", errors.Join(refused, errors.Join(errUpgradeWait, other))), false},
		{"multi %w with other", fmt.Errorf("%w; %w", refused, other), false},
	} {
		if got := OnlyUpgradeRequired(tc.err); got != tc.want {
			t.Errorf("%s: OnlyUpgradeRequired = %v, want %v", tc.name, got, tc.want)
		}
	}
}
