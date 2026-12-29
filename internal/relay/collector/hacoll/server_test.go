package hacoll_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
	"github.com/zeroaggro/zeroaggro/internal/relay/collector/collectortest"
	"github.com/zeroaggro/zeroaggro/internal/relay/collector/hacoll"
	"github.com/zeroaggro/zeroaggro/internal/relay/haclient/haclienttest"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

const testToken = haclienttest.Token

// now is the test clock.
var now = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

// fakeHA wraps haclienttest.Server with the fields these tests script:
// set changes them and hands a copy to the server. It answers commands
// from results (by command type) or errors (an error code), and records
// the command types it received.
type fakeHA struct {
	t   *testing.T
	srv *haclienttest.Server
	ca  *collectortest.CA

	mu      sync.Mutex
	results map[string]any
	errors  map[string]string
	// upgradeStatus answers the upgrade with this HTTP status instead.
	upgradeStatus int
	// stall upgrades and then never sends anything.
	stall bool
	// echoToken makes auth_invalid's message echo the received token.
	echoToken bool
	// reply overrides the reply to a command (raw JSON; "%d" is the id).
	reply map[string]string
	// drop closes the TCP connection instead of answering this command.
	drop string
}

// newFakeHA starts a fake over TLS (with a test CA) or plain HTTP.
func newFakeHA(t *testing.T, useTLS bool) *fakeHA {
	t.Helper()
	f := &fakeHA{t: t, results: map[string]any{}, errors: map[string]string{}, reply: map[string]string{}}
	f.srv = haclienttest.New(t, useTLS)
	f.ca = f.srv.CA
	// A running Home Assistant (tests override "get_config").
	f.results["get_config"] = map[string]any{"state": "RUNNING", "version": "2026.12.0", "components": []any{}}
	f.set(func(*fakeHA) {})
	return f
}

func (f *fakeHA) set(fn func(f *fakeHA)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
	f.srv.Update(func(b *haclienttest.Behavior) {
		b.Results = maps.Clone(f.results)
		b.Errors = maps.Clone(f.errors)
		b.Reply = maps.Clone(f.reply)
		b.UpgradeStatus, b.Stall, b.EchoToken, b.Drop = f.upgradeStatus, f.stall, f.echoToken, f.drop
	})
}

func (f *fakeHA) got() []string { return f.srv.Types() }

// url returns the fake's base URL.
func (f *fakeHA) url() string { return f.srv.URL() }

// config returns a minimal config for the fake (CA pinned over TLS).
func (f *fakeHA) config() hacoll.Config {
	c := f.srv.Config()
	return hacoll.Config{URL: c.URL, AllowInsecureHTTP: c.AllowInsecureHTTP, CAFile: c.CAFile}
}

// logBuf captures slog output.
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

// newCollector compiles cfg with token and returns a collector logging to
// the returned buffer.
func newCollector(t *testing.T, cfg hacoll.Config, token string) (*hacoll.Collector, *logBuf) {
	t.Helper()
	s, err := cfg.Compile(collectortest.Secret(token))
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	logs := &logBuf{}
	return hacoll.New(s, []string{"home"}, slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))), logs
}

// collect runs one Collect with a 5 s budget.
func collect(t *testing.T, c *hacoll.Collector, at time.Time, prev collector.State) (collector.Result, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := c.Collect(ctx, at, prev)
	if err == nil {
		issues := res.Issues
		if issues == nil {
			issues = []protocol.Observation{}
		}
		if verr := (protocol.Snapshot{SourceID: collector.SourceID("home"), ObservedAt: at, Issues: issues}).Validate(); verr != nil {
			t.Fatalf("snapshot invalid: %v", verr)
		}
		if len(res.State) > collector.MaxStateBytes || !json.Valid(res.State) {
			t.Fatalf("bad state: %d bytes", len(res.State))
		}
	}
	return res, err
}

// wantKind checks err's failure kind and that it leaks no token.
func wantKind(t *testing.T, err error, kind collector.FailureKind, logs *logBuf) {
	t.Helper()
	if err == nil {
		t.Fatalf("err = nil, want %s", kind)
	}
	t.Logf("err: %v", err)
	if got := collector.Classify(err); got != kind {
		t.Fatalf("kind = %s, want %s (err: %v)", got, kind, err)
	}
	for _, out := range []string{err.Error(), logs.String()} {
		if strings.Contains(out, testToken) {
			t.Fatalf("token leaked: %q", out)
		}
	}
}

// state is a get_states entry.
func state(id, st string, attrs map[string]any) map[string]any {
	if attrs == nil {
		attrs = map[string]any{}
	}
	return map[string]any{
		"entity_id": id, "state": st, "attributes": attrs,
		"last_changed": "2026-12-12T10:00:00.123456+00:00", "last_updated": "2026-12-12T10:00:00.123456+00:00",
		"context": map[string]any{"id": "01J", "parent_id": nil, "user_id": nil},
	}
}

func keys(obs []protocol.Observation) []string {
	out := make([]string, 0, len(obs))
	for _, o := range obs {
		out = append(out, string(o.StableKey))
	}
	return out
}

func secret(s string) collectortest.Secret { return collectortest.Secret(s) }
