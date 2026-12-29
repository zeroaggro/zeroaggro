package httpapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/engine/enginetest"
	"github.com/zeroaggro/zeroaggro/internal/relay/httpapi"
	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

type fixture struct {
	h       *enginetest.Harness
	handler http.Handler
}

func newFixture(t *testing.T, opts httpapi.Options) *fixture {
	t.Helper()
	tg := enginetest.NewTelegram(t)
	return newFixtureFrom(t, enginetest.DefaultConfig(t, tg), enginetest.NewClock(enginetest.T0), tg, opts)
}

// newFixtureFrom builds a fixture on config c (and its DB), e.g. to reopen
// the store of an earlier fixture.
func newFixtureFrom(t *testing.T, c enginetest.Config, clock *enginetest.Clock, tg *enginetest.Telegram, opts httpapi.Options) *fixture {
	t.Helper()
	h := enginetest.NewHarness(t, c, clock, tg)
	opts.Now = h.Clock.Now
	if opts.Logger == nil {
		opts.Logger = enginetest.Discard
	}
	return &fixture{h: h, handler: httpapi.New(h.Engine, h.Config, opts)}
}

type response struct {
	status int
	header http.Header
	body   []byte
}

func (f *fixture) do(t *testing.T, method, path, token string, body io.Reader) response {
	t.Helper()
	req := httptest.NewRequest(method, path, body)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return response{status: rec.Code, header: rec.Header(), body: rec.Body.Bytes()}
}

func batchJSON(t *testing.T, b protocol.Batch) io.Reader {
	t.Helper()
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(raw)
}

// wantError checks the ADR 0003 envelope: the status of code, exactly the
// keys code, message and (if set) field, and beside "error" only the typed
// detail fields of code (upgrade_required: min_protocol_version).
func wantError(t *testing.T, r response, code api.ErrorCode, field string) {
	t.Helper()
	if r.status != code.HTTPStatus() {
		t.Fatalf("status %d, want %d (%s); body %s", r.status, code.HTTPStatus(), code, r.body)
	}
	if ct := r.header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type %q", ct)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(r.body, &top); err != nil {
		t.Fatalf("not an error envelope: %s", r.body)
	}
	wantTop := []string{"error"}
	if code == api.CodeUpgradeRequired {
		wantTop = append(wantTop, "min_protocol_version")
	}
	if got := slices.Sorted(maps.Keys(top)); !slices.Equal(got, wantTop) {
		t.Fatalf("top-level keys %v, want %v: %s", got, wantTop, r.body)
	}
	var e map[string]any
	if err := json.Unmarshal(top["error"], &e); err != nil {
		t.Fatalf("not an error envelope: %s", r.body)
	}
	if e["code"] != string(code) || e["message"] == "" {
		t.Fatalf("error body %s, want code %s", r.body, code)
	}
	if f, ok := e["field"]; field == "" && ok || field != "" && f != field {
		t.Fatalf("field = %v, want %q (%s)", f, field, r.body)
	}
	wantKeys := 2
	if field != "" {
		wantKeys = 3
	}
	if len(e) != wantKeys {
		t.Fatalf("unexpected keys in %s", r.body)
	}
}

func keys(t *testing.T, raw []byte) []string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

var nasToken = enginetest.AgentToken("nas-01")

func validBatch() protocol.Batch {
	return enginetest.Batch(enginetest.T0, []protocol.Snapshot{
		enginetest.Snap("nas/disk", enginetest.Obs("var", protocol.SeverityCritical, "/var full", "ops")),
	}, []protocol.MetricSample{{Time: enginetest.T0, SourceID: "nas/disk", MetricName: "disk_used_percent", Value: 91.5}})
}

func TestIngestAckShape(t *testing.T) {
	f := newFixture(t, httpapi.Options{})
	f.h.Clock.Set(enginetest.T0.Add(123456 * time.Microsecond))
	r := f.do(t, http.MethodPost, "/api/v1/ingest", nasToken, batchJSON(t, validBatch()))
	if r.status != http.StatusOK {
		t.Fatalf("status %d: %s", r.status, r.body)
	}
	if got := strings.TrimSpace(string(r.body)); got != `{"accepted":true,"server_time":"2026-12-11T10:00:00.123456Z"}` {
		t.Fatalf("ack = %s", got)
	}
	r = f.do(t, http.MethodPost, "/api/v1/heartbeat", nasToken, batchJSON(t, enginetest.Batch(enginetest.T0, nil, nil)))
	if r.status != http.StatusOK || !slices.Equal(keys(t, r.body), []string{"accepted", "server_time"}) {
		t.Fatalf("heartbeat: %d %s", r.status, r.body)
	}
}

