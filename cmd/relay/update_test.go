package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/binswap"
	"github.com/zeroaggro/zeroaggro/internal/relay/config"
	"github.com/zeroaggro/zeroaggro/internal/relay/relaydb"
	"github.com/zeroaggro/zeroaggro/internal/selfupdate"
	"github.com/zeroaggro/zeroaggro/internal/updatestate"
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

// setVar replaces *p for the test.
func setVar[T any](t *testing.T, p *T, v T) {
	t.Helper()
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

// bareRelay is a relay installed as a bare binary: its config, database,
// updater state and binary (a stand-in file that the updater swaps).
type bareRelay struct {
	t                       *testing.T
	cfgPath, db, state, exe string
	addr                    string
	logs                    *lockedBuffer
}

func newBareRelay(t *testing.T) *bareRelay {
	t.Helper()
	if selfupdate.InContainer() {
		// CI runs the tests in a container, where the relay rightly has no
		// updater; the wiring is tested with an updater built as on a host.
		setVar(t, &startUpdater, buildUpdater)
	}
	dir := t.TempDir()
	r := &bareRelay{
		t: t, cfgPath: filepath.Join(dir, "relay.json"), db: filepath.Join(dir, "relay.db"),
		state: filepath.Join(dir, "update"), exe: filepath.Join(dir, "zeroaggro-relay"), logs: &lockedBuffer{},
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r.addr = ln.Addr().String()
	ln.Close()
	r.config(nil)
	r.write(r.exe, "new")
	r.write(binswap.For(r.exe).Prev, "old")
	setVar(t, &ownBinary, func() (string, error) { return r.exe, nil })
	setVar(t, &readyEvery, 20*time.Millisecond)
	return r
}

func (r *bareRelay) config(extra map[string]any) {
	r.t.Helper()
	m := map[string]any{
		"listen_addr": r.addr, "db_path": r.db, "project_id": "home", "admin_token": "admin-token-0123456789",
		// No feed traffic from a test, but the updater itself is on.
		"update_feed": map[string]any{"disabled": true}, "update": map[string]any{"mode": "notify"},
	}
	for k, v := range extra {
		m[k] = v
	}
	raw, err := json.Marshal(m)
	if err != nil {
		r.t.Fatal(err)
	}
	r.write(r.cfgPath, string(raw))
}

func (r *bareRelay) write(path, content string) {
	r.t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *bareRelay) binary() string {
	r.t.Helper()
	b, err := os.ReadFile(r.exe)
	if err != nil {
		r.t.Fatal(err)
	}
	return string(b)
}

// pending records an update from v1.0.0 to v1.1.0 that was just swapped in.
func (r *bareRelay) pending(attempts int) {
	r.t.Helper()
	if err := updatestate.MkDir(r.state); err != nil {
		r.t.Fatal(err)
	}
	now := time.Now().UTC()
	raw, _ := json.Marshal(map[string]any{
		"schema_version": 1, "from": "v1.0.0", "to": "v1.1.0",
		"started_at": now, "deadline": now.Add(10 * time.Minute), "attempts": attempts,
	})
	r.write(filepath.Join(r.state, "pending.json"), string(raw))
}

func (r *bareRelay) isPending() bool {
	_, err := os.Stat(filepath.Join(r.state, "pending.json"))
	return err == nil
}

// start runs the relay as version; stop ends it and returns its error.
func (r *bareRelay) start(version string) (stop func() error, done <-chan error) {
	r.t.Helper()
	setVar(r.t, &buildinfo.Version, version)
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- runRelay(ctx, r.cfgPath, slog.New(slog.NewTextHandler(r.logs, nil))) }()
	return func() error {
		cancel()
		return r.wait(errc)
	}, errc
}

func (r *bareRelay) wait(done <-chan error) error {
	r.t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(60 * time.Second):
		r.t.Fatalf("the relay did not stop:\n%s", r.logs)
		return nil
	}
}

