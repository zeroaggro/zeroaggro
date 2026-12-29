package selfupdate

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/binswap"
	"github.com/zeroaggro/zeroaggro/internal/updatepolicy"
	"github.com/zeroaggro/zeroaggro/internal/updatestate"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
	"github.com/zeroaggro/zeroaggro/pkg/update/updatetest"
)

func TestFreshInstallIsUpToDate(t *testing.T) {
	e := newEnv(t)
	e.publish(v1, nil)
	m := e.start(e.options(v1), nil)

	fi, err := os.Stat(e.stateDir)
	if err != nil || !fi.IsDir() {
		t.Fatalf("state dir not created: %v", err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700 {
		t.Errorf("state dir mode = %v, want 0700", fi.Mode().Perm())
	}
	assertStatus(t, m, protocol.UpdateStateIdle, "")
	if got := issueKeys(t, m); len(got) != 0 {
		t.Errorf("issues = %v, want none", got)
	}
	if _, restart := e.cycle(m); restart {
		t.Fatal("restart requested without a newer release")
	}
	s := assertStatus(t, m, protocol.UpdateStateUpToDate, "")
	if s.LastCheckAt == nil || !s.LastCheckAt.Equal(e.clock.Now()) {
		t.Errorf("last_check_at = %v, want %v", s.LastCheckAt, e.clock.Now())
	}
	if st := e.state(); st.Channels[update.ChannelStable].LastSerial != 1 {
		t.Errorf("persisted channel state = %+v, want serial 1", st.Channels[update.ChannelStable])
	}
	e.assertLive(e.v1, "unchanged")
}

// installV2 runs the happy path up to the swap and returns the new bytes.
func installV2(t *testing.T, e *env, version string) []byte {
	t.Helper()
	v2 := e.publish(version, nil)
	m := e.start(e.options(v1), nil)
	m.ReportHealthy()
	if _, restart := e.cycle(m); !restart {
		t.Fatalf("no restart after an auto update; status %+v\nlog:\n%s", m.Status(), e.logs)
	}
	e.assertLive(v2, "the new version")
	if got := e.readFile(binswap.For(e.live).Prev); !bytes.Equal(got, e.v1) {
		t.Fatal("prev is not the old binary")
	}
	p := e.pending()
	if p == nil || p.From != v1 || p.To != version || p.Attempts != 0 ||
		!p.Deadline.Equal(e.clock.Now().Add(5*time.Minute)) {
		t.Fatalf("pending = %+v", p)
	}
	return v2
}

func TestAutoInstallVerifyAndCommit(t *testing.T) {
	e := newEnv(t)
	installV2(t, e, "v1.1.0")
	if names := e.binDirNames(); len(names) != 2 {
		t.Errorf("binary dir = %v, want only live and prev", names)
	}

	// The service manager starts the new binary.
	m2 := e.start(e.options("v1.1.0"), nil)
	assertStatus(t, m2, protocol.UpdateStateVerifying, "")
	if p := e.pending(); p == nil || p.Attempts != 1 {
		t.Fatalf("pending after the first start = %+v, want attempts 1", p)
	}
	if got := issueKeys(t, m2); len(got) != 0 {
		t.Errorf("issues while verifying = %v", got)
	}
	m2.ReportHealthy()
	if p := e.pending(); p != nil {
		t.Fatalf("pending after the commit = %+v", p)
	}
	s := assertStatus(t, m2, protocol.UpdateStateIdle, "")
	if s.RolledBackFrom != "" {
		t.Errorf("rolled_back_from = %q", s.RolledBackFrom)
	}
	// A committed update is never rolled back by a late deadline.
	if m2.rollbackDue() {
		t.Fatal("rollbackDue after the commit")
	}
	if _, restart := e.cycle(m2); restart {
		t.Fatal("restart on the next check")
	}
	assertStatus(t, m2, protocol.UpdateStateUpToDate, "")
}

func TestTamperedArtifactLeavesLiveUntouched(t *testing.T) {
	e := newEnv(t)
	good := agentBinary(t, "v1.1.0")
	a := e.feed.AddArtifact("agent", good)
	bad := bytes.Clone(good)
	bad[len(bad)/2] ^= 0xff
	e.feed.AddArtifact("agent", bad) // same URL, other bytes
	a.Component, a.OS, a.Arch = update.ComponentAgent, runtime.GOOS, runtime.GOARCH
	man := updatetest.Manifest(update.ChannelStable, "v1.1.0", 1, e.clock.Now())
	man.Artifacts = []update.Artifact{a}
	e.feed.Publish(man)

	m := e.start(e.options(v1), nil)
	m.ReportHealthy()
	if _, restart := e.cycle(m); restart {
		t.Fatal("restart after a tampered download")
	}
	assertStatus(t, m, protocol.UpdateStateError, codeHashMismatch)
	e.assertLive(e.v1, "unchanged")
	if names := e.binDirNames(); len(names) != 1 {
		t.Errorf("binary dir = %v, want only the live binary", names)
	}
	if p := e.pending(); p != nil {
		t.Errorf("pending = %+v", p)
	}
	if e.state().failed("v1.1.0") {
		t.Error("a tampered download blamed the version")
	}
}

func TestFeedRejections(t *testing.T) {
	cases := []struct {
		name  string
		setup func(e *env)
		code  string
	}{
		{"replay", func(e *env) {
			e.serial = 1
			e.publish(v1, nil) // serial 2
			m := e.start(e.options(v1), nil)
			e.cycle(m)
			e.serial = 0
			e.publish(v1, nil) // serial 1 again
		}, codeReplay},
		{"downgrade", func(e *env) {
			e.publish("v1.2.0", nil)
			o := e.options(v1)
			o.Config.Mode = protocol.UpdateModeNotify
			e.cycle(e.start(o, nil))
			e.publish("v1.1.0", nil)
		}, codeDowngrade},
		{"expired", func(e *env) {
			e.clock.Advance(-40 * 24 * time.Hour)
			e.publish("v1.1.0", nil)
			e.clock.Advance(40 * 24 * time.Hour)
		}, codeExpired},
		{"invalid_signature", func(e *env) {
			m := updatetest.Manifest(update.ChannelStable, "v1.1.0", 1, e.clock.Now())
			raw, err := update.Sign(m, otherKey(e.t))
			if err != nil {
				e.t.Fatal(err)
			}
			e.feed.PublishRaw(update.ChannelStable, raw)
		}, codeInvalidSignature},
		{"channel_mismatch", func(e *env) {
			// A validly signed edge manifest served as stable.
			m := updatetest.Manifest(update.ChannelEdge, "v1.1.0-edge.5.gabcdef0", 1, e.clock.Now())
			e.feed.Publish(m)
			resp, err := e.feed.HTTPClient().Get(e.feed.BaseURL() + "/edge.json")
			if err != nil {
				e.t.Fatal(err)
			}
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			e.feed.PublishRaw(update.ChannelStable, raw)
		}, codeChannelMismatch},
		{"unreachable", func(e *env) {}, codeFeedUnreachable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			tc.setup(e)
			before, _ := os.ReadFile(filepath.Join(e.stateDir, stateName))
			m := e.start(e.options(v1), nil) // a restart in between: state comes from disk
			m.ReportHealthy()
			if _, restart := e.cycle(m); restart {
				t.Fatal("restart after a rejected feed")
			}
			assertStatus(t, m, protocol.UpdateStateError, tc.code)
			e.assertLive(e.v1, "unchanged")
			after, _ := os.ReadFile(filepath.Join(e.stateDir, stateName))
			if !bytes.Equal(before, after) {
				t.Errorf("state.json changed after a rejected feed:\n%s\n->\n%s", before, after)
			}
			if got := issueKeys(t, m); len(got) != 0 {
				t.Errorf("feed problems are not local faults, got issues %v", got)
			}
		})
	}
}

func TestNoTrustedKeysNeverContactsTheFeed(t *testing.T) {
	e := newEnv(t)
	e.publish("v1.1.0", nil)
	o := e.options(v1)
	o.Keys = []update.PublicKey{}
	m := e.start(o, nil)
	m.ReportHealthy()
	for range 3 {
		if _, restart := e.cycle(m); restart {
			t.Fatal("restart without trusted keys")
		}
	}
	assertStatus(t, m, protocol.UpdateStateError, codeNoTrustedKeys)
	if n := e.rt.n.Load(); n != 0 {
		t.Errorf("%d feed requests without trusted keys", n)
	}
	if n := strings.Count(e.logs.String(), "trusts no release signing key"); n != 1 {
		t.Errorf("logged %d times, want once", n)
	}
	e.assertLive(e.v1, "unchanged")
}

func TestCorruptStateStopsUpdatesAndIsKept(t *testing.T) {
	for name, content := range map[string]string{
		"garbage":        "{not json",
		"future_schema":  `{"schema_version": 2, "channels": {}}`,
		"bad_failed":     `{"schema_version": 1, "failed_versions": ["nope"]}`,
		"bad_channel":    `{"schema_version": 1, "channels": {"beta": {}}}`,
		"invalid_state":  `{"schema_version": 1, "channels": {"stable": {"last_version": "x"}}}`,
		"trailing_data":  `{"schema_version": 1} {}`,
		"empty_file":     ``,
		"pending_broken": "",
		"bad_rollback_to": `{"schema_version": 1, "last_rollback": {"from": "v1.1.0", "to": "` + strings.Repeat("v", 5000) +
			`", "at": "2026-01-01T00:00:00Z", "reason": "deadline"}}`,
		"bad_rollback_reason": `{"schema_version": 1, "last_rollback": {"from": "v1.1.0", "to": "v1.0.0", "at": "2026-01-01T00:00:00Z", "reason": "oops\u0001"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.publish("v1.1.0", nil)
			file := stateName
			if name == "pending_broken" {
				file, content = pendingName, `{"schema_version": 1, "from": "v1.0.0"}`
			}
			if err := updatestate.MkDir(e.stateDir); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(e.stateDir, file)
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			m := e.start(e.options(v1), nil)
			m.ReportHealthy()
			e.cycle(m)
			if name == "invalid_state" {
				// Only the feed client sees this one: it is reported when the
				// check runs, without a network-free shortcut.
				assertStatus(t, m, protocol.UpdateStateError, codeStateCorrupt)
			} else {
				assertStatus(t, m, protocol.UpdateStateError, codeStateCorrupt)
				if n := e.rt.n.Load(); n != 0 {
					t.Errorf("%d feed requests with a corrupt state", n)
				}
			}
			e.assertLive(e.v1, "unchanged")
			if got := string(e.readFile(path)); got != content {
				t.Errorf("corrupt %s was rewritten: %q", file, got)
			}
			issues, ok := m.Issues()
			if !ok {
				t.Fatal("no issues after Preflight")
			}
			found := false
			for _, o := range issues {
				if o.StableKey == keyStateCorrupt && strings.Contains(o.Detail, path) {
					found = true
				}
			}
			if !found {
				t.Errorf("no %s issue naming %s: %+v", keyStateCorrupt, path, issues)
			}
		})
	}
}

func TestNotifyOnly(t *testing.T) {
	cases := []struct {
		name     string
		version  string
		mutate   func(*update.Manifest)
		opts     func(*Options)
		state    protocol.UpdateState
		code     string
		requests bool
	}{
		{"mode_notify", "v1.1.0", nil, func(o *Options) { o.Config.Mode = protocol.UpdateModeNotify }, protocol.UpdateStateAvailable, "", true},
		{"major", "v2.0.0", nil, nil, protocol.UpdateStateAvailable, "", true},
		{"min_update_from", "v1.3.0", func(m *update.Manifest) { m.MinUpdateFrom = "v1.2.0" }, nil, protocol.UpdateStateBlocked, "", true},
		{"not_supervised", "v1.1.0", nil, func(o *Options) { o.Supervised = false }, protocol.UpdateStateAvailable, codeNotSupervised, true},
		{"container", "v1.1.0", nil, func(o *Options) { o.InContainer = true }, protocol.UpdateStateAvailable, codeContainer, true},
		{"mode_off", "v1.1.0", nil, func(o *Options) { o.Config.Mode = protocol.UpdateModeOff }, protocol.UpdateStateOff, "", false},
		{"dev_build", "v1.1.0", nil, nil, protocol.UpdateStateUpToDate, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.publish(tc.version, tc.mutate)
			o := e.options(v1)
			if tc.name == "dev_build" {
				o.Version = "dev"
			}
			if tc.opts != nil {
				tc.opts(&o)
			}
			m := e.start(o, nil)
			m.ReportHealthy()
			if _, restart := e.cycle(m); restart {
				t.Fatal("restart in a notify-only case")
			}
			s := assertStatus(t, m, tc.state, tc.code)
			if tc.state == protocol.UpdateStateAvailable || tc.state == protocol.UpdateStateBlocked {
				if s.AvailableVersion != tc.version {
					t.Errorf("available_version = %q, want %q", s.AvailableVersion, tc.version)
				}
			}
			if got := e.rt.n.Load() > 0; got != tc.requests {
				t.Errorf("feed contacted = %v, want %v", got, tc.requests)
			}
			e.assertLive(e.v1, "unchanged")
			if got := issueKeys(t, m); len(got) != 0 {
				t.Errorf("issues = %v, want none (an available update is #115's)", got)
			}
		})
	}
}

func TestMaintenanceWindow(t *testing.T) {
	// The clock reads 12:00 UTC; the window opens at 13:00.
	w, err := updatepolicy.ParseWindow("13:00-14:00 UTC")
	if err != nil {
		t.Fatal(err)
	}
	t.Run("deferred", func(t *testing.T) {
		e := newEnv(t)
		e.publish("v1.1.0", nil)
		o := e.options(v1)
		o.Config.Window = w
		m := e.start(o, nil)
		m.ReportHealthy()
		next, restart := e.cycle(m)
		if restart {
			t.Fatal("installed outside the window")
		}
		assertStatus(t, m, protocol.UpdateStateDeferred, "")
		if next < time.Hour || next > time.Hour+windowJitter {
			t.Errorf("next check in %s, want the window start + 0..5m", next)
		}
		e.assertLive(e.v1, "unchanged")

		e.clock.Advance(next)
		m.ReportHealthy()
		if _, restart := e.cycle(m); !restart {
			t.Fatalf("no install inside the window: %+v", m.Status())
		}
	})
	t.Run("security_forced", func(t *testing.T) {
		e := newEnv(t)
		v2 := e.publish("v1.1.0", func(m *update.Manifest) { m.SecurityForced = true })
		o := e.options(v1)
		o.Config.Window = w
		m := e.start(o, nil)
		m.ReportHealthy()
		if _, restart := e.cycle(m); !restart {
			t.Fatalf("a security release waited for the window: %+v", m.Status())
		}
		e.assertLive(v2, "the security release")
	})
}

func TestOfflineDefersInstall(t *testing.T) {
	e := newEnv(t)
	e.publish("v1.1.0", nil)
	m := e.start(e.options(v1), nil)
	// No heartbeat accepted yet.
	next, restart := e.cycle(m)
	if restart {
		t.Fatal("installed while offline")
	}
	assertStatus(t, m, protocol.UpdateStateDeferred, codeOffline)
	if next > 2*time.Minute {
		t.Errorf("next check in %s, want a quick retry", next)
	}
	// A heartbeat long ago does not count either.
	m.ReportHealthy()
	e.clock.Advance(10 * time.Minute)
	if _, restart := e.cycle(m); restart {
		t.Fatal("installed with a stale heartbeat")
	}
	e.assertLive(e.v1, "unchanged")
}

// TestSmokeTestTimeoutRetries: a smoke test that only timed out does not
// blacklist the version; the next check tries it again.
func TestSmokeTestTimeoutRetries(t *testing.T) {
	e := newEnv(t) // restores smokeTimeout
	smokeTimeout = 100 * time.Millisecond
	e.publish("v1.1.0", nil)
	m := e.start(e.options(v1), nil)
	m.ReportHealthy()
	real := m.exec
	m.exec = func(ctx context.Context, path string, args ...string) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if _, restart := e.cycle(m); restart {
		t.Fatal("restart after a timed-out smoke test")
	}
	assertStatus(t, m, protocol.UpdateStateError, codeSmokeTimeout)
	e.assertLive(e.v1, "unchanged")
	if st := e.state(); st.failed("v1.1.0") || st.LastRollback != nil {
		t.Fatalf("state = %+v, want nothing recorded", st)
	}
	smokeTimeout = patientSmokeTimeout
	m.exec = real
	if _, restart := e.cycle(m); !restart {
		t.Fatalf("no install on the retry; status %+v\nlog:\n%s", m.Status(), e.logs)
	}
}

// TestSmokeTestTimeoutsBlameEventually: a release whose smoke test always
// hangs is blamed after maxSmokeTimeouts tries instead of being downloaded
// forever.
func TestSmokeTestTimeoutsBlameEventually(t *testing.T) {
	e := newEnv(t) // restores smokeTimeout
	smokeTimeout = 50 * time.Millisecond
	e.publish("v1.1.0", nil)
	m := e.start(e.options(v1), nil)
	m.exec = func(ctx context.Context, path string, args ...string) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	for i := 1; i < maxSmokeTimeouts; i++ {
		m.ReportHealthy()
		if _, restart := e.cycle(m); restart {
			t.Fatal("restart after a timed-out smoke test")
		}
		assertStatus(t, m, protocol.UpdateStateError, codeSmokeTimeout)
		if e.state().failed("v1.1.0") {
			t.Fatalf("blamed after %d timeouts", i)
		}
	}
	m.ReportHealthy()
	e.cycle(m)
	assertStatus(t, m, protocol.UpdateStateError, codeSmokeTest)
	if st := e.state(); !st.failed("v1.1.0") || st.LastRollback == nil || st.LastRollback.Reason != reasonSmokeTest {
		t.Fatalf("state = %+v, want v1.1.0 blamed by the smoke test", st)
	}
}

func TestSmokeTestFailureBlacklists(t *testing.T) {
	for _, flag := range []string{"badselftest", "badversion"} {
		t.Run(flag, func(t *testing.T) {
			e := newEnv(t)
			e.publish("v1.1.0", nil, flag)
			m := e.start(e.options(v1), nil)
			m.ReportHealthy()
			if _, restart := e.cycle(m); restart {
				t.Fatal("restart after a failed smoke test")
			}
			assertStatus(t, m, protocol.UpdateStateError, codeSmokeTest)
			e.assertLive(e.v1, "unchanged")
			if names := e.binDirNames(); len(names) != 1 {
				t.Errorf("binary dir = %v, want only the live binary", names)
			}
			if p := e.pending(); p != nil {
				t.Errorf("pending = %+v", p)
			}
			st := e.state()
			if !st.failed("v1.1.0") || st.LastRollback == nil || st.LastRollback.Reason != reasonSmokeTest {
				t.Fatalf("state = %+v, want v1.1.0 failed by the smoke test", st)
			}
			if got := issueKeys(t, m); !slices.Equal(got, []string{string(keyRollback)}) {
				t.Errorf("issues = %v", got)
			}
			// Never retried.
			n := e.rt.n.Load()
			if _, restart := e.cycle(m); restart {
				t.Fatal("retried a failed version")
			}
			assertStatus(t, m, protocol.UpdateStateRolledBack, codeVersionFailed)
			if e.rt.n.Load() != n+1 {
				t.Errorf("the retry downloaded again (%d requests)", e.rt.n.Load()-n)
			}
		})
	}
}

func TestDeadlineRollbackRestoresExactBytes(t *testing.T) {
	e := newEnv(t)
	installV2(t, e, "v1.1.0")
	m2 := e.start(e.options("v1.1.0"), nil)

	fa := newFakeAfter()
	m2.after = fa.after
	restarted := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		m2.Run(t.Context(), func() { close(restarted) })
	}()
	deadline := fa.next(t)
	if deadline.d != 5*time.Minute {
		t.Errorf("deadline timer = %s, want 5m", deadline.d)
	}
	startup := fa.next(t)
	if startup.d < minStartupDelay || startup.d > maxStartupDelay {
		t.Errorf("startup delay %s", startup.d)
	}
	e.clock.Advance(5 * time.Minute)
	deadline.fire()
	<-restarted
	<-done

	e.assertLive(e.v1, "the exact old bytes")
	if p := e.pending(); p != nil {
		t.Fatalf("pending after rollback = %+v", p)
	}
	st := e.state()
	if !st.failed("v1.1.0") || st.LastRollback == nil || st.LastRollback.Reason != reasonDeadline ||
		st.LastRollback.From != "v1.1.0" || st.LastRollback.To != v1 {
		t.Fatalf("state = %+v", st)
	}
	s := assertStatus(t, m2, protocol.UpdateStateRolledBack, "")
	if s.RolledBackFrom != "v1.1.0" {
		t.Errorf("rolled_back_from = %q", s.RolledBackFrom)
	}

	// The restored version reports the rollback and never retries it.
	m3 := e.start(e.options(v1), nil)
	if got := issueKeys(t, m3); !slices.Equal(got, []string{string(keyRollback)}) {
		t.Errorf("issues after the rollback = %v", got)
	}
	m3.ReportHealthy()
	if _, restart := e.cycle(m3); restart {
		t.Fatal("retried the rolled-back version")
	}
	assertStatus(t, m3, protocol.UpdateStateRolledBack, codeVersionFailed)
	e.assertLive(e.v1, "the old bytes")
}

func TestStartAttemptsRollBackInPreflight(t *testing.T) {
	e := newEnv(t)
	installV2(t, e, "v1.1.0")
	for i := 1; i <= maxStartAttempts; i++ {
		e.start(e.options("v1.1.0"), nil) // crashes before a heartbeat
		if p := e.pending(); p == nil || p.Attempts != i {
			t.Fatalf("after start %d pending = %+v", i, p)
		}
	}
	m := e.start(e.options("v1.1.0"), ErrRestart)
	e.assertLive(e.v1, "the old bytes")
	if p := e.pending(); p != nil {
		t.Fatalf("pending = %+v", p)
	}
	if st := e.state(); !st.failed("v1.1.0") || st.LastRollback.Reason != reasonAttempts {
		t.Fatalf("state = %+v", st)
	}
	assertStatus(t, m, protocol.UpdateStateRolledBack, "")
}

func TestPastDeadlineRollsBackInPreflight(t *testing.T) {
	e := newEnv(t)
	installV2(t, e, "v1.1.0")
	e.clock.Advance(6 * time.Minute)
	e.start(e.options("v1.1.0"), ErrRestart)
	e.assertLive(e.v1, "the old bytes")
	if st := e.state(); st.LastRollback == nil || st.LastRollback.Reason != reasonDeadline {
		t.Fatalf("state = %+v", st)
	}
}

func TestRunGuard(t *testing.T) {
	e := newEnv(t)
	v2 := installV2(t, e, "v1.1.0")
	guard := GuardOptions{
		StateDir:   e.stateDir,
		Executable: binswap.For(e.live).Prev,
		Now:        e.clock.Now,
	}
	// Fresh pending: the new version gets its starts.
	for i := 1; i <= maxStartAttempts; i++ {
		if err := RunGuard(guard); err != nil {
			t.Fatal(err)
		}
		e.assertLive(v2, "still the new version")
		e.start(e.options("v1.1.0"), nil)
	}
	if err := RunGuard(guard); err != nil {
		t.Fatal(err)
	}
	e.assertLive(e.v1, "restored by the guard")
	if p := e.pending(); p != nil {
		t.Fatalf("pending = %+v", p)
	}
	if st := e.state(); !st.failed("v1.1.0") || st.LastRollback.Reason != reasonGuard {
		t.Fatalf("state = %+v", st)
	}
	// Nothing pending: nothing to do.
	if err := RunGuard(guard); err != nil {
		t.Fatal(err)
	}
	e.assertLive(e.v1, "unchanged")
}

// TestRunGuardCountsStartsWithoutPreflight: a new version that dies before
// its own Preflight never counts a start; the guard's own count rolls it
// back after maxStartAttempts starts.
func TestRunGuardCountsStartsWithoutPreflight(t *testing.T) {
	e := newEnv(t)
	v2 := installV2(t, e, "v1.1.0")
	guard := GuardOptions{
		StateDir:   e.stateDir,
		Executable: binswap.For(e.live).Prev,
		Now:        e.clock.Now,
	}
	for i := 1; i <= maxStartAttempts; i++ {
		if err := RunGuard(guard); err != nil {
			t.Fatal(err)
		}
		e.assertLive(v2, "still the new version")
		if p := e.pending(); p == nil || p.GuardStarts != i || p.Attempts != 0 {
			t.Fatalf("after guard run %d pending = %+v", i, p)
		}
	}
	if err := RunGuard(guard); err != nil {
		t.Fatal(err)
	}
	e.assertLive(e.v1, "restored by the guard")
	if p := e.pending(); p != nil {
		t.Fatalf("pending = %+v", p)
	}
	if st := e.state(); !st.failed("v1.1.0") || st.LastRollback.Reason != reasonGuard {
		t.Fatalf("state = %+v", st)
	}
}

// TestRollbackFailureStopsUpdates: when the previous binary cannot be
// restored, nothing installs again (a swap would replace <bin>.prev).
func TestRollbackFailureStopsUpdates(t *testing.T) {
	e := newEnv(t)
	v2 := installV2(t, e, "v1.1.0")
	if err := os.Remove(binswap.For(e.live).Prev); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(6 * time.Minute)
	m, err := New(e.options("v1.1.0"))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Preflight(t.Context()); err == nil || errors.Is(err, ErrRestart) {
		t.Fatalf("Preflight = %v, want a rollback error", err)
	}
	e.assertLive(v2, "nothing to restore")
	e.publish("v1.2.0", nil)
	m.ReportHealthy()
	before := e.rt.n.Load()
	if _, restart := e.cycle(m); restart {
		t.Fatal("installed after a failed rollback")
	}
	if n := e.rt.n.Load() - before; n != 0 {
		t.Errorf("%d feed requests after a failed rollback", n)
	}
	assertStatus(t, m, protocol.UpdateStateError, codeRollbackFailed)
	e.assertLive(v2, "unchanged")
	// The failure is recorded before the restore is tried.
	if !e.state().failed("v1.1.0") {
		t.Error("the version was not blamed")
	}
}

// TestDeadlineRollbackFailureIsNotCommitted: when Run's deadline rollback
// fails, the status says so and a later accepted heartbeat does not commit
// the version over the operator's manual restore.
func TestDeadlineRollbackFailureIsNotCommitted(t *testing.T) {
	e := newEnv(t)
	installV2(t, e, "v1.1.0")
	m := e.start(e.options("v1.1.0"), nil)
	if err := os.Remove(binswap.For(e.live).Prev); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(6 * time.Minute)
	if m.rollbackDue() {
		t.Fatal("rollbackDue reported a rollback without a previous binary")
	}
	assertStatus(t, m, protocol.UpdateStateError, codeRollbackFailed)
	m.ReportHealthy()
	assertStatus(t, m, protocol.UpdateStateError, codeRollbackFailed)
	if p := e.pending(); p == nil {
		t.Error("a heartbeat committed the version after its rollback failed")
	}
}

// TestInsecureStateDirStopsUpdates: a state directory other users can
// write is refused by the agent and by the guard (a planted pending.json
// must not force a rollback).
func TestInsecureStateDirStopsUpdates(t *testing.T) {
	e := newEnv(t)
	makeInsecureDir(t, e.stateDir)
	e.publish("v1.1.0", nil)
	m := e.start(e.options(v1), nil)
	assertStatus(t, m, protocol.UpdateStateError, codeStateDirInsecure)
	if got := issueKeys(t, m); !slices.Equal(got, []string{string(keyStateDir)}) {
		t.Errorf("issues = %v", got)
	}
	m.ReportHealthy()
	if _, restart := e.cycle(m); restart {
		t.Fatal("installed with an insecure state dir")
	}
	if n := e.rt.n.Load(); n != 0 {
		t.Errorf("%d feed requests with an insecure state dir", n)
	}

	// A planted pending.json naming the running version as the new one,
	// past its deadline, next to a previous binary.
	prev := binswap.For(e.live).Prev
	if err := os.WriteFile(prev, []byte("older"), 0o755); err != nil {
		t.Fatal(err)
	}
	now := e.clock.Now()
	e.writeJSON(pendingName, pendingFile{SchemaVersion: 1, From: "v0.9.0", To: v1, StartedAt: now.Add(-time.Hour), Deadline: now.Add(-time.Minute)})
	if err := RunGuard(GuardOptions{StateDir: e.stateDir, Executable: prev, Now: e.clock.Now}); err == nil {
		t.Error("the guard acted on an insecure state dir")
	}
	e.assertLive(e.v1, "unchanged")
}

// TestRunGuardDropsUnswappedUpdate: power loss after pending.json was
// written but before the new binary was renamed over live (live and prev
// are still one file): the guard drops it without blaming the version,
// however long the machine was off.
func TestRunGuardDropsUnswappedUpdate(t *testing.T) {
	e := newEnv(t)
	prev := binswap.For(e.live).Prev
	if err := os.Link(e.live, prev); err != nil {
		t.Fatal(err)
	}
	if err := updatestate.MkDir(e.stateDir); err != nil {
		t.Fatal(err)
	}
	now := e.clock.Now()
	e.writeJSON(pendingName, pendingFile{SchemaVersion: 1, From: v1, To: "v1.1.0", StartedAt: now, Deadline: now.Add(5 * time.Minute)})
	e.clock.Advance(24 * time.Hour)
	if err := RunGuard(GuardOptions{StateDir: e.stateDir, Executable: prev, Now: e.clock.Now}); err != nil {
		t.Fatal(err)
	}
	if p := e.pending(); p != nil {
		t.Fatalf("pending = %+v", p)
	}
	if e.state().failed("v1.1.0") {
		t.Error("an interrupted swap blamed the version")
	}
	e.assertLive(e.v1, "unchanged")
}

func TestRunGuardPastDeadline(t *testing.T) {
	e := newEnv(t)
	installV2(t, e, "v1.1.0")
	e.clock.Advance(6 * time.Minute)
	if err := RunGuard(GuardOptions{
		StateDir: e.stateDir, Executable: binswap.For(e.live).Prev, Now: e.clock.Now,
	}); err != nil {
		t.Fatal(err)
	}
	e.assertLive(e.v1, "restored by the guard")
}

func TestRunGuardRefusesOtherBinaries(t *testing.T) {
	if err := RunGuard(GuardOptions{Executable: filepath.Join(t.TempDir(), "zeroaggro-agent")}); err == nil {
		t.Fatal("the guard ran from a binary that is not <bin>.prev")
	}
}

func TestPowerLossStates(t *testing.T) {
	t.Run("pending_from_running", func(t *testing.T) {
		e := newEnv(t)
		now := e.clock.Now()
		e.writeJSON(pendingName, pendingFile{SchemaVersion: 1, From: v1, To: "v1.1.0", StartedAt: now, Deadline: now.Add(5 * time.Minute)})
		m := e.start(e.options(v1), nil)
		if p := e.pending(); p != nil {
			t.Fatalf("pending not dropped: %+v", p)
		}
		if e.state().failed("v1.1.0") {
			t.Error("an interrupted swap blamed the version")
		}
		assertStatus(t, m, protocol.UpdateStateIdle, "")
		e.assertLive(e.v1, "unchanged")
	})
	t.Run("stale_temp_files", func(t *testing.T) {
		e := newEnv(t)
		p := binswap.For(e.live)
		stale := []string{
			filepath.Join(e.binDir, ".zeroaggro-update-123"),
			filepath.Join(e.binDir, ".zeroaggro-probe-321"),
			p.Staged, p.Tmp,
			filepath.Join(e.stateDir, ".state.json.456"),
			filepath.Join(e.stateDir, ".pending.json.789"),
		}
		keep := []string{filepath.Join(e.binDir, "notes.txt"), p.Prev}
		if err := updatestate.MkDir(e.stateDir); err != nil {
			t.Fatal(err)
		}
		for _, f := range append(slices.Clone(stale), keep...) {
			if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		e.start(e.options(v1), nil)
		for _, f := range stale {
			if _, err := os.Stat(f); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s not swept: %v", f, err)
			}
		}
		for _, f := range keep {
			if _, err := os.Stat(f); err != nil {
				t.Errorf("%s removed: %v", f, err)
			}
		}
	})
}

func TestFailedVersionSkippedNewerInstalled(t *testing.T) {
	e := newEnv(t)
	e.writeJSON(stateName, stateFile{SchemaVersion: 1, FailedVersions: []string{"v1.1.0"}})
	e.publish("v1.1.0", nil)
	m := e.start(e.options(v1), nil)
	m.ReportHealthy()
	if _, restart := e.cycle(m); restart {
		t.Fatal("installed a failed version")
	}
	assertStatus(t, m, protocol.UpdateStateRolledBack, codeVersionFailed)
	e.assertLive(e.v1, "unchanged")

	v3 := e.publish("v1.2.0", nil)
	if _, restart := e.cycle(m); !restart {
		t.Fatalf("the newer version was not installed: %+v", m.Status())
	}
	e.assertLive(v3, "v1.2.0")
	m3 := e.start(e.options("v1.2.0"), nil)
	m3.ReportHealthy()
	if st := e.state(); len(st.FailedVersions) != 0 {
		t.Errorf("failed versions below the running one kept: %v", st.FailedVersions)
	}
}

func TestFailedVersionsCapped(t *testing.T) {
	var st stateFile
	for i := range maxFailedVersions + 3 {
		st.addFailed("v1.0." + string(rune('a'+i)))
	}
	if len(st.FailedVersions) != maxFailedVersions || st.FailedVersions[0] != "v1.0.d" {
		t.Fatalf("failed = %v", st.FailedVersions)
	}
}

func TestModeOffStillFinishesVerification(t *testing.T) {
	e := newEnv(t)
	installV2(t, e, "v1.1.0")
	o := e.options("v1.1.0")
	o.Config.Mode = protocol.UpdateModeOff
	m := e.start(o, nil)
	assertStatus(t, m, protocol.UpdateStateVerifying, "")
	m.ReportHealthy()
	assertStatus(t, m, protocol.UpdateStateOff, "")
	if p := e.pending(); p != nil {
		t.Fatalf("pending = %+v", p)
	}
	if n := e.rt.n.Load(); n != 2 { // the install's check and download only
		t.Errorf("%d feed requests, want 2", n)
	}
}

func TestStateDirNotWritable(t *testing.T) {
	e := newEnv(t)
	// A file where the state directory should be.
	if err := os.WriteFile(e.stateDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := e.start(e.options(v1), nil)
	assertStatus(t, m, protocol.UpdateStateError, codeStateDir)
	if got := issueKeys(t, m); !slices.Equal(got, []string{string(keyStateDir)}) {
		t.Errorf("issues = %v", got)
	}
	e.cycle(m)
	if n := e.rt.n.Load(); n != 0 {
		t.Errorf("%d feed requests without a state dir", n)
	}
}

func TestIssuesUnknownBeforePreflight(t *testing.T) {
	e := newEnv(t)
	m, err := New(e.options(v1))
	if err != nil {
		t.Fatal(err)
	}
	if got := issueKeys(t, m); got != nil {
		t.Fatalf("issues before Preflight: %v", got)
	}
}

func TestRunSchedule(t *testing.T) {
	e := newEnv(t)
	e.publish(v1, nil)
	m := e.start(e.options(v1), nil)
	fa := newFakeAfter()
	m.after = fa.after
	go m.Run(t.Context(), func() { t.Error("restart") })
	first := fa.next(t)
	if first.d < minStartupDelay || first.d > maxStartupDelay {
		t.Fatalf("startup delay %s", first.d)
	}
	first.fire()
	second := fa.next(t)
	if second.d < 6*time.Hour*8/10 || second.d > 6*time.Hour*12/10 {
		t.Fatalf("check interval %s, want 6h ±20%%", second.d)
	}
	assertStatus(t, m, protocol.UpdateStateUpToDate, "")
}

// TestRunWaitsAtLeastMinRecheck: a maintenance window opening sooner than
// minRecheck does not make Run check again sooner.
func TestRunWaitsAtLeastMinRecheck(t *testing.T) {
	w, err := updatepolicy.ParseWindow("12:01-13:00 UTC")
	if err != nil {
		t.Fatal(err)
	}
	e := newEnv(t)
	e.publish("v1.1.0", nil)
	e.clock.Advance(30 * time.Second) // the window opens in 30s
	o := e.options(v1)
	o.Config.Window = w
	m := e.start(o, nil)
	m.ReportHealthy()
	m.randN = func(int64) int64 { return 0 }
	fa := newFakeAfter()
	m.after = fa.after
	go m.Run(t.Context(), func() { t.Error("restart") })
	fa.next(t).fire()
	if second := fa.next(t); second.d != minRecheck {
		t.Fatalf("next check in %s, want %s", second.d, minRecheck)
	}
	assertStatus(t, m, protocol.UpdateStateDeferred, "")
}

func TestWireText(t *testing.T) {
	for _, tc := range []struct {
		in   string
		n    int
		want string
	}{
		{"plain", 10, "plain"},
		{"line\nbreak\x00", 20, "line\ufffdbreak\ufffd"},
		{"bad \xff utf8", 20, "bad \ufffd utf8"},
		{"abcdefgh", 5, "abcd\u2026"},
		{"abcde", 5, "abcde"},
	} {
		if got := wireText(tc.in, tc.n); got != tc.want {
			t.Errorf("wireText(%q, %d) = %q, want %q", tc.in, tc.n, got, tc.want)
		}
	}
}

func TestConcurrentUse(t *testing.T) {
	e := newEnv(t)
	e.publish(v1, nil)
	m := e.start(e.options(v1), nil)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 20 {
				m.ReportHealthy()
				_ = m.Status()
				_ = issueKeys(t, m)
			}
		})
	}
	wg.Go(func() {
		for range 3 {
			e.cycle(m)
		}
	})
	wg.Wait()
}

func TestNewValidates(t *testing.T) {
	e := newEnv(t)
	for name, mut := range map[string]func(*Options){
		"no_version":   func(o *Options) { o.Version = "" },
		"no_component": func(o *Options) { o.Component = "" },
		"cloud":        func(o *Options) { o.Component = update.ComponentCloud },
		"no_state_dir": func(o *Options) { o.Config.StateDir = "" },
		"relative_exe": func(o *Options) { o.Executable = "zeroaggro-agent" },
		"bad_mode":     func(o *Options) { o.Config.Mode = "sometimes" },
		"bad_channel":  func(o *Options) { o.Config.Channel = "beta" },
		"http_feed":    func(o *Options) { o.Config.FeedURL = "http://example.com/feed" },
	} {
		o := e.options(v1)
		mut(&o)
		if _, err := New(o); err == nil {
			t.Errorf("%s: New accepted it", name)
		}
	}
}

// fakeAfter hands Run's timers to the test.
type fakeAfter struct{ reqs chan afterReq }

type afterReq struct {
	d time.Duration
	c chan time.Time
}

func (r afterReq) fire() { r.c <- time.Time{} }

func newFakeAfter() *fakeAfter { return &fakeAfter{reqs: make(chan afterReq, 8)} }

func (f *fakeAfter) after(d time.Duration) <-chan time.Time {
	c := make(chan time.Time, 1)
	f.reqs <- afterReq{d, c}
	return c
}

func (f *fakeAfter) next(t *testing.T) afterReq {
	t.Helper()
	select {
	case r := <-f.reqs:
		return r
	case <-time.After(30 * time.Second):
		t.Fatal("Run set no timer")
		return afterReq{}
	}
}