// TestIngestAcceptsUpdateStatus: the heartbeat's optional update status
// (#113) is accepted with or without the field and on both endpoints; the
// relay stores nothing of it yet (#115).
func TestIngestAcceptsUpdateStatus(t *testing.T) {
	f := newFixture(t, httpapi.Options{})
	checked := enginetest.T0.Add(-time.Hour)
	update := &protocol.UpdateStatus{
		Mode: protocol.UpdateModeNotify, Channel: protocol.UpdateChannelStable, State: "some_future_state",
		AvailableVersion: "v2.0.0", LastCheckAt: &checked,
	}
	for _, path := range []string{"/api/v1/ingest", "/api/v1/heartbeat"} {
		for _, u := range []*protocol.UpdateStatus{nil, update} {
			b := enginetest.Batch(enginetest.T0, nil, nil)
			if path == "/api/v1/ingest" {
				b = validBatch()
			}
			b.Heartbeat.Update = u
			if r := f.do(t, http.MethodPost, path, nasToken, batchJSON(t, b)); r.status != http.StatusOK {
				t.Fatalf("%s update=%v: %d %s", path, u != nil, r.status, r.body)
			}
		}
	}
	b := validBatch()
	b.Heartbeat.Update = &protocol.UpdateStatus{Mode: "manual", State: "idle"}
	wantError(t, f.do(t, http.MethodPost, "/api/v1/ingest", nasToken, batchJSON(t, b)), api.CodeInvalidBatch, "heartbeat.update.mode")
}

// A batch older than the oldest protocol version the relay accepts gets 426
// upgrade_required naming that version in the body (min_protocol_version)
// and, best effort, the Upgrade header, on both paths, and nothing of it
// is stored, not even liveness (ADR 0002 §3).
func TestIngestUpgradeRequired(t *testing.T) {
	f := newFixture(t, httpapi.Options{MinProtocolVersion: protocol.Version + 1})
	admin := enginetest.AdminToken
	before := f.do(t, http.MethodGet, "/api/v1/projects/home/nodes", admin, nil)
	for _, tc := range []struct {
		path  string
		batch protocol.Batch
	}{
		{"/api/v1/ingest", validBatch()},
		{"/api/v1/heartbeat", enginetest.Batch(enginetest.T0, nil, nil)},
	} {
		r := f.do(t, http.MethodPost, tc.path, nasToken, batchJSON(t, tc.batch))
		wantError(t, r, api.CodeUpgradeRequired, "version")
		if got, want := r.header.Get("Upgrade"), fmt.Sprintf("zeroaggro-protocol/%d", protocol.Version+1); got != want {
			t.Errorf("%s: Upgrade %q, want %q", tc.path, got, want)
		}
		if !strings.Contains(string(r.body), "upgrade the agent") {
			t.Errorf("%s: body %s", tc.path, r.body)
		}
		var full api.UpgradeRequiredError
		if err := json.Unmarshal(r.body, &full); err != nil || full.MinProtocolVersion != protocol.Version+1 {
			t.Errorf("%s: min_protocol_version = %d (%v), want %d", tc.path, full.MinProtocolVersion, err, protocol.Version+1)
		}
	}
	after := f.do(t, http.MethodGet, "/api/v1/projects/home/nodes", admin, nil)
	if before.status != http.StatusOK || !bytes.Equal(before.body, after.body) {
		t.Errorf("a 426 batch changed the nodes:\nbefore %d %s\nafter  %s", before.status, before.body, after.body)
	}
	if r := f.do(t, http.MethodGet, "/api/v1/projects/home/issues", admin, nil); r.status != http.StatusOK || strings.Contains(string(r.body), "nas/disk") {
		t.Errorf("issues after a 426: %d %s", r.status, r.body)
	}
	// Authentication comes first: a bad token is 401, not 426.
	wantError(t, f.do(t, http.MethodPost, "/api/v1/heartbeat", "nope", batchJSON(t, enginetest.Batch(enginetest.T0, nil, nil))), api.CodeUnauthorized, "")
	// Newer than the relay: 400 without Upgrade, since upgrading the agent
	// would not help.
	b := enginetest.Batch(enginetest.T0, nil, nil)
	b.Version = protocol.Version + 2
	r := f.do(t, http.MethodPost, "/api/v1/heartbeat", nasToken, batchJSON(t, b))
	wantError(t, r, api.CodeUnsupportedVersion, "version")
	if r.header.Get("Upgrade") != "" {
		t.Errorf("400 with Upgrade %q", r.header.Get("Upgrade"))
	}
}