func (r *bareRelay) eventually(what string, ok func() bool) {
	r.t.Helper()
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	r.t.Fatalf("timed out waiting for %s:\n%s", what, r.logs)
}

func (r *bareRelay) ready() bool {
	resp, err := http.Get("http://" + r.addr + "/readyz")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// In a container there is no updater at all, whatever the config says and
// whatever is left over in the state directory.
func TestNoUpdaterInAContainer(t *testing.T) {
	r := newBareRelay(t)
	r.config(map[string]any{"update": map[string]any{"mode": "auto"}})
	r.pending(3) // would roll back on a host
	t.Setenv(selfupdate.ContainerEnv, "1")
	setVar(t, &buildinfo.Version, "v1.1.0")
	cfg, err := config.Load(r.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	upd, err := newUpdater(t.Context(), slog.New(slog.NewTextHandler(r.logs, nil)), cfg, r.cfgPath)
	if upd != nil || err != nil {
		t.Fatalf("newUpdater = %v, %v", upd, err)
	}
	if r.binary() != "new" || !r.isPending() {
		t.Error("the updater acted in a container")
	}
	if !strings.Contains(r.logs.String(), "runs in a container") {
		t.Errorf("log: %s", r.logs)
	}
}

// The image declares itself a container, in its final stage.
func TestImageDeclaresTheContainer(t *testing.T) {
	raw, err := os.ReadFile("../../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	stages := strings.Split(string(raw), "\nFROM ")
	if want := "\nENV " + selfupdate.ContainerEnv + "=1"; !strings.Contains(stages[len(stages)-1], want) {
		t.Errorf("the final stage of public/Dockerfile lacks %q", strings.TrimSpace(want))
	}
}

// mode off touches nothing, but still finishes an update that was installed
// before it was turned off.
func TestUpdateModeOff(t *testing.T) {
	r := newBareRelay(t)
	r.config(map[string]any{"update": map[string]any{"mode": "off"}})
	stop, _ := r.start("v1.1.0")
	r.eventually("the relay", r.ready)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r.state); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("mode off created the state directory: %v", err)
	}
	r.pending(0)
	stop, _ = r.start("v1.1.0")
	r.eventually("the commit", func() bool { return !r.isPending() })
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

// A new version commits once its own /readyz kept answering.
func TestReadyRelayCommitsTheUpdate(t *testing.T) {
	r := newBareRelay(t)
	r.pending(0)
	stop, _ := r.start("v1.1.0")
	r.eventually("the commit", func() bool { return !r.isPending() })
	if err := stop(); err != nil {
		t.Fatalf("stop: %v\n%s", err, r.logs)
	}
	if !strings.Contains(r.logs.String(), "update committed") || r.binary() != "new" {
		t.Errorf("binary %q, log:\n%s", r.binary(), r.logs)
	}
}

// A version that used up its starts is rolled back before it opens, and so
// before it migrates, the database.
func TestRollbackComesBeforeTheDatabase(t *testing.T) {
	r := newBareRelay(t)
	r.pending(3)
	_, done := r.start("v1.1.0")
	if err := r.wait(done); !errors.Is(err, selfupdate.ErrRestart) {
		t.Fatalf("err = %v, want ErrRestart\n%s", err, r.logs)
	}
	if r.binary() != "old" || r.isPending() {
		t.Errorf("binary %q, pending %v", r.binary(), r.isPending())
	}
	if _, err := os.Stat(r.db); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the rolled-back version opened the database: %v", err)
	}
}

// A new version that opens the database and then fails on every start is
// rolled back, and the previous version runs on the same database.
func TestFailedBootsKeepTheDatabase(t *testing.T) {
	r := newBareRelay(t)
	stop, _ := r.start("v1.0.0")
	r.eventually("the first start", r.ready)
	if err := stop(); err != nil {
		t.Fatal(err)
	}

	r.pending(0)
	blocker, err := net.Listen("tcp", r.addr) // the boot fails after the store opened
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		_, done := r.start("v1.1.0")
		if err := r.wait(done); err == nil || errors.Is(err, selfupdate.ErrRestart) {
			t.Fatalf("start %d: %v, want the listen error", i, err)
		}
		if r.binary() != "new" || !r.isPending() {
			t.Fatalf("start %d: binary %q, pending %v", i, r.binary(), r.isPending())
		}
	}
	_, done := r.start("v1.1.0")
	if err := r.wait(done); !errors.Is(err, selfupdate.ErrRestart) || r.binary() != "old" {
		t.Fatalf("4th start: %v, binary %q", err, r.binary())
	}
	blocker.Close()

	// The previous version starts on the database, which is intact (a
	// backup checks its integrity).
	stop, _ = r.start("v1.0.0")
	r.eventually("the previous version", r.ready)
	db, err := relaydb.New(r.db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Backup(t.Context(), relaydb.BackupOptions{To: filepath.Join(t.TempDir(), "check.db")}); err != nil {
		t.Errorf("the database is damaged: %v", err)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

// fakeUpdater asks for a restart as soon as the relay is healthy and takes a
// while to return after that.
type fakeUpdater struct {
	healthy  chan struct{}
	once     sync.Once
	returned atomic.Bool
	delay    time.Duration
}

func (f *fakeUpdater) Run(ctx context.Context, requestRestart func()) {
	select {
	case <-f.healthy:
		requestRestart()
	case <-ctx.Done():
	}
	<-ctx.Done()
	time.Sleep(f.delay)
	f.returned.Store(true)
}
func (f *fakeUpdater) ReportHealthy()                         { f.once.Do(func() { close(f.healthy) }) }
func (f *fakeUpdater) Judged() bool                           { return false }
func (f *fakeUpdater) Status() protocol.UpdateStatus          { return protocol.UpdateStatus{} }
func (f *fakeUpdater) Issues() ([]protocol.Observation, bool) { return nil, true }

func TestRestartRequestStopsTheRelay(t *testing.T) {
	r := newBareRelay(t)
	f := &fakeUpdater{healthy: make(chan struct{}), delay: 300 * time.Millisecond}
	setVar(t, &startUpdater, func(context.Context, *slog.Logger, *config.Config, string) (updater, error) { return f, nil })
	forced := make(chan int, 1)
	setVar(t, &exitProcess, func(code int) { forced <- code })
	setVar(t, &restartTimeout, 50*time.Millisecond) // the updater takes longer
	_, done := r.start("v1.0.0")
	if err := r.wait(done); !errors.Is(err, selfupdate.ErrRestart) {
		t.Fatalf("err = %v\n%s", err, r.logs)
	}
	if !f.returned.Load() {
		t.Error("the relay returned before the updater did")
	}
	// A relay that does not stop in time exits by itself.
	select {
	case code := <-forced:
		if code != selfupdate.ExitRestart {
			t.Errorf("exit code %d", code)
		}
	case <-time.After(10 * time.Second):
		t.Error("no forced exit")
	}
	// The database is closed: it can be renamed on every platform.
	if err := os.Rename(r.db, r.db+".moved"); err != nil {
		t.Error(err)
	}
}

func TestWatchReady(t *testing.T) {
	var ok atomic.Bool
	var asked atomic.Int64
	ln, err := net.Listen("tcp", ":0") // a wildcard address, as "0.0.0.0:8080"
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		asked.Add(1)
		if req.URL.Path != "/readyz" || !ok.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})}
	go srv.Serve(ln)
	defer srv.Close()
	var healthy atomic.Int64
	ctx, cancel := context.WithCancel(t.Context())
	returned := make(chan struct{})
	go func() {
		watchReady(ctx, ln.Addr(), 10*time.Millisecond, func() { healthy.Add(1) })
		close(returned)
	}()
	wait := func(what string, cond func() bool) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("timed out: %s", what)
			}
		}
	}
	wait("probes", func() bool { return asked.Load() >= 5 })
	if healthy.Load() != 0 {
		t.Fatal("healthy while /readyz answers 503")
	}
	start := asked.Load()
	ok.Store(true)
	wait("healthy", func() bool { return healthy.Load() > 0 })
	if n := asked.Load() - start; n < readyStreak {
		t.Errorf("healthy after %d answers, want at least %d", n, readyStreak)
	}
	cancel()
	<-returned
}

