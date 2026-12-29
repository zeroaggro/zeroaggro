package selfupdate

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/updatepolicy"
	"github.com/zeroaggro/zeroaggro/internal/updatestate"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
	"github.com/zeroaggro/zeroaggro/pkg/update/updatetest"
)

// The test binary doubles as a fake agent binary. Every "release" is a copy
// of it with a trailer naming its version and behaviour flags; executables
// with trailing data still run (ELF and PE ignore it), and every version
// gets distinct bytes and hashes. Children inherit helperEnv, so the real
// exec path (runProcess) runs them as the fake agent.
const (
	helperEnv    = "ZA_SELFUPDATE_TEST_HELPER"
	trailerMagic = "\nZA-SELFUPDATE-HELPER "
)

func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) == "1" {
		os.Exit(helperMain(os.Args[1:]))
	}
	os.Setenv(helperEnv, "1")
	os.Exit(m.Run())
}

// helperMain is the fake agent (or, with the flag "relay", the fake relay):
// -version, -update-selftest [-config <state dir>] (runs RunSelfTest on that
// state dir) and -sleep.
func helperMain(args []string) int {
	version, flags := readTrailer()
	name := "zeroaggro-agent"
	if strings.Contains(flags, "relay") {
		name = "zeroaggro-relay"
	}
	if len(args) == 0 {
		return 2
	}
	switch args[0] {
	case "-version":
		if strings.Contains(flags, "badversion") {
			fmt.Println(name + " v0.0.1 (commit test)")
			return 0
		}
		fmt.Printf("%s %s (commit test, %s/%s)\n", name, version, runtime.GOOS, runtime.GOARCH)
		return 0
	case "-update-selftest":
		if strings.Contains(flags, "badselftest") {
			fmt.Fprintln(os.Stderr, "selftest fails on purpose")
			return 1
		}
		if len(args) == 3 && args[1] == "-config" {
			if err := RunSelfTest(args[2]); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
		}
		return 0
	case "-sleep":
		time.Sleep(2 * time.Minute)
		return 0
	}
	return 2
}

func readTrailer() (version, flags string) {
	exe, err := os.Executable()
	if err != nil {
		return "dev", ""
	}
	f, err := os.Open(exe)
	if err != nil {
		return "dev", ""
	}
	defer f.Close()
	fi, _ := f.Stat()
	off := max(fi.Size()-256, 0)
	buf := make([]byte, fi.Size()-off)
	if _, err := f.ReadAt(buf, off); err != nil && err != io.EOF {
		return "dev", ""
	}
	i := bytes.LastIndex(buf, []byte(trailerMagic))
	if i < 0 {
		return "dev", ""
	}
	rest := strings.TrimSuffix(string(buf[i+len(trailerMagic):]), "\n")
	version, flags, _ = strings.Cut(rest, " ")
	return version, flags
}

var (
	testBinOnce sync.Once
	testBin     []byte
)