// A 426 is recorded as the authenticated agent's refusal (ADR 0002 §8),
// only for an agent the relay has heard from: the agent ID comes from the
// token, never from the body, a refusal never creates the agent, and an
// unauthenticated request records nothing.
func TestIngestUpgradeRequiredRecordsRefusal(t *testing.T) {
	tg := enginetest.NewTelegram(t)
	c := enginetest.DefaultConfig(t, tg)
	clock := enginetest.NewClock(enginetest.T0)
	accepting := newFixtureFrom(t, c, clock, tg, httpapi.Options{})
	if r := accepting.do(t, http.MethodPost, "/api/v1/heartbeat", nasToken, batchJSON(t, enginetest.Batch(enginetest.T0, nil, nil))); r.status != http.StatusOK {
		t.Fatalf("heartbeat: %d %s", r.status, r.body)
	}
	accepting.h.Store.Close()

	clock.Advance(time.Minute)
	f := newFixtureFrom(t, c, clock, tg, httpapi.Options{MinProtocolVersion: protocol.Version + 1})
	before, _, _ := f.h.Store.AgentState(t.Context(), "nas-01")
	b := enginetest.Batch(enginetest.T0, nil, nil)
	b.Heartbeat.Hostname = "pi-02" // the body never names the agent
	wantError(t, f.do(t, http.MethodPost, "/api/v1/heartbeat", nasToken, batchJSON(t, b)), api.CodeUpgradeRequired, "version")
	st, _, err := f.h.Store.AgentState(t.Context(), "nas-01")
	if err != nil || st.Refusal.ProtocolVersion != protocol.Version || st.Refusal.MinProtocol != protocol.Version+1 || !st.Refusal.At.Equal(clock.Now()) {
		t.Fatalf("refusal = %+v (%v)", st.Refusal, err)
	}
	if !st.LastSeenAt.Equal(before.LastSeenAt) {
		t.Fatalf("a 426 moved last_seen_at: %v, was %v", st.LastSeenAt, before.LastSeenAt)
	}
	// pi-02 never sent an accepted batch: its 426 creates nothing.
	wantError(t, f.do(t, http.MethodPost, "/api/v1/heartbeat", enginetest.AgentToken("pi-02"), batchJSON(t, b)), api.CodeUpgradeRequired, "version")
	if _, ok, _ := f.h.Store.AgentState(t.Context(), "pi-02"); ok {
		t.Fatal("a 426 created pi-02")
	}
	// A bad token is 401 and records nothing, even a minute later.
	clock.Advance(2 * time.Minute)
	wantError(t, f.do(t, http.MethodPost, "/api/v1/heartbeat", "nope", batchJSON(t, b)), api.CodeUnauthorized, "")
	if st2, _, _ := f.h.Store.AgentState(t.Context(), "nas-01"); st2.Refusal != st.Refusal {
		t.Fatalf("an unauthenticated request moved the refusal: %+v", st2.Refusal)
	}
}