// statusUpdater serves a fixed status and issues.
type statusUpdater struct {
	fakeUpdater
	st     protocol.UpdateStatus
	issues []protocol.Observation
}

func (s *statusUpdater) Status() protocol.UpdateStatus          { return s.st }
func (s *statusUpdater) Issues() ([]protocol.Observation, bool) { return s.issues, true }
func (s *statusUpdater) Judged() bool {
	return s.st.LastCheckAt != nil && s.st.State != protocol.UpdateStateError
}

// The "available" issue survives a restart until the first feed check says
// otherwise, and goes away once the relay runs that version.
func TestUpdateCollectorCarriesTheNotice(t *testing.T) {
	now := time.Now()
	notice := protocol.Observation{StableKey: selfupdate.KeyAvailable, Severity: protocol.SeverityWarn, Title: "Relay update v2.0.0 is available"}
	fault := protocol.Observation{StableKey: "update:rollback", Severity: protocol.SeverityWarn, Title: "x"}
	checked := protocol.UpdateStatus{Mode: protocol.UpdateModeAuto, LastCheckAt: &now, AvailableVersion: "v2.0.0"}
	fresh := protocol.UpdateStatus{Mode: protocol.UpdateModeAuto}
	collect := func(st protocol.UpdateStatus, version string, prev json.RawMessage, issues ...protocol.Observation) (string, json.RawMessage) {
		t.Helper()
		res, err := updateCollector{upd: &statusUpdater{st: st, issues: issues}, version: version}.Collect(t.Context(), now, prev)
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, o := range res.Issues {
			keys = append(keys, string(o.StableKey))
		}
		if res.State == nil {
			res.State = prev
		}
		return strings.Join(keys, " "), res.State
	}
	if keys, state := collect(fresh, "v1.0.0", nil); keys != "" || state != nil {
		t.Errorf("first run: %q, state %s", keys, state)
	}
	keys, state := collect(checked, "v1.0.0", nil, fault, notice)
	if keys != "update:rollback update:available" || state == nil {
		t.Fatalf("after a check: %q, state %s", keys, state)
	}
	if keys, _ := collect(fresh, "v1.0.0", state, fault); keys != "update:rollback update:available" {
		t.Errorf("after a restart: %q", keys)
	}
	// A failed first check says nothing about the release either.
	failed := protocol.UpdateStatus{Mode: protocol.UpdateModeAuto, State: protocol.UpdateStateError, LastCheckAt: &now, LastError: "feed_unreachable"}
	if keys, kept := collect(failed, "v1.0.0", state); keys != "update:available" || string(kept) != string(state) {
		t.Errorf("after a restart and a failed check: %q, state %s", keys, kept)
	}
	if keys, _ := collect(fresh, "v2.0.0", state); keys != "" {
		t.Errorf("running the release: %q", keys)
	}
	if keys, _ := collect(protocol.UpdateStatus{Mode: protocol.UpdateModeOff}, "v1.0.0", state); keys != "" {
		t.Errorf("mode off: %q", keys)
	}
	keys, state = collect(protocol.UpdateStatus{Mode: protocol.UpdateModeAuto, LastCheckAt: &now}, "v1.0.0", state)
	if keys != "" {
		t.Errorf("a check without a release: %q", keys)
	}
	if keys, _ := collect(fresh, "v1.0.0", state); keys != "" {
		t.Errorf("after it was cleared: %q", keys)
	}
	if keys, _ := collect(fresh, "v1.0.0", json.RawMessage(`{"v":9}`)); keys != "" {
		t.Errorf("unknown state: %q", keys)
	}
	if err := updateSpec(&statusUpdater{}).Validate(); err != nil {
		t.Error(err)
	}
}

