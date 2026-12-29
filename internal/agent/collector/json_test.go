package collector

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/agent/config"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// secret marks response content that must never show up in an error.
const secret = "SECRET-BODY"

func f64(v float64) *float64 { return &v }

func jsonCfg(rawURL string, metrics ...config.JSONMetric) config.LocalJSON {
	if len(metrics) == 0 {
		metrics = []config.JSONMetric{{Name: "a_count", Path: "a"}}
	}
	return config.LocalJSON{Name: "minecraft", URL: rawURL, SourceID: "host/json/minecraft",
		Timeout: 5 * time.Second, Metrics: metrics}
}

// serveJSON starts a 127.0.0.1 server answering every request with body.
func serveJSON(t *testing.T, body string) *httptest.Server {
	t.Helper()
	return serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	})
}

func serve(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

// fixedLookup resolves every name to ips and counts calls.
type fixedLookup struct {
	ips   []netip.Addr
	err   error
	calls atomic.Int32
}

func (l *fixedLookup) lookup(_ context.Context, network, _ string) ([]netip.Addr, error) {
	l.calls.Add(1)
	if network != "ip" {
		return nil, fmt.Errorf("unexpected network %q", network)
	}
	return l.ips, l.err
}

func addrs(s ...string) []netip.Addr {
	out := make([]netip.Addr, len(s))
	for i, a := range s {
		out[i] = netip.MustParseAddr(a)
	}
	return out
}

// recordingDial records every address it is asked to dial and then dials it
// for real (only loopback test servers are ever reachable).
type recordingDial struct {
	addrs []string
}

func (d *recordingDial) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	d.addrs = append(d.addrs, addr)
	return (&net.Dialer{}).DialContext(ctx, network, addr)
}

// hostURL rewrites a test server URL to use host instead of 127.0.0.1.
func hostURL(t *testing.T, srv *httptest.Server, host string) string {
	t.Helper()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	u.Host = net.JoinHostPort(host, u.Port())
	return u.String()
}