func TestIngestErrors(t *testing.T) {
	f := newFixture(t, httpapi.Options{})
	t.Run("no token", func(t *testing.T) {
		r := f.do(t, http.MethodPost, "/api/v1/ingest", "", batchJSON(t, validBatch()))
		wantError(t, r, api.CodeUnauthorized, "")
		if r.header.Get("WWW-Authenticate") == "" {
			t.Fatal("401 without WWW-Authenticate")
		}
	})
	t.Run("admin token is no agent token", func(t *testing.T) {
		wantError(t, f.do(t, http.MethodPost, "/api/v1/ingest", enginetest.AdminToken, batchJSON(t, validBatch())), api.CodeUnauthorized, "")
	})
	t.Run("malformed", func(t *testing.T) {
		wantError(t, f.do(t, http.MethodPost, "/api/v1/ingest", nasToken, strings.NewReader(`{"version":`)), api.CodeInvalidBatch, "")
	})
	t.Run("invalid field", func(t *testing.T) {
		b := validBatch()
		b.Heartbeat.IntervalSec = 0
		wantError(t, f.do(t, http.MethodPost, "/api/v1/ingest", nasToken, batchJSON(t, b)), api.CodeInvalidBatch, "heartbeat.interval_sec")
	})
	t.Run("unsupported version", func(t *testing.T) {
		b := validBatch()
		b.Version = protocol.Version + 1
		wantError(t, f.do(t, http.MethodPost, "/api/v1/ingest", nasToken, batchJSON(t, b)), api.CodeUnsupportedVersion, "version")
	})
	t.Run("snapshots on heartbeat", func(t *testing.T) {
		wantError(t, f.do(t, http.MethodPost, "/api/v1/heartbeat", nasToken, batchJSON(t, validBatch())), api.CodeInvalidBatch, "")
	})
	t.Run("reserved source", func(t *testing.T) {
		b := enginetest.Batch(enginetest.T0, []protocol.Snapshot{enginetest.Snap("zeroaggro/dms/pi-02")}, nil)
		wantError(t, f.do(t, http.MethodPost, "/api/v1/ingest", nasToken, batchJSON(t, b)), api.CodeReservedSource, "zeroaggro/dms/pi-02")
	})
	t.Run("too large by Content-Length", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/ingest", strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+nasToken)
		req.ContentLength = protocol.MaxBatchBytes + 1
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		wantError(t, response{rec.Code, rec.Header(), rec.Body.Bytes()}, api.CodeBatchTooLarge, "")
	})
	t.Run("too large streamed", func(t *testing.T) {
		body := io.MultiReader(strings.NewReader(" "), io.LimitReader(spaces{}, protocol.MaxBatchBytes+16))
		req := httptest.NewRequest(http.MethodPost, "/api/v1/ingest", body)
		req.Header.Set("Authorization", "Bearer "+nasToken)
		req.ContentLength = -1
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		wantError(t, response{rec.Code, rec.Header(), rec.Body.Bytes()}, api.CodeBatchTooLarge, "")
	})
	t.Run("forbidden source", func(t *testing.T) {
		if r := f.do(t, http.MethodPost, "/api/v1/ingest", nasToken, batchJSON(t, validBatch())); r.status != 200 {
			t.Fatalf("setup: %d %s", r.status, r.body)
		}
		r := f.do(t, http.MethodPost, "/api/v1/ingest", enginetest.AgentToken("pi-02"), batchJSON(t, validBatch()))
		wantError(t, r, api.CodeForbiddenSource, "nas/disk")
	})
}

// spaces is an endless reader of JSON whitespace.
type spaces struct{}

func (spaces) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	return len(p), nil
}

func TestIngestStoreFailureIsUnavailable(t *testing.T) {
	f := newFixture(t, httpapi.Options{})
	f.h.Store.Close()
	r := f.do(t, http.MethodPost, "/api/v1/ingest", nasToken, batchJSON(t, validBatch()))
	wantError(t, r, api.CodeUnavailable, "")
	if r.header.Get("Retry-After") != "5" {
		t.Fatalf("Retry-After = %q", r.header.Get("Retry-After"))
	}
	r = f.do(t, http.MethodGet, "/api/v1/projects/home/issues", enginetest.AdminToken, nil)
	wantError(t, r, api.CodeUnavailable, "")
}

// failingReader returns err once its prefix is read, like a body whose
// connection timed out mid-read.
type failingReader struct {
	prefix io.Reader
	err    error
}

func (f failingReader) Read(p []byte) (int, error) {
	if n, err := f.prefix.Read(p); err != io.EOF {
		return n, err
	}
	return 0, f.err
}

func TestIngestBodyReadErrorIsUnavailable(t *testing.T) {
	f := newFixture(t, httpapi.Options{})
	body := failingReader{prefix: strings.NewReader(`{"version":1,`), err: errors.New("i/o timeout")}
	r := f.do(t, http.MethodPost, "/api/v1/ingest", nasToken, body)
	// Not 400: ADR 0002 has agents drop a batch on 400 but retry on 503.
	wantError(t, r, api.CodeUnavailable, "")
	if r.header.Get("Retry-After") != "5" {
		t.Fatalf("Retry-After = %q", r.header.Get("Retry-After"))
	}
}