func TestBackupBeforeUpdate(t *testing.T) {
	r := newBareRelay(t)
	cfg, err := config.Load(r.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(r.logs, nil))
	if err := backupBeforeUpdate(t.Context(), cfg, log); err == nil {
		t.Fatal("a backup of a missing database passed")
	}
	st, err := openStore(t.Context(), cfg) // the relay keeps running
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	dir := filepath.Join(r.state, "backups")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, old := range []string{"relay-20260101T000000Z.db", "relay-20260102T000000Z.db", "mine.db"} {
		r.write(filepath.Join(dir, old), "x")
	}
	if err := backupBeforeUpdate(t.Context(), cfg, log); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 3 || names[0] != "mine.db" || names[1] != "relay-20260102T000000Z.db" {
		t.Errorf("backups = %v, want the newest %d and mine.db", names, updateBackups)
	}
}

func TestRelayUpdateSelfTest(t *testing.T) {
	r := newBareRelay(t)
	var out bytes.Buffer
	if code := runUpdateSelfTest(r.cfgPath, &out); code != 0 {
		t.Fatalf("exit %d: %s", code, &out)
	}
	for _, p := range []string{r.state, r.db} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the self-test created %s", p)
		}
	}
	r.pending(0)
	r.write(filepath.Join(r.state, "state.json"), "{not json")
	if code := runUpdateSelfTest(r.cfgPath, &out); code != 1 || !strings.Contains(out.String(), "update self-test failed") {
		t.Errorf("corrupt state: exit %d: %s", code, &out)
	}
	r.config(map[string]any{"removed_field": 1})
	if code := runUpdateSelfTest(r.cfgPath, io.Discard); code != 1 {
		t.Errorf("invalid config: exit %d", code)
	}
}

