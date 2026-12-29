package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/agent/config"
	"github.com/zeroaggro/zeroaggro/internal/selfupdate"
	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/buildinfo"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// receiver accepts every batch and keeps the heartbeats' update status.
type receiver struct {
	srv *httptest.Server
	mu  sync.Mutex
	got []protocol.Batch
	// logs, when set, is the running agent's log; a waitFor timeout
	// prints it with every goroutine's stack, to show where the agent waits.
	logs *lockedBuffer
}

func newReceiver(t *testing.T) *receiver {
	rc := &receiver{}
	rc.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := protocol.DecodeBatch(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		rc.mu.Lock()
		rc.got = append(rc.got, b)
		rc.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(rc.srv.Close)
	return rc
}

// waitFor polls the received batches until ok accepts one.
func (rc *receiver) waitFor(t *testing.T, what string, ok func(protocol.Batch) bool) protocol.Batch {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		rc.mu.Lock()
		for _, b := range rc.got {
			if ok(b) {
				rc.mu.Unlock()
				return b
			}
		}
		rc.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
	}
	log := "(none)"
	if rc.logs != nil {
		log = rc.logs.String()
	}
	t.Fatalf("timed out waiting for %s; agent log:\n%s\ngoroutines:\n%s", what, log, allStacks())
	return protocol.Batch{}
}

// startAgent runs the agent until the returned stop is called; stop
// returns its exit code (also when called again).
func startAgent(t *testing.T, args ...string) (stop func() int, logs *lockedBuffer) {
	t.Helper()
	logs = &lockedBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	code := make(chan int, 1)
	go func() {
		code <- runAgent(ctx, args, &bytes.Buffer{}, logs, slog.New(slog.NewTextHandler(logs, nil)))
	}()
	var once sync.Once
	exit := -1
	return func() int {
		once.Do(func() {
			cancel()
			select {
			case exit = <-code:
			case <-time.After(15 * time.Second):
				t.Errorf("the agent did not stop:\n%s\ngoroutines:\n%s", logs, allStacks())
			}
		})
		return exit
	}, logs
}

// The running agent reports its update status in every heartbeat and
// ingest batch, adds the updater's collector on <host>/update, and an
// accepted request commits a verifying update.
func TestAgentWiresTheUpdater(t *testing.T) {
	old := buildinfo.Version
	buildinfo.Version = "v1.1.0"
	t.Cleanup(func() { buildinfo.Version = old })

	rc := newReceiver(t)
	state := filepath.Join(fastDir(t), "state")
	cfg := filepath.Join(t.TempDir(), "agent.yaml")
	yaml := "primary_url: " + rc.srv.URL + "\nprimary_token: tok\nhostname: unit-host\nheartbeat_interval: 1s\ncollect_interval: 1s\n" +
		"cpu: {enabled: false}\nmemory: {enabled: false}\ndisk: {enabled: false}\n" +
		"update:\n  mode: notify\n  state_dir: '" + state + "'\n"
	if err := os.WriteFile(cfg, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}

	// First start: the updater creates its private state directory, the
	// status rides along (this test binary trusts no release key).
	stop, logs := startAgent(t, "-config", cfg)
	defer stop()
	rc.logs = logs
	rc.waitFor(t, "a heartbeat with an update status", func(b protocol.Batch) bool {
		u := b.Heartbeat.Update
		return u != nil && u.Mode == protocol.UpdateModeNotify && u.State == protocol.UpdateStateError && u.LastError == "no_trusted_keys"
	})
	rc.waitFor(t, "a snapshot of unit-host/update", func(b protocol.Batch) bool {
		for _, s := range b.Snapshots {
			if s.SourceID == "unit-host/update" {
				return b.Heartbeat.Update != nil
			}
		}
		return false
	})
	if code := stop(); code != 0 {
		t.Fatalf("exit %d: %s", code, logs)
	}

	// An update to this version is pending (it was just swapped in).
	now := time.Now().UTC()
	pending, _ := json.Marshal(map[string]any{
		"schema_version": 1, "from": "v1.0.0", "to": "v1.1.0",
		"started_at": now, "deadline": now.Add(10 * time.Minute), "attempts": 0,
	})
	pendingPath := filepath.Join(state, "pending.json")
	if err := os.WriteFile(pendingPath, pending, 0o600); err != nil {
		t.Fatal(err)
	}
	rc.mu.Lock()
	rc.got = nil
	rc.mu.Unlock()

	stop, logs = startAgent(t, "-config", cfg)
	defer stop()
	rc.logs = logs
	rc.waitFor(t, "a verifying heartbeat", func(b protocol.Batch) bool {
		return b.Heartbeat.Update != nil && b.Heartbeat.Update.State == protocol.UpdateStateVerifying
	})
	// The first accepted request commits it: pending.json goes away and
	// later heartbeats are no longer verifying.
	rc.waitFor(t, "a heartbeat after the commit", func(b protocol.Batch) bool {
		_, err := os.Stat(pendingPath)
		return errors.Is(err, os.ErrNotExist) && b.Heartbeat.Update != nil && b.Heartbeat.Update.State != protocol.UpdateStateVerifying
	})
	if code := stop(); code != 0 {
		t.Fatalf("exit %d: %s", code, logs)
	}
	if !strings.Contains(logs.String(), "update committed") {
		t.Errorf("log has no commit:\n%s", logs)
	}
}