func TestLocalJSONHappyPath(t *testing.T) {
	var gotUA, gotCookie, gotAuth string
	srv := serve(t, func(w http.ResponseWriter, r *http.Request) {
		gotUA, gotCookie, gotAuth = r.UserAgent(), r.Header.Get("Cookie"), r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"players":{"online":20,"max":50},"worlds":[{"tps":19.5},{"tps":12}],"neg":-3.25,"extra":"ignored"}`))
	})
	cfg := jsonCfg(srv.URL+"/stats",
		config.JSONMetric{Name: "players_online_count", Path: "players.online", Warn: f64(20), Critical: f64(30)},
		config.JSONMetric{Name: "players_max_count", Path: "players.max"},
		config.JSONMetric{Name: "world0_tps_count", Path: "worlds.0.tps", Warn: f64(15), Critical: f64(19.5)},
		config.JSONMetric{Name: "world1_tps_count", Path: "worlds.1.tps", Warn: f64(12.000001)},
		config.JSONMetric{Name: "neg_count", Path: "neg", Critical: f64(-3.25)},
	)
	res, err := NewLocalJSON(cfg).Collect(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	issues := checkResult(t, res, "host/json/minecraft")
	want := map[string]float64{
		"players_online_count": 20, "players_max_count": 50,
		"world0_tps_count": 19.5, "world1_tps_count": 12, "neg_count": -3.25,
	}
	if m := metricValues(res); fmt.Sprint(m) != fmt.Sprint(want) {
		t.Errorf("metrics = %v, want %v", m, want)
	}
	for i, m := range res.Metrics { // config order
		if m.MetricName != cfg.Metrics[i].Name {
			t.Errorf("metric %d = %q, want %q", i, m.MetricName, cfg.Metrics[i].Name)
		}
	}
	wantIssues := map[protocol.StableKey]struct {
		sev   protocol.Severity
		title string
	}{
		"json:minecraft:players_online_count": {protocol.SeverityWarn, "minecraft players_online_count at 20 (warn ≥ 20)"},
		"json:minecraft:world0_tps_count":     {protocol.SeverityCritical, "minecraft world0_tps_count at 19.5 (critical ≥ 19.5)"},
		"json:minecraft:neg_count":            {protocol.SeverityCritical, "minecraft neg_count at -3.25 (critical ≥ -3.25)"},
	}
	if len(issues) != len(wantIssues) {
		t.Errorf("issues = %+v", issues)
	}
	for k, w := range wantIssues {
		got, ok := issues[k]
		if !ok || got.Severity != w.sev || got.Title != w.title {
			t.Errorf("issue %s = %+v, want %+v", k, got, w)
		}
		if !strings.Contains(got.Detail, srv.URL+"/stats") {
			t.Errorf("issue %s detail = %q", k, got.Detail)
		}
	}
	if gotUA != "zeroaggro-agent" || gotCookie != "" || gotAuth != "" {
		t.Errorf("request headers: UA %q, Cookie %q, Authorization %q", gotUA, gotCookie, gotAuth)
	}
}

func TestLocalJSONAllClearHasEmptyIssues(t *testing.T) {
	srv := serveJSON(t, `{"a": 1}`)
	cfg := jsonCfg(srv.URL, config.JSONMetric{Name: "a_count", Path: "a", Warn: f64(2)})
	res, err := NewLocalJSON(cfg).Collect(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	if issues := checkResult(t, res, cfg.SourceID); len(issues) != 0 || res.Snapshot.Issues == nil {
		t.Fatalf("issues = %#v", res.Snapshot.Issues)
	}
}

func TestLocalJSONLongNamesAreTruncated(t *testing.T) {
	srv := serveJSON(t, `{"a": 5}`)
	name := strings.Repeat("ä", 64)
	cfg := jsonCfg(srv.URL+"/"+strings.Repeat("p", 2*protocol.MaxDetailLen),
		config.JSONMetric{Name: "a_count", Path: "a", Warn: f64(1)})
	cfg.Name = name
	res, err := NewLocalJSON(cfg).Collect(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	checkResult(t, res, cfg.SourceID) // validates title/detail lengths
	if len(res.Snapshot.Issues) != 1 {
		t.Fatalf("issues = %+v", res.Snapshot.Issues)
	}
}

// big returns a valid JSON document of exactly n bytes with "a": 1.
func big(n int) string {
	const prefix, suffix = `{"a":1,"pad":"`, `"}`
	return prefix + strings.Repeat("x", n-len(prefix)-len(suffix)) + suffix
}

func TestLocalJSONBodyLimitEdge(t *testing.T) {
	body := big(MaxJSONBody)
	if len(body) != MaxJSONBody {
		t.Fatalf("body is %d bytes", len(body))
	}
	srv := serveJSON(t, body)
	res, err := NewLocalJSON(jsonCfg(srv.URL)).Collect(context.Background(), now)
	if err != nil {
		t.Fatalf("exactly %d bytes: %v", MaxJSONBody, err)
	}
	if metricValues(res)["a_count"] != 1 {
		t.Errorf("metrics = %v", metricValues(res))
	}
}

// expectFailure asserts that collecting fails with no output and that the
// error mentions want but never the response body.
func expectFailure(t *testing.T, c Collector, want string) error {
	t.Helper()
	res, err := c.Collect(context.Background(), now)
	if err == nil {
		t.Fatalf("Collect succeeded: %+v", res)
	}
	if res.Snapshot != nil || len(res.Metrics) != 0 {
		t.Errorf("failure still produced output: %+v", res)
	}
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not contain %q", err, want)
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("error leaks the body: %q", err)
	}
	return err
}

func TestLocalJSONFailuresOmitTarget(t *testing.T) {
	// Every case has a good mapping first, so partial output would show.
	good := config.JSONMetric{Name: "ok_count", Path: "ok"}
	cases := []struct {
		name, body, path, want string
	}{
		{"missing key", `{"ok":1,"a":{"b":1}}`, "a.c", `key "c" not found`},
		{"missing top-level", `{"ok":1}`, "players.online", `key "players" not found`},
		{"index out of range", `{"ok":1,"w":[1]}`, "w.1", "out of range"},
		{"negative index", `{"ok":1,"w":[1]}`, "w.-1", "not an array index"},
		{"signed index", `{"ok":1,"w":[1]}`, "w.+0", "not an array index"},
		{"key on array", `{"ok":1,"w":[1]}`, "w.x", "not an array index"},
		{"descend into number", `{"ok":1,"a":5}`, "a.b", "cannot descend into a number"},
		{"string value", `{"ok":1,"a":"` + secret + `"}`, "a", "value is a string"},
		{"numeric string", `{"ok":1,"a":"42"}`, "a", "value is a string"},
		{"null value", `{"ok":1,"a":null}`, "a", "value is null"},
		{"bool value", `{"ok":1,"a":true}`, "a", "value is a bool"},
		{"object value", `{"ok":1,"a":{"` + secret + `":1}}`, "a", "value is an object"},
		{"array value", `{"ok":1,"a":[1]}`, "a", "value is an array"},
		{"overflow", `{"ok":1,"a":1e999}`, "a", "out of float64 range"},
		{"negative overflow", `{"ok":1,"a":-1e999}`, "a", "out of float64 range"},
		{"invalid json", `{"ok":1,"a":` + secret, "a", "decode JSON"},
		{"empty body", ``, "a", "decode JSON"},
		{"trailing data", `{"ok":1,"a":1} {"` + secret + `":2}`, "a", "after the top-level value"},
		{"oversized body", big(MaxJSONBody + 1), "a", fmt.Sprintf("exceeds %d bytes", MaxJSONBody)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := serveJSON(t, tc.body)
			cfg := jsonCfg(srv.URL, good, config.JSONMetric{Name: "a_count", Path: tc.path, Warn: f64(0)})
			expectFailure(t, NewLocalJSON(cfg), tc.want)
		})
	}
}

func TestLocalJSONNon2xx(t *testing.T) {
	for _, code := range []int{http.StatusNoContent + 100, http.StatusNotFound, http.StatusInternalServerError} {
		srv := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"a":1,"x":"` + secret + `"}`))
		})
		expectFailure(t, NewLocalJSON(jsonCfg(srv.URL)), fmt.Sprintf("HTTP status %d", code))
	}
}