// The guard is the previous binary: it rolls back also with a config that
// this version would refuse to start with.
func TestRelayUpdateGuard(t *testing.T) {
	r := newBareRelay(t)
	r.config(map[string]any{"only_in_the_new_version": true})
	r.pending(0)
	prev := binswap.For(r.exe).Prev
	setVar(t, &ownBinary, func() (string, error) { return prev, nil })
	log := slog.New(slog.NewTextHandler(r.logs, nil))
	for i := 1; i <= 3; i++ {
		runUpdateGuard(log, r.cfgPath)
		if r.binary() != "new" {
			t.Fatalf("rolled back at start %d", i)
		}
	}
	runUpdateGuard(log, r.cfgPath)
	if r.binary() != "old" || r.isPending() {
		t.Fatalf("binary %q, pending %v\n%s", r.binary(), r.isPending(), r.logs)
	}
	runUpdateGuard(log, filepath.Join(t.TempDir(), "missing.json")) // only logs
}

// The unit has what makes the self-update work and safe.
func TestSystemdUnit(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/systemd/zeroaggro-relay.service")
	if err != nil {
		t.Fatal(err)
	}
	unit := "\n" + strings.ReplaceAll(string(raw), "\r\n", "\n")
	const bin, args = "/opt/zeroaggro-relay/zeroaggro-relay", " -config /etc/zeroaggro-relay/relay.json"
	for _, line := range []string{
		"Environment=" + selfupdate.SupervisedEnv + "=systemd",
		"ExecStartPre=-" + binswap.For(bin).Prev + " -update-guard" + args,
		"ExecStart=" + bin + args,
		fmt.Sprintf("RestartForceExitStatus=%d", selfupdate.ExitRestart),
		"Restart=on-failure",
		"StartLimitBurst=8", // 3 starts of a bad version, the guard's rollback, and room
		"ReadWritePaths=" + filepath.ToSlash(filepath.Dir(bin)),
		"StateDirectory=zeroaggro-relay",
		"StateDirectoryMode=0700",
	} {
		if runtime.GOOS != "windows" || !strings.HasPrefix(line, "ExecStartPre=") {
			if !strings.Contains(unit, "\n"+line+"\n") {
				t.Errorf("the unit lacks %q", line)
			}
		}
	}
}