// fastDir is a private temporary directory, on tmpfs where Linux has one.
// The updater fsyncs its state files, and on CI's shared, busy disk one
// fsync in Preflight stalled for over 30 s (#142), so the agent sent
// nothing until the test timed out.
func fastDir(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "linux" {
		if d, err := os.MkdirTemp("/dev/shm", "zeroaggro-agent-test-"); err == nil {
			t.Cleanup(func() { _ = os.RemoveAll(d) })
			return d
		}
	}
	return t.TempDir()
}

// -update-selftest checks the config and the update state read-only and
// never contacts anything; a corrupt state file fails it.
func TestUpdateSelfTest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("-update-selftest contacted the receiver: %s", r.URL.Path)
	}))
	defer srv.Close()
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	cfg := filepath.Join(dir, "agent.yaml")
	yaml := "primary_url: " + srv.URL + "\nprimary_token: tok\nhostname: unit-host\nupdate:\n  state_dir: '" + state + "'\n"
	if err := os.WriteFile(cfg, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	selftest := func() (int, string) {
		var errOut bytes.Buffer
		code := run([]string{"-update-selftest", "-config", cfg}, &bytes.Buffer{}, &errOut)
		return code, errOut.String()
	}
	if code, out := selftest(); code != 0 {
		t.Fatalf("no state dir: exit %d: %s", code, out)
	}
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "state.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out := selftest(); code != 1 || !strings.Contains(out, "update self-test failed") {
		t.Fatalf("corrupt state: exit %d: %s", code, out)
	}
	var errOut bytes.Buffer
	if code := run([]string{"-update-selftest", "-config", filepath.Join(dir, "missing.yaml")}, &bytes.Buffer{}, &errOut); code != 1 {
		t.Fatalf("missing config: exit %d", code)
	}
}

// -update-guard always exits 0, also with a broken config, and does nothing
// without pending.json.
func TestUpdateGuardAlwaysExitsZero(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "agent.yaml")
	yaml := "primary_url: http://127.0.0.1:1\nprimary_token: tok\nhostname: unit-host\nupdate:\n  state_dir: '" + filepath.Join(dir, "state") + "'\n"
	if err := os.WriteFile(cfg, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"-update-guard", "-config", cfg},
		{"-update-guard", "-config", filepath.Join(dir, "missing.yaml")},
	} {
		var errOut bytes.Buffer
		if code := run(args, &bytes.Buffer{}, &errOut); code != 0 {
			t.Errorf("%v: exit %d: %s", args, code, errOut.String())
		}
	}
}