func TestLocalJSONRefusesRedirect(t *testing.T) {
	var targetHit atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/stats", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/ok", http.StatusFound)
	})
	mux.HandleFunc("/ok", func(w http.ResponseWriter, _ *http.Request) {
		targetHit.Store(true)
		_, _ = w.Write([]byte(`{"a":1}`))
	})
	srv := serve(t, mux.ServeHTTP)
	expectFailure(t, NewLocalJSON(jsonCfg(srv.URL+"/stats")), "redirects are not followed")
	if targetHit.Load() {
		t.Error("redirect target was requested")
	}
}

func TestLocalJSONTimeout(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
	}{
		{"before headers", func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }},
		{"during body", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"a":`))
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := serve(t, tc.handler)
			cfg := jsonCfg(srv.URL)
			cfg.Timeout = 50 * time.Millisecond
			err := expectFailure(t, NewLocalJSON(cfg), "")
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("err = %v, want a deadline error", err)
			}
		})
	}
}

func TestLocalJSONHonoursCallerContext(t *testing.T) {
	srv := serve(t, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NewLocalJSON(jsonCfg(srv.URL)).Collect(ctx, now); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestLocalJSONIgnoresProxyEnv(t *testing.T) {
	// Go reads the proxy variables once per process, so the Setenv half only
	// bites if nothing read them earlier; the Proxy == nil assertion below is
	// the part that always catches a regression. Keep both.
	//
	// A non-loopback-looking name keeps Go's own "never proxy loopback" rule
	// out of play: with a proxy-aware transport this request would go to the
	// dead proxy and fail.
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("http_proxy", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	srv := serveJSON(t, `{"a": 7}`)
	look := &fixedLookup{ips: addrs("127.0.0.1")}
	c := newLocalJSON(jsonCfg(hostURL(t, srv, "metrics.test")), look.lookup, (&net.Dialer{}).DialContext)
	if c.client.Transport.(*http.Transport).Proxy != nil {
		t.Fatal("transport has a proxy func")
	}
	res, err := c.Collect(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	if metricValues(res)["a_count"] != 7 || look.calls.Load() != 1 {
		t.Errorf("metrics = %v, lookups = %d", metricValues(res), look.calls.Load())
	}
}

func TestLoopbackDial(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())

	cases := []struct {
		name      string
		host      string
		ips       []netip.Addr
		lookupErr error
		wantDial  []string
		wantErr   string
	}{
		{"localhost to 127.0.0.1", "localhost", addrs("127.0.0.1"), nil, []string{"127.0.0.1:" + port}, ""},
		{"mapped loopback", "metrics.test", addrs("::ffff:127.0.0.1"), nil, []string{"127.0.0.1:" + port}, ""},
		{"rebinding mix", "evil.test", addrs("127.0.0.1", "10.0.0.5"), nil, nil, "non-loopback address 10.0.0.5"},
		{"public only", "evil.test", addrs("93.184.216.34"), nil, nil, "non-loopback address 93.184.216.34"},
		{"no addresses", "evil.test", nil, nil, nil, "no addresses"},
		{"resolver error", "evil.test", nil, errors.New("SERVFAIL"), nil, "SERVFAIL"},
		{"literal loopback skips lookup", "127.0.0.1", nil, errors.New("must not resolve"), []string{"127.0.0.1:" + port}, ""},
		{"literal non-loopback", "10.0.0.1", nil, errors.New("must not resolve"), nil, "non-loopback address 10.0.0.1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			look := &fixedLookup{ips: tc.ips, err: tc.lookupErr}
			rec := &recordingDial{}
			conn, err := loopbackDial(look.lookup, rec.dial)(context.Background(), "tcp", net.JoinHostPort(tc.host, port))
			if conn != nil {
				_ = conn.Close()
			}
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
			if fmt.Sprint(rec.addrs) != fmt.Sprint(tc.wantDial) {
				t.Errorf("dialed %v, want %v (never the host name)", rec.addrs, tc.wantDial)
			}
		})
	}
}

func TestLoopbackDialTriesEveryCheckedAddress(t *testing.T) {
	rec := &recordingDial{}
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		rec.addrs = append(rec.addrs, addr)
		return nil, errors.New("refused")
	}
	look := &fixedLookup{ips: addrs("127.0.0.2", "::1")}
	_, err := loopbackDial(look.lookup, dial)(context.Background(), "tcp", "localhost:80")
	if err == nil || fmt.Sprint(rec.addrs) != "[127.0.0.2:80 [::1]:80]" {
		t.Fatalf("err = %v, dialed %v", err, rec.addrs)
	}
}

func TestLocalJSONDialGuardEndToEnd(t *testing.T) {
	var hits atomic.Int32
	srv := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"a":1}`))
	})
	rebinding := &fixedLookup{ips: addrs("127.0.0.1", "10.0.0.5")}
	rec := &recordingDial{}
	c := newLocalJSON(jsonCfg(hostURL(t, srv, "rebind.test")), rebinding.lookup, rec.dial)
	expectFailure(t, c, "non-loopback address 10.0.0.5")
	if len(rec.addrs) != 0 || hits.Load() != 0 {
		t.Errorf("dialed %v, server hits %d", rec.addrs, hits.Load())
	}

	// With the opt-in the guard is skipped: the resolver is never asked and
	// the transport dials the name as given.
	cfg := jsonCfg(hostURL(t, srv, "127.0.0.1"))
	cfg.AllowNonLoopback = true
	rec = &recordingDial{}
	c = newLocalJSON(cfg, rebinding.lookup, rec.dial)
	rebinding.calls.Store(0)
	if _, err := c.Collect(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if rebinding.calls.Load() != 0 || len(rec.addrs) != 1 || hits.Load() != 1 {
		t.Errorf("lookups %d, dialed %v, hits %d", rebinding.calls.Load(), rec.addrs, hits.Load())
	}
}