func TestCancelledReadIsNotLoggedAsError(t *testing.T) {
	var logs bytes.Buffer
	f := newFixture(t, httpapi.Options{Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	read := func(ctx context.Context) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/home/issues", nil).WithContext(ctx)
		req.Header.Set("Authorization", "Bearer "+enginetest.AdminToken)
		f.handler.ServeHTTP(httptest.NewRecorder(), req)
	}
	gone, cancel := context.WithCancel(context.Background())
	cancel() // the client disconnected
	read(gone)
	if strings.Contains(logs.String(), "level=ERROR") {
		t.Fatalf("a client disconnect was logged as an error:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), "read cancelled") {
		t.Fatalf("the cancelled read did not fail as expected:\n%s", logs.String())
	}
	// A real failure still is an error.
	f.h.Store.Close()
	read(context.Background())
	if !strings.Contains(logs.String(), "level=ERROR") {
		t.Fatalf("a store failure was not logged as an error:\n%s", logs.String())
	}
}

func TestRoutingErrors(t *testing.T) {
	f := newFixture(t, httpapi.Options{})
	admin := enginetest.AdminToken
	cases := []struct {
		method, path, token string
		code                api.ErrorCode
		allow               string
	}{
		{http.MethodGet, "/api/v1/nope", admin, api.CodeNotFound, ""},
		{http.MethodGet, "/api/v1/projects/", admin, api.CodeNotFound, ""},
		{http.MethodGet, "/api/v1/projects/home/issues/extra", admin, api.CodeNotFound, ""},
		{http.MethodGet, "/api/v1/projects/other/issues", admin, api.CodeNotFound, ""},
		{http.MethodGet, "/api/v1/projects/other/nodes", admin, api.CodeNotFound, ""},
		{http.MethodGet, "/api/v1/projects/other/sources", admin, api.CodeNotFound, ""},
		{http.MethodGet, "/api/v1/projects/other/sinks", admin, api.CodeNotFound, ""},
		{http.MethodGet, "/api/v1/projects/home/nodes/ghost/metrics", admin, api.CodeNotFound, ""},
		{http.MethodGet, "/api/v1/projects/home/nodes/nas-01%2Fx/metrics", admin, api.CodeNotFound, ""},
		{http.MethodGet, "/api/v1/ingest", nasToken, api.CodeMethodNotAllowed, "POST"},
		{http.MethodPut, "/api/v1/heartbeat", nasToken, api.CodeMethodNotAllowed, "POST"},
		{http.MethodPost, "/api/v1/projects", admin, api.CodeMethodNotAllowed, "GET, HEAD"},
		{http.MethodDelete, "/api/v1/projects/home/issues", admin, api.CodeMethodNotAllowed, "GET, HEAD"},
		{http.MethodPost, "/api/v1/homepage", admin, api.CodeMethodNotAllowed, "GET, HEAD"},
		{http.MethodPost, "/", "", api.CodeMethodNotAllowed, "GET, HEAD"},
		{http.MethodGet, "/api/v1/projects/home/issues?limit=501", admin, api.CodeInvalidQuery, ""},
		{http.MethodGet, "/api/v1/projects/home/nodes/nas-01/metrics?range=2h", admin, api.CodeInvalidQuery, ""},
		{http.MethodGet, "/api/v1/projects/home/nodes/nas-01/metrics?range=7d", admin, api.CodeInvalidQuery, ""},
		{http.MethodGet, "/api/v1/homepage?limit=21", admin, api.CodeInvalidQuery, ""},
		{http.MethodGet, "/api/v1/projects/home/nodes/ghost/metrics?from=2026-12-11T09:00:00Z&to=2026-12-11T10:00:00Z", admin, api.CodeNotFound, ""},
	}
	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			r := f.do(t, tc.method, tc.path, tc.token, nil)
			field := ""
			if tc.code == api.CodeInvalidQuery {
				field = "limit"
				if strings.Contains(tc.path, "range=") {
					field = "range"
				}
			}
			wantError(t, r, tc.code, field)
			if got := r.header.Get("Allow"); got != tc.allow {
				t.Fatalf("Allow = %q, want %q", got, tc.allow)
			}
		})
	}
}