// agentBinary returns the bytes of a fake agent release.
func agentBinary(t testing.TB, version string, flags ...string) []byte {
	t.Helper()
	testBinOnce.Do(func() {
		exe, err := os.Executable()
		if err == nil {
			testBin, err = os.ReadFile(exe)
		}
		if err != nil {
			panic(err)
		}
	})
	out := append([]byte(nil), testBin...)
	return append(out, []byte(trailerMagic+version+" "+strings.Join(flags, ",")+"\n")...)
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// countingRT counts requests to the feed.
type countingRT struct {
	rt http.RoundTripper
	n  atomic.Int64
}

func (c *countingRT) RoundTrip(r *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return c.rt.RoundTrip(r)
}

// syncBuffer is a log sink safe for concurrent writes.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// env is one machine: a live fake agent binary, a state directory, a fake
// clock and a fake signed feed.
type env struct {
	t        *testing.T
	comp     string
	feed     *updatetest.Feed
	clock    *fakeClock
	rt       *countingRT
	logs     *syncBuffer
	binDir   string
	stateDir string
	live     string
	serial   uint64
	v1       []byte // the original live bytes
}

const v1 = "v1.0.0"

func newEnv(t *testing.T) *env { return newEnvFor(t, update.ComponentAgent) }

// patientSmokeTimeout replaces smokeTimeout in tests whose smoke test must
// pass: on a busy machine a virus scanner can hold a new binary for longer.
const patientSmokeTimeout = 2 * time.Minute

func newEnvFor(t *testing.T, component string) *env {
	t.Helper()
	old := smokeTimeout
	smokeTimeout = patientSmokeTimeout
	t.Cleanup(func() { smokeTimeout = old })
	root := t.TempDir()
	e := &env{
		t:        t,
		comp:     component,
		feed:     updatetest.New(t),
		clock:    &fakeClock{t: time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)},
		logs:     &syncBuffer{},
		binDir:   filepath.Join(root, "bin"),
		stateDir: filepath.Join(root, "state"),
	}
	e.rt = &countingRT{rt: e.feed.HTTPClient().Transport}
	name := "zeroaggro-" + component
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	e.live = filepath.Join(e.binDir, name)
	if err := os.MkdirAll(e.binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	e.v1 = agentBinary(t, v1, component)
	if err := os.WriteFile(e.live, e.v1, 0o755); err != nil {
		t.Fatal(err)
	}
	return e
}

// publish serves a signed manifest for version with a fake artifact of
// the env's component for this platform and returns the artifact's bytes.
func (e *env) publish(version string, mutate func(*update.Manifest), flags ...string) []byte {
	e.t.Helper()
	bin := agentBinary(e.t, version, append(flags, e.comp)...)
	a := e.feed.AddArtifact("zeroaggro-"+e.comp+"-"+version, bin)
	a.Component, a.OS, a.Arch = e.comp, runtime.GOOS, runtime.GOARCH
	e.serial++
	m := updatetest.Manifest(update.ChannelStable, version, e.serial, e.clock.Now())
	m.Artifacts = []update.Artifact{a}
	if mutate != nil {
		mutate(&m)
	}
	e.feed.Publish(m)
	return bin
}

func (e *env) options(version string) Options {
	return Options{
		Component: e.comp,
		Config: updatepolicy.Settings{
			Mode:            protocol.UpdateModeAuto,
			Channel:         update.ChannelStable,
			CheckInterval:   6 * time.Hour,
			RollbackTimeout: 5 * time.Minute,
			FeedURL:         e.feed.BaseURL(),
			StateDir:        e.stateDir,
		},
		// The helper treats -config as the state dir for RunSelfTest.
		ConfigPath:     e.stateDir,
		Version:        version,
		Executable:     e.live,
		Supervised:     true,
		HealthInterval: time.Minute,
		Keys:           e.feed.Keys(),
		HTTPClient:     &http.Client{Transport: e.rt},
		Logger:         slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Now:            e.clock.Now,
	}
}

// start creates a Manager with opts and runs its Preflight, which must
// return wantErr (nil or ErrRestart).
func (e *env) start(opts Options, wantErr error) *Manager {
	e.t.Helper()
	m, err := New(opts)
	if err != nil {
		e.t.Fatalf("New: %v", err)
	}
	if err := m.Preflight(e.t.Context()); err != wantErr {
		e.t.Fatalf("Preflight = %v, want %v\nlog:\n%s", err, wantErr, e.logs)
	}
	return m
}

// cycle runs one check and returns whether the manager asked to restart.
func (e *env) cycle(m *Manager) (time.Duration, bool) {
	e.t.Helper()
	return m.cycle(e.t.Context())
}

func (e *env) readFile(path string) []byte {
	e.t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		e.t.Fatal(err)
	}
	return b
}

func (e *env) assertLive(want []byte, what string) {
	e.t.Helper()
	if !bytes.Equal(e.readFile(e.live), want) {
		e.t.Fatalf("live binary is not %s\nlog:\n%s", what, e.logs)
	}
}

func (e *env) state() stateFile {
	e.t.Helper()
	st, err := loadState(e.stateDir)
	if err != nil {
		e.t.Fatal(err)
	}
	return st
}

func (e *env) pending() *pendingFile {
	e.t.Helper()
	p, err := loadPending(e.stateDir)
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *env) writeJSON(name string, v any) {
	e.t.Helper()
	if err := updatestate.MkDir(e.stateDir); err != nil {
		e.t.Fatal(err)
	}
	raw, _ := json.Marshal(v)
	if err := os.WriteFile(filepath.Join(e.stateDir, name), raw, 0o600); err != nil {
		e.t.Fatal(err)
	}
}

// binDirNames lists the binary directory.
func (e *env) binDirNames() []string {
	e.t.Helper()
	entries, err := os.ReadDir(e.binDir)
	if err != nil {
		e.t.Fatal(err)
	}
	var names []string
	for _, en := range entries {
		names = append(names, en.Name())
	}
	return names
}

func assertStatus(t *testing.T, m *Manager, state protocol.UpdateState, lastErr string) protocol.UpdateStatus {
	t.Helper()
	s := m.Status()
	if s.State != state || s.LastError != lastErr {
		t.Fatalf("status = %s/%q, want %s/%q (%+v)", s.State, s.LastError, state, lastErr, s)
	}
	if err := s.Validate(); err != nil {
		t.Fatalf("status does not validate: %v", err)
	}
	return s
}

// issueKeys collects the stable keys of m's issues; nil means it cannot
// say yet.
func issueKeys(t *testing.T, m *Manager) []string {
	t.Helper()
	issues, ok := m.Issues()
	if !ok {
		return nil
	}
	snap := protocol.Snapshot{SourceID: "host/update", ObservedAt: time.Now().UTC(), Issues: issues}
	if err := snap.Validate(); err != nil {
		t.Fatalf("invalid issues: %v", err)
	}
	keys := []string{}
	for _, o := range issues {
		keys = append(keys, string(o.StableKey))
	}
	return keys
}

func otherKey(t *testing.T) ed25519.PrivateKey {
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}