func TestLocalJSONOptInSkipsGuardForNames(t *testing.T) {
	// The opt-in passes a host name straight to the dialer (no loopback check).
	rec := &recordingDial{}
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		rec.addrs = append(rec.addrs, addr)
		return nil, errors.New("offline")
	}
	cfg := jsonCfg("http://nas.lan:8080/stats")
	cfg.AllowNonLoopback = true
	look := &fixedLookup{ips: addrs("192.168.1.5")}
	expectFailure(t, newLocalJSON(cfg, look.lookup, dial), "offline")
	if look.calls.Load() != 0 || fmt.Sprint(rec.addrs) != "[nas.lan:8080]" {
		t.Errorf("lookups %d, dialed %v", look.calls.Load(), rec.addrs)
	}
}

func TestFormatNumber(t *testing.T) {
	for v, want := range map[float64]string{
		0: "0", 20: "20", 19.5: "19.5", -3.25: "-3.25", 0.05: "0.05",
		1234567: "1234567", 1e20: "1e+20", 1e-9: "1e-09",
	} {
		if got := formatNumber(v); got != want {
			t.Errorf("formatNumber(%v) = %q, want %q", v, got, want)
		}
	}
}

func TestLocalJSONRedactsURLInDetailsAndErrors(t *testing.T) {
	const query = "key=QUERY-SECRET"
	srv := serveJSON(t, `{"a": 9}`)
	cfg := jsonCfg(srv.URL+"/stats?"+query+"#frag", config.JSONMetric{Name: "a_count", Path: "a", Warn: f64(1)})
	res, err := NewLocalJSON(cfg).Collect(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	o := checkResult(t, res, "host/json/minecraft")["json:minecraft:a_count"]
	if o.Detail != `JSON path "a" of `+srv.URL+"/stats" {
		t.Errorf("detail = %q, want the URL without query or fragment", o.Detail)
	}

	// A transport error (url.Error carries the full URL) must not echo it.
	dead := serveJSON(t, `{}`)
	deadURL := dead.URL
	dead.Close()
	err = expectFailure(t, NewLocalJSON(jsonCfg(deadURL+"/stats?"+query)), "GET "+deadURL+"/stats:")
	if strings.Contains(err.Error(), query) {
		t.Errorf("error leaks the query: %q", err)
	}
}

func TestLocalJSONOptInStillRefusesRedirectsAndProxy(t *testing.T) {
	var targetHit atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/stats", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/ok", http.StatusFound)
	})
	mux.HandleFunc("/ok", func(w http.ResponseWriter, _ *http.Request) {
		targetHit.Store(true)
		_, _ = w.Write([]byte(`{"a":1}`))
	})
	srv := serve(t, mux.ServeHTTP)
	cfg := jsonCfg(srv.URL + "/stats")
	cfg.AllowNonLoopback = true
	c := newLocalJSON(cfg, (&fixedLookup{}).lookup, (&net.Dialer{}).DialContext)
	if c.client.Transport.(*http.Transport).Proxy != nil {
		t.Error("opt-in transport has a proxy func")
	}
	expectFailure(t, c, "redirects are not followed")
	if targetHit.Load() {
		t.Error("redirect target was requested")
	}
}

func TestLocalJSONResponseHeaderCap(t *testing.T) {
	srv := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Big", strings.Repeat("h", maxJSONHeaderBytes+1))
		_, _ = w.Write([]byte(`{"a":1}`))
	})
	expectFailure(t, NewLocalJSON(jsonCfg(srv.URL)), "")
}

func TestLocalJSONDoesNotRequestCompression(t *testing.T) {
	var accept string
	srv := serve(t, func(w http.ResponseWriter, r *http.Request) {
		accept = r.Header.Get("Accept-Encoding")
		_, _ = w.Write([]byte(`{"a":1}`))
	})
	if _, err := NewLocalJSON(jsonCfg(srv.URL)).Collect(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if accept != "" {
		t.Errorf("Accept-Encoding = %q, want none (the body cap must bound decoded bytes)", accept)
	}
}