func TestMetricsWindow(t *testing.T) {
	f := newFixture(t, httpapi.Options{})
	if r := f.do(t, http.MethodPost, "/api/v1/ingest", nasToken, batchJSON(t, validBatch())); r.status != 200 {
		t.Fatalf("ingest: %d %s", r.status, r.body)
	}
	now := f.h.Clock.Advance(30 * time.Second) // the sample is from T0; a window excludes its end
	ts := func(d time.Duration) string { return now.Add(d).UTC().Format(time.RFC3339) }
	get := func(query string) response {
		t.Helper()
		return f.do(t, http.MethodGet, "/api/v1/projects/home/nodes/nas-01/metrics?"+query, enginetest.AdminToken, nil)
	}
	for _, c := range []struct {
		query   string
		rng     api.Range
		step    int
		buckets int
	}{
		{"range=6h", api.Range6h, 180, 120},
		{"range=6h&min_tier=5m", api.Range6h, 300, 72},
		{"from=" + ts(-time.Hour) + "&to=" + ts(time.Hour), "", 30, 120},          // up to now
		{"from=" + ts(-time.Hour) + "&to=" + ts(0) + "&min_tier=5m", "", 300, 13}, // widened to whole buckets
		{"from=" + ts(-48*time.Hour) + "&to=" + ts(0), "", 240, 721},
	} {
		r := get(c.query)
		var m api.MetricsResponse
		if err := json.Unmarshal(r.body, &m); err != nil || r.status != http.StatusOK {
			t.Errorf("%s: %d %s", c.query, r.status, r.body)
			continue
		}
		if m.Resolution != api.ResolutionRaw || m.Range != c.rng || m.StepSec != c.step || m.BucketSec != c.step ||
			len(m.Series) != 1 || len(m.Series[0].Values) != c.buckets {
			t.Errorf("%s: %s", c.query, r.body)
		}
	}
	for _, c := range []struct{ query, field string }{
		{"from=" + ts(-48*time.Hour-time.Second) + "&to=" + ts(0), "from"}, // longer than the raw samples
		{"from=" + ts(0) + "&to=" + ts(-time.Hour), "to"},
		{"from=" + ts(time.Hour) + "&to=" + ts(2*time.Hour), "from"},
		{"from=" + ts(-time.Hour), "to"},
		{"from=x&to=" + ts(0), "from"},
		{"range=1h&from=" + ts(-time.Hour) + "&to=" + ts(0), "range"},
		{"range=1h&min_tier=raw", "min_tier"},
	} {
		wantError(t, get(c.query), api.CodeInvalidQuery, c.field)
	}
}

func TestReadAPIAuth(t *testing.T) {
	f := newFixture(t, httpapi.Options{})
	paths := []string{
		"/api/v1/projects", "/api/v1/projects/home/issues", "/api/v1/projects/home/nodes",
		"/api/v1/projects/home/nodes/nas-01/metrics", "/api/v1/projects/home/sources", "/api/v1/projects/home/sinks",
	}
	for _, p := range paths {
		for _, tok := range []string{"", "wrong-token-0123456789", enginetest.HomepageToken, nasToken} {
			wantError(t, f.do(t, http.MethodGet, p, tok, nil), api.CodeUnauthorized, "")
		}
		if r := f.do(t, http.MethodGet, p, enginetest.AdminToken, nil); r.status != http.StatusOK {
			t.Fatalf("%s with admin token: %d %s", p, r.status, r.body)
		}
	}
	for _, tok := range []string{enginetest.HomepageToken, enginetest.AdminToken} {
		if r := f.do(t, http.MethodGet, "/api/v1/homepage", tok, nil); r.status != http.StatusOK {
			t.Fatalf("homepage: %d %s", r.status, r.body)
		}
	}
	wantError(t, f.do(t, http.MethodGet, "/api/v1/homepage", "", nil), api.CodeUnauthorized, "")
	wantError(t, f.do(t, http.MethodGet, "/api/v1/homepage", nasToken, nil), api.CodeUnauthorized, "")
	// lowercase scheme is accepted (RFC 9110)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil)
	req.Header.Set("Authorization", "bearer "+enginetest.AdminToken)
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("lowercase bearer: %d", rec.Code)
	}
}