// acceptedTransport reports exactly the requests a receiver accepted.
func TestAcceptedTransport(t *testing.T) {
	calls := 0
	for _, tc := range []struct {
		err  error
		want int
	}{{nil, 1}, {errors.New("refused"), 1}, {nil, 2}} {
		tr := acceptedTransport{Transport: postFunc(func() error { return tc.err }), accepted: func() { calls++ }}
		if err := tr.Post(context.Background(), "u", "t", nil); err != tc.err {
			t.Fatalf("err = %v", err)
		}
		if calls != tc.want {
			t.Fatalf("accepted %d times, want %d", calls, tc.want)
		}
	}
}

type postFunc func() error

func (f postFunc) Post(context.Context, string, string, []byte) error { return f() }

// replaceStartUpdater swaps startUpdater for the test.
func replaceStartUpdater(t *testing.T, f func(context.Context, *slog.Logger, *config.Config, string) (updater, bool)) {
	t.Helper()
	old := startUpdater
	startUpdater = f
	t.Cleanup(func() { startUpdater = old })
}

// notifyConfig writes a config with a notify-mode updater reporting to rc.
func notifyConfig(t *testing.T, rc *receiver) string {
	t.Helper()
	dir := t.TempDir()
	cfg := filepath.Join(dir, "agent.yaml")
	yaml := "primary_url: " + rc.srv.URL + "\nprimary_token: tok\nhostname: unit-host\nheartbeat_interval: 1s\ncollect_interval: 1s\n" +
		"cpu: {enabled: false}\nmemory: {enabled: false}\ndisk: {enabled: false}\n" +
		"update:\n  mode: notify\n  state_dir: '" + filepath.Join(dir, "state") + "'\n"
	if err := os.WriteFile(cfg, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// A primary that refuses the agent's protocol version (426
// upgrade_required) sends the agent to its fallback, which gets the
// critical protocol:upgrade_required issue on <host>/protocol, also when the
// self-updater could not start (ADR 0002 §8).
func TestUpgradeRequiredReachesTheFallbackWithoutAnUpdater(t *testing.T) {
	var primaryHits atomic.Int32
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryHits.Add(1)
		api.WriteUpgradeRequired(w, "protocol version 1 is no longer supported", 2)
	}))
	t.Cleanup(primary.Close)
	fb := newReceiver(t)
	cfg := filepath.Join(t.TempDir(), "agent.yaml")
	yaml := "primary_url: " + primary.URL + "\nprimary_token: tok\nfallback_url: " + fb.srv.URL + "\nfallback_token: tok2\n" +
		"hostname: unit-host\nheartbeat_interval: 1s\ncollect_interval: 1s\n" +
		"cpu: {enabled: false}\nmemory: {enabled: false}\ndisk: {enabled: false}\n"
	if err := os.WriteFile(cfg, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	replaceStartUpdater(t, func(context.Context, *slog.Logger, *config.Config, string) (updater, bool) {
		return nil, false // the updater's setup failed
	})
	stop, logs := startAgent(t, "-config", cfg)
	defer stop()
	fb.logs = logs
	fb.waitFor(t, "protocol:upgrade_required on unit-host/protocol at the fallback", func(b protocol.Batch) bool {
		for _, s := range b.Snapshots {
			if s.SourceID != "unit-host/protocol" {
				continue
			}
			for _, o := range s.Issues {
				if o.StableKey == "protocol:upgrade_required" && o.Severity == protocol.SeverityCritical {
					return true
				}
			}
		}
		return false
	})
	// The first 426 parks the primary for 15 minutes. Only requests that
	// were in flight with it (the first heartbeat and collect round) reach
	// the primary; over several more intervals it gets nothing.
	before := primaryHits.Load()
	time.Sleep(3 * time.Second)
	if code := stop(); code != 0 {
		t.Fatalf("exit %d: %s", code, logs)
	}
	if n := primaryHits.Load(); n > 2 || n != before {
		t.Errorf("primary got %d requests (%d when the issue arrived), want at most 2 and none later", n, before)
	}
	// Without an updater the agent sends no <host>/update snapshot: it
	// cannot judge the updater's earlier issues, so their standing set
	// stays.
	fb.mu.Lock()
	for _, b := range fb.got {
		for _, s := range b.Snapshots {
			if s.SourceID == "unit-host/update" {
				t.Errorf("a unit-host/update snapshot without an updater: %+v", s)
			}
		}
	}
	fb.mu.Unlock()
	if n := strings.Count(logs.String(), "level=ERROR"); n != 1 {
		t.Errorf("%d ERROR lines, want 1:\n%s", n, logs)
	}
}