func TestReadAPIShapes(t *testing.T) {
	f := newFixture(t, httpapi.Options{})
	if r := f.do(t, http.MethodPost, "/api/v1/ingest", nasToken, batchJSON(t, validBatch())); r.status != 200 {
		t.Fatalf("ingest: %d %s", r.status, r.body)
	}
	admin := enginetest.AdminToken
	get := func(path, token string) []byte {
		t.Helper()
		r := f.do(t, http.MethodGet, path, token, nil)
		if r.status != http.StatusOK || r.header.Get("Content-Type") != "application/json" {
			t.Fatalf("%s: %d %s", path, r.status, r.body)
		}
		return r.body
	}

	if got := strings.TrimSpace(string(get("/api/v1/projects", admin))); got != `{"projects":[{"id":"home","name":"Home","role":"owner"}]}` {
		t.Fatalf("projects = %s", got)
	}

	var issues struct{ Issues []map[string]any }
	raw := get("/api/v1/projects/home/issues", admin)
	if err := json.Unmarshal(raw, &issues); err != nil || len(issues.Issues) != 1 {
		t.Fatalf("issues = %s", raw)
	}
	is := issues.Issues[0]
	for _, k := range []string{"id", "project_id", "source_id", "stable_key", "severity", "title", "detail", "url",
		"route_tags", "status", "first_seen_at", "last_seen_at", "resolved_at"} {
		if _, ok := is[k]; !ok {
			t.Fatalf("issue lacks %q: %s", k, raw)
		}
	}
	if is["id"] != "home:nas/disk:var" || is["status"] != "open" || is["resolved_at"] != nil || is["first_seen_at"] != "2026-12-11T10:00:00Z" {
		t.Fatalf("issue = %v", is)
	}

	var nodes struct{ Nodes []map[string]any }
	raw = get("/api/v1/projects/home/nodes", admin)
	if err := json.Unmarshal(raw, &nodes); err != nil || len(nodes.Nodes) != 2 {
		t.Fatalf("nodes = %s", raw)
	}
	nas, pi := nodes.Nodes[0], nodes.Nodes[1]
	if nas["id"] != "nas-01" || nas["status"] != "ok" || nas["worst_severity"] != "critical" || nas["open_issues"] != float64(1) {
		t.Fatalf("nas = %v", nas)
	}
	if pi["status"] != "never_seen" || pi["last_seen_at"] != nil || pi["interval_sec"] != nil || pi["worst_severity"] != nil {
		t.Fatalf("pi = %v", pi)
	}

	var metrics struct {
		NodeID  string `json:"node_id"`
		Range   string `json:"range"`
		StepSec int    `json:"step_sec"`
		Series  []struct {
			SourceID string     `json:"source_id"`
			Unit     string     `json:"unit"`
			Values   []*float64 `json:"values"`
		} `json:"series"`
	}
	raw = get("/api/v1/projects/home/nodes/nas-01/metrics?range=6h", admin)
	if err := json.Unmarshal(raw, &metrics); err != nil || metrics.NodeID != "nas-01" || metrics.Range != "6h" || metrics.StepSec != 180 ||
		len(metrics.Series) != 1 || len(metrics.Series[0].Values) != api.MetricBuckets || metrics.Series[0].Unit != "percent" {
		t.Fatalf("metrics = %s", raw)
	}

	var sources struct{ Sources []api.Source }
	raw = get("/api/v1/projects/home/sources", admin)
	if err := json.Unmarshal(raw, &sources); err != nil || len(sources.Sources) != 2 ||
		sources.Sources[0].ID != "nas/disk" || sources.Sources[1].ID != "zeroaggro/dms/nas-01" || !sources.Sources[1].ReceiverOwned {
		t.Fatalf("sources = %s", raw)
	}

	// A bare array like the cloud's; the default chat is the fallback.
	raw = get("/api/v1/projects/home/sinks", admin)
	if want := `[{"id":"telegram:-100","type":"telegram","name":"","route_tags":[],"fallback":true,"min_severity":"info","status":{}},` +
		`{"id":"telegram:-200","type":"telegram","name":"","route_tags":["ops"],"min_severity":"info","status":{}}]`; string(bytes.TrimSpace(raw)) != want {
		t.Fatalf("sinks = %s\nwant    %s", raw, want)
	}

	raw = get("/api/v1/homepage?limit=1", enginetest.HomepageToken)
	if !slices.Equal(keys(t, raw), []string{"critical", "generated_at", "info", "open", "status", "top", "warn"}) {
		t.Fatalf("homepage = %s", raw)
	}
	var hp api.Homepage
	if err := json.Unmarshal(raw, &hp); err != nil || hp.Status != api.HomepageAggro || hp.Critical != 1 || len(hp.Top) != 1 {
		t.Fatalf("homepage = %s", raw)
	}
}

func TestHealthzNeedsNoAuth(t *testing.T) {
	f := newFixture(t, httpapi.Options{})
	r := f.do(t, http.MethodGet, "/healthz", "", nil)
	if r.status != http.StatusOK || strings.TrimSpace(string(r.body)) != `{"status":"ok"}` {
		t.Fatalf("healthz: %d %s", r.status, r.body)
	}
}

func TestPlaceholderPage(t *testing.T) {
	f := newFixture(t, httpapi.Options{})
	for _, p := range []string{"/", "/nodes/nas-01"} {
		r := f.do(t, http.MethodGet, p, "", nil)
		if r.status != http.StatusOK || !strings.HasPrefix(r.header.Get("Content-Type"), "text/html") ||
			!strings.Contains(string(r.body), "ZeroAggro relay") {
			t.Fatalf("%s: %d %s", p, r.status, r.body)
		}
		if strings.Contains(string(r.body), "http://") || strings.Contains(string(r.body), "https://") {
			t.Fatal("placeholder references an external URL")
		}
		if r.header.Get("Content-Security-Policy") == "" {
			t.Fatal("no CSP on the page")
		}
		if cc := r.header.Get("Cache-Control"); cc != "no-cache" {
			t.Fatalf("%s: Cache-Control %q", p, cc)
		}
	}
}

func TestSPAWithHistoryFallback(t *testing.T) {
	ui := fstest.MapFS{
		"index.html":             {Data: []byte("<!doctype html><title>SPA</title><script>theme()</script>")},
		"assets/app-Bq3xZ1_9.js": {Data: []byte("console.log(1)")},
		"icon.svg":               {Data: []byte("<svg/>")},
	}
	f := newFixture(t, httpapi.Options{UI: ui})
	const immutable = "public, max-age=31536000, immutable"
	cases := []struct {
		path, want, cache string
		status            int
	}{
		{"/", "<title>SPA</title>", "no-cache", 200},
		{"/index.html", "<title>SPA</title>", "no-cache", 200},
		{"/nodes/nas-01", "<title>SPA</title>", "no-cache", 200},
		{"/assets/app-Bq3xZ1_9.js", "console.log(1)", immutable, 200},
		{"/icon.svg", "<svg/>", "no-cache", 200},
		{"/assets/missing.js", "", "no-cache", 404},
	}
	for _, tc := range cases {
		r := f.do(t, http.MethodGet, tc.path, "", nil)
		if r.status != tc.status || !strings.Contains(string(r.body), tc.want) {
			t.Fatalf("%s: %d %s", tc.path, r.status, r.body)
		}
		if cc := r.header.Get("Cache-Control"); cc != tc.cache {
			t.Fatalf("%s: Cache-Control %q, want %q", tc.path, cc, tc.cache)
		}
	}
	// Other methods get the 405 envelope.
	r := f.do(t, http.MethodPost, "/", "", nil)
	if r.header.Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST /: Allow %q", r.header.Get("Allow"))
	}
	wantError(t, r, api.CodeMethodNotAllowed, "")
	// The inline script is allowed by its hash, and only it.
	sum := sha256.Sum256([]byte("theme()"))
	csp := f.do(t, http.MethodGet, "/", "", nil).header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'self' 'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"';") {
		t.Fatalf("CSP = %q", csp)
	}
	// /api paths never fall back to the SPA.
	wantError(t, f.do(t, http.MethodGet, "/api/v2/anything", "", nil), api.CodeNotFound, "")
}

func TestReadyzAnswersTheStoreState(t *testing.T) {
	tg := enginetest.NewTelegram(t)
	h := enginetest.NewHarness(t, enginetest.DefaultConfig(t, tg), enginetest.NewClock(enginetest.T0), tg)
	for _, c := range []struct {
		ready  func(context.Context) error
		status int
		body   string
	}{
		{h.Store.Ready, http.StatusOK, `{"status":"ok"}`},
		{nil, http.StatusServiceUnavailable, `{"status":"unavailable"}`},
	} {
		f := &fixture{h: h, handler: httpapi.New(h.Engine, h.Config, httpapi.Options{Now: h.Clock.Now, Logger: enginetest.Discard, Ready: c.ready})}
		r := f.do(t, http.MethodGet, "/readyz", "", nil)
		if r.status != c.status || strings.TrimSpace(string(r.body)) != c.body || r.header.Get("Cache-Control") != "no-store" {
			t.Errorf("readyz: %d %s %v, want %d %s", r.status, r.body, r.header, c.status, c.body)
		}
	}
}