// A rollback in Preflight exits with ExitRestart before anything is sent.
func TestPreflightRestartExitsBeforeSending(t *testing.T) {
	rc := newReceiver(t)
	cfg := notifyConfig(t, rc)
	replaceStartUpdater(t, func(context.Context, *slog.Logger, *config.Config, string) (updater, bool) {
		return nil, true
	})
	stop, logs := startAgent(t, "-config", cfg)
	if code := stop(); code != selfupdate.ExitRestart {
		t.Fatalf("exit %d, want %d:\n%s", code, selfupdate.ExitRestart, logs)
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if len(rc.got) != 0 {
		t.Fatalf("sent %d batches before exiting for the restart", len(rc.got))
	}
}

// restartingUpdater is the real updater, except that Run asks for a restart
// once a receiver accepted a request, and takes a while to return after
// that (like an updater finishing a swap).
type restartingUpdater struct {
	updater
	accepted chan struct{}
	once     *sync.Once
	returned *atomic.Bool
}

func (u restartingUpdater) ReportHealthy() {
	u.updater.ReportHealthy()
	u.once.Do(func() { close(u.accepted) })
}

func (u restartingUpdater) Run(ctx context.Context, requestRestart func()) {
	select {
	case <-u.accepted:
		requestRestart()
	case <-ctx.Done():
		return
	}
	<-ctx.Done()
	time.Sleep(100 * time.Millisecond)
	u.returned.Store(true)
}

// A restart request from Run stops the agent, waits for the updater to
// return and exits with ExitRestart on its own (no stop from outside).
func TestRunRestartExitsAfterTheUpdaterReturned(t *testing.T) {
	rc := newReceiver(t)
	cfg := notifyConfig(t, rc)
	returned := &atomic.Bool{}
	replaceStartUpdater(t, func(ctx context.Context, log *slog.Logger, c *config.Config, path string) (updater, bool) {
		u, restart := newUpdater(ctx, log, c, path)
		if u == nil || restart {
			t.Errorf("newUpdater = %v, %v", u, restart)
			return u, restart
		}
		return restartingUpdater{updater: u, accepted: make(chan struct{}), once: &sync.Once{}, returned: returned}, false
	})
	logs := &lockedBuffer{}
	code := make(chan int, 1)
	go func() {
		code <- runAgent(context.Background(), []string{"-config", cfg}, &bytes.Buffer{}, logs, slog.New(slog.NewTextHandler(logs, nil)))
	}()
	select {
	case c := <-code:
		if c != selfupdate.ExitRestart {
			t.Fatalf("exit %d, want %d:\n%s", c, selfupdate.ExitRestart, logs)
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("the agent did not exit for the restart:\n%s\ngoroutines:\n%s", logs, allStacks())
	}
	if !returned.Load() {
		t.Fatal("the agent exited before the updater returned")
	}
	if !strings.Contains(logs.String(), "exiting for a restart") {
		t.Errorf("log has no restart:\n%s", logs)
	}
}

// A flag error writes the usage text in one Write: under the Windows
// service every Write is one event log entry.
func TestFlagErrorWritesOnce(t *testing.T) {
	w := &countingWriter{}
	if code := run([]string{"-no-such-flag"}, &bytes.Buffer{}, w); code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
	if w.writes != 1 || !strings.Contains(w.b.String(), "-no-such-flag") || !strings.Contains(w.b.String(), "-config") {
		t.Fatalf("%d writes:\n%s", w.writes, w.b.String())
	}
}

type countingWriter struct {
	b      bytes.Buffer
	writes int
}

func (w *countingWriter) Write(p []byte) (int, error) {
	w.writes++
	return w.b.Write(p)
}

// allStacks is every goroutine's stack, to show where a hung agent waits.
func allStacks() string {
	buf := make([]byte, 1<<20)
	return string(buf[:runtime.Stack(buf, true)])
}
