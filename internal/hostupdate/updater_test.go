package hostupdate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/updatepolicy"
	"github.com/zeroaggro/zeroaggro/internal/updatestate"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

func TestInstallHappyPath(t *testing.T) {
	e := newEnv(t)
	e.publish("v1.1.0", 'b')
	res := e.run()
	e.expect(res, OutcomeOK, protocol.UpdateStateUpToDate, "")
	if !res.Installed || res.Status.CurrentVersion != "v1.1.0" {
		t.Fatalf("result %+v", res)
	}
	want := []string{"inspect", "preflight", "ready", "backup", "pull " + testRepo + "@" + digest('b'), "switch " + testRepo + "@" + digest('b')}
	if got := e.rt.calls[:len(want)]; !slices.Equal(got, want) {
		t.Fatalf("calls %v, want them to start with %v", e.rt.calls, want)
	}
	if e.rt.runningDigest() != digest('b') {
		t.Fatal("the new image does not run")
	}
	st := e.state()
	if st.Installed == nil || st.Installed.Version != "v1.1.0" || st.Installed.Digest != digest('b') {
		t.Fatalf("installed %+v", st.Installed)
	}
	if e.pending() != nil {
		t.Fatal("pending.json left behind")
	}
	// The next run knows the release by its digest.
	e.rt.calls = nil
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateUpToDate, "")
	if e.rt.count("pull") != 0 || e.rt.count("backup") != 0 {
		t.Fatalf("an up-to-date run pulled or backed up: %v", e.rt.calls)
	}
}

func TestHealthNeedsAStablePeriod(t *testing.T) {
	e := newEnv(t)
	e.publish("v1.1.0", 'b')
	start := e.now
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateUpToDate, "")
	if waited := e.now.Sub(start); waited < stableFor {
		t.Fatalf("committed after %s, want at least %s of health", waited, stableFor)
	}
}

func TestNotifyAndOff(t *testing.T) {
	e := newEnv(t)
	e.cfg.Mode = protocol.UpdateModeNotify
	e.publish("v1.1.0", 'b')
	res := e.run()
	e.expect(res, OutcomeOK, protocol.UpdateStateAvailable, "")
	if res.Status.AvailableVersion != "v1.1.0" || e.rt.count("backup")+e.rt.count("pull")+e.rt.count("switch") != 0 {
		t.Fatalf("notify: %+v, calls %v", res.Status, e.rt.calls)
	}

	e.cfg.Mode = protocol.UpdateModeOff
	e.rt.calls = nil
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateOff, "")
	if len(e.rt.calls) != 0 {
		t.Fatalf("mode off touched the service: %v", e.rt.calls)
	}
}

func TestMaintenanceWindow(t *testing.T) {
	e := newEnv(t)
	w, err := updatepolicy.ParseWindow("Sat,Sun 02:00-04:00 UTC")
	if err != nil {
		t.Fatal(err)
	}
	e.cfg.Window = w
	e.publish("v1.1.0", 'b')
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateDeferred, "")
	if e.rt.count("backup") != 0 {
		t.Fatal("a deferred update ran the backup")
	}
	// Inside the window it installs.
	e.now = time.Date(2026, 12, 19, 2, 30, 0, 0, time.UTC) // Saturday
	res := e.run()
	e.expect(res, OutcomeOK, protocol.UpdateStateUpToDate, "")
	if !res.Installed {
		t.Fatal("not installed inside the window")
	}
}

func TestSecurityReleaseIgnoresTheWindow(t *testing.T) {
	e := newEnv(t)
	w, _ := updatepolicy.ParseWindow("Sat 02:00-03:00 UTC")
	e.cfg.Window = w
	e.rt.addImage('b', "v1.0.1", false)
	m := e.manifest("v1.0.1", 'b')
	m.SecurityForced = true
	e.feed.Publish(m)
	res := e.run()
	e.expect(res, OutcomeOK, protocol.UpdateStateUpToDate, "")
	if !res.Installed {
		t.Fatal("a security release waited for the window")
	}

	// In mode notify a security release still only notifies.
	e2 := newEnv(t)
	e2.cfg.Mode = protocol.UpdateModeNotify
	e2.rt.addImage('b', "v1.0.1", false)
	m2 := e2.manifest("v1.0.1", 'b')
	m2.SecurityForced = true
	e2.feed.Publish(m2)
	res = e2.run()
	e2.expect(res, OutcomeOK, protocol.UpdateStateAvailable, "")
	if !res.Status.SecurityForced {
		t.Error("security_forced not reported")
	}
}

func TestMajorOnlyNotifies(t *testing.T) {
	e := newEnv(t)
	e.publish("v2.0.0", 'b')
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateAvailable, "")
	if e.rt.count("pull") != 0 {
		t.Fatal("a new major was pulled")
	}
}

func TestBlockedByMinUpdateFrom(t *testing.T) {
	e := newEnv(t)
	e.rt.addImage('b', "v1.3.0", false)
	m := e.manifest("v1.3.0", 'b')
	m.MinUpdateFrom = "v1.2.0"
	e.feed.Publish(m)
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateBlocked, "")
}

func TestReplayDowngradeAndExpiryRefused(t *testing.T) {
	e := newEnv(t)
	e.cfg.Mode = protocol.UpdateModeNotify
	e.serial = 5
	e.publish("v1.2.0", 'c')
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateAvailable, "")

	// An older serial: a replay.
	e.serial = 4
	e.publish("v1.3.0", 'd')
	e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, "replay")

	// A newer serial with an older version: a downgrade.
	e.serial = 6
	e.publish("v1.1.0", 'b')
	e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, "downgrade")

	// An expired manifest (on a fresh host: on this one its old issued_at
	// is a replay already).
	fresh := newEnv(t)
	m := fresh.manifest("v1.4.0", 'e')
	m.IssuedAt, m.ExpiresAt = fresh.now.Add(-40*24*time.Hour), fresh.now.Add(-10*24*time.Hour)
	fresh.feed.Publish(m)
	fresh.expect(fresh.run(), OutcomeFailed, protocol.UpdateStateError, "expired")
	if fresh.rt.count("pull") != 0 {
		t.Fatal("an expired manifest was installed")
	}

	// A manifest signed by another key.
	other := newEnv(t)
	other.serial = 8
	other.publish("v1.5.0", 'f')
	e.cfg.FeedURL = other.feed.BaseURL()
	res := Run(t.Context(), Options{Config: e.cfg, Runtime: e.rt, Keys: e.feed.Keys(), HTTPClient: other.feed.HTTPClient(),
		Now: func() time.Time { return e.now }})
	e.expect(res, OutcomeFailed, protocol.UpdateStateError, "invalid_signature")

	if e.rt.count("pull")+e.rt.count("backup")+e.rt.count("switch") != 0 {
		t.Fatalf("a refused manifest reached the service: %v", e.rt.calls)
	}
	if got := e.state().Channels[update.ChannelStable].LastVersion; got != "v1.2.0" {
		t.Fatalf("state moved to %s", got)
	}
}

func TestNoTrustedKeys(t *testing.T) {
	e := newEnv(t)
	res := Run(t.Context(), Options{Config: e.cfg, Runtime: e.rt, Keys: []update.PublicKey{}, Now: func() time.Time { return e.now }})
	e.expect(res, OutcomeFailed, protocol.UpdateStateError, codeNoTrustedKeys)
}

func TestWrongRepositoryRefused(t *testing.T) {
	e := newEnv(t)
	e.rt.addImage('b', "v1.1.0", false)
	m := e.manifest("v1.1.0", 'b')
	m.Images[0].Repository = "git.example.com/mallory/zeroaggro-cloud"
	e.feed.Publish(m)
	e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeRepositoryMismatch)
	if e.rt.count("pull") != 0 {
		t.Fatal("pulled from another repository")
	}

	// The private cloud image omits the repository: the configured one
	// is used.
	e2 := newEnv(t)
	e2.rt.addImage('b', "v1.1.0", false)
	m2 := e2.manifest("v1.1.0", 'b')
	m2.Images[0].Repository = ""
	e2.feed.Publish(m2)
	if res := e2.run(); !res.Installed {
		t.Fatalf("an image without repository was not installed: %+v", res.Status)
	}

	// A manifest without this component's image.
	e3 := newEnv(t)
	m3 := e3.manifest("v1.1.0", 'b')
	m3.Images[0].Component = update.ComponentRelay
	e3.feed.Publish(m3)
	e3.expect(e3.run(), OutcomeFailed, protocol.UpdateStateError, codeNoImage)
}

func TestRollbackUnsafeNotInstalled(t *testing.T) {
	e := newEnv(t)
	e.rt.addImage('b', "v1.2.0", false)
	m := e.manifest("v1.2.0", 'b')
	m.Images[0].RollbackFloor = "v1.1.0"
	e.feed.Publish(m)
	res := e.run()
	e.expect(res, OutcomeOK, protocol.UpdateStateAvailable, codeRollbackUnsafeUnconfigured)
	if e.rt.count("backup")+e.rt.count("pull")+e.rt.count("switch")+e.rt.count("stop") != 0 {
		t.Fatalf("a rollback-unsafe release was installed: %v", e.rt.calls)
	}

	// A floor at or below the running version is safe.
	e2 := newEnv(t)
	e2.rt.addImage('b', "v1.2.0", false)
	m2 := e2.manifest("v1.2.0", 'b')
	m2.Images[0].RollbackFloor = "v1.0.0"
	e2.feed.Publish(m2)
	if res := e2.run(); !res.Installed {
		t.Fatalf("a rollback-safe release was not installed: %+v", res.Status)
	}
}

func TestUnhealthyRollsBackAndBlamesForever(t *testing.T) {
	for name, breakIt := range map[string]func(*fakeImage){
		"never ready":    func(im *fakeImage) { im.ready = "" },
		"restarts":       func(im *fakeImage) { im.crashing = true },
		"wrong role":     func(im *fakeImage) { im.ready = "standby" },
		"switch refused": nil,
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.publish("v1.1.0", 'b')
			if breakIt != nil {
				breakIt(e.rt.images[digest('b')])
			} else {
				e.rt.failSwitch = errors.New("compose: image broken")
			}
			res := e.run()
			code := codeUnhealthy
			if breakIt == nil {
				code = codeSwitchFailed
			}
			e.expect(res, OutcomeRolledBack, protocol.UpdateStateRolledBack, code)
			if res.Status.RolledBackFrom != "v1.1.0" || res.Status.CurrentVersion != "v1.0.0" {
				t.Fatalf("status %+v", res.Status)
			}
			if e.rt.runningDigest() != digest('a') {
				t.Fatal("the previous image does not run")
			}
			if e.rt.count("switch "+testRepo+"@"+digest('a')) != 1 {
				t.Fatalf("not restored by digest: %v", e.rt.calls)
			}
			st := e.state()
			if !slices.Equal(st.FailedVersions, []string{"v1.1.0"}) || st.LastRollback == nil || e.pending() != nil {
				t.Fatalf("state %+v pending %+v", st, e.pending())
			}

			// Never retried, also when offered again...
			e.rt.calls = nil
			e.expect(e.run(), OutcomeOK, protocol.UpdateStateRolledBack, codeVersionFailed)
			if e.rt.count("pull")+e.rt.count("backup") != 0 {
				t.Fatalf("a failed version was retried: %v", e.rt.calls)
			}
			// ...but a newer release is installed.
			e.publish("v1.1.1", 'c')
			if res := e.run(); !res.Installed {
				t.Fatalf("the next release was not installed: %+v", res.Status)
			}
			if st := e.state(); len(st.FailedVersions) != 0 || st.LastRollback != nil {
				t.Fatalf("after a good update: %+v", st)
			}
		})
	}
}

func TestRollbackFailedKeepsRetryingTheRestore(t *testing.T) {
	e := newEnv(t)
	e.publish("v1.1.0", 'b')
	e.rt.images[digest('b')].ready = ""
	// The old image's containers keep restarting: the restore cannot
	// become healthy.
	old := e.rt.images[digest('a')]
	old.crashing = true
	e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeRollbackFailed)
	if e.pending() == nil {
		t.Fatal("pending.json removed after a failed rollback")
	}
	if !slices.Equal(e.state().FailedVersions, []string{"v1.1.0"}) {
		t.Fatal("the failed version was not blamed before the restore")
	}
	// Nothing new is installed while the restore fails; each run retries it.
	e.publish("v1.1.1", 'c')
	e.rt.calls = nil
	e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeRollbackFailed)
	if e.rt.count("pull "+testRepo+"@"+digest('c')) != 0 || e.rt.count("switch "+testRepo+"@"+digest('a')) != 1 {
		t.Fatalf("calls %v", e.rt.calls)
	}
	// Once the old version runs again, the restore completes.
	old.crashing = false
	e.expect(e.run(), OutcomeRolledBack, protocol.UpdateStateRolledBack, codeUnhealthy)
	if e.pending() != nil || e.rt.runningDigest() != digest('a') {
		t.Fatal("not restored")
	}
}

func TestCrashAtEachStepSettles(t *testing.T) {
	type want struct {
		outcome   Outcome
		installed bool
		running   byte
		failed    []string
	}
	for _, tc := range []struct {
		step    string
		healthy bool
		want    want
	}{
		// Before pending.json: nothing to settle; the next run installs.
		{"backup", true, want{OutcomeOK, true, 'b', nil}},
		{"pull", true, want{OutcomeOK, true, 'b', nil}},
		// pending.json written, switch not done: the previous digest is
		// restored, nothing blamed.
		{"switch", true, want{OutcomeOK, false, 'a', nil}},
		// Switched: the new version is checked and committed...
		{"switched", true, want{OutcomeOK, true, 'b', nil}},
		{"ready", true, want{OutcomeOK, true, 'b', nil}},
		// ...or, when unhealthy, rolled back and blamed.
		{"switched", false, want{OutcomeRolledBack, false, 'a', []string{"v1.1.0"}}},
		// Died while restoring: blamed already, the restore finishes.
		{"restore", false, want{OutcomeRolledBack, false, 'a', []string{"v1.1.0"}}},
	} {
		name := tc.step
		if !tc.healthy {
			name += "/unhealthy"
		}
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.publish("v1.1.0", 'b')
			if !tc.healthy {
				e.rt.images[digest('b')].ready = ""
			}
			e.rt.crashAt = tc.step
			e.runCrash()

			res := e.run()
			if res.Outcome != tc.want.outcome || res.Installed != tc.want.installed {
				t.Fatalf("settling run: %s installed=%v %+v, want %s installed=%v (calls %v)",
					res.Outcome, res.Installed, res.Status, tc.want.outcome, tc.want.installed, e.rt.calls)
			}
			if got := e.rt.runningDigest(); got != digest(tc.want.running) {
				t.Fatalf("runs %s, want digest %c", got, tc.want.running)
			}
			if e.pending() != nil {
				t.Fatal("pending.json left after settling")
			}
			if st := e.state(); !slices.Equal(st.FailedVersions, tc.want.failed) && !(len(st.FailedVersions) == 0 && tc.want.failed == nil) {
				t.Fatalf("failed versions %v, want %v", st.FailedVersions, tc.want.failed)
			}
			if tc.step == "switch" {
				// The interrupted install was not blamed: the next run
				// installs it.
				if res := e.run(); !res.Installed {
					t.Fatalf("the interrupted version was not installed later: %+v", res.Status)
				}
			}
		})
	}
}

func TestLockContention(t *testing.T) {
	e := newEnv(t)
	e.publish("v1.1.0", 'b')
	release := holdLock(t, e.cfg.StateDir)
	res := e.run()
	release()
	if res.Outcome != OutcomeBusy || len(e.rt.calls) != 0 {
		t.Fatalf("contended run: %s, calls %v", res.Outcome, e.rt.calls)
	}
	if res := e.run(); !res.Installed {
		t.Fatalf("after the lock was released: %+v", res.Status)
	}
}

func TestCurrentRelease(t *testing.T) {
	// The running image carries no digest of the configured repository:
	// it could not be restored, so nothing is installed.
	e := newEnv(t)
	e.rt.container.RepoDigests = []string{"docker.io/library/other@" + digest('a')}
	e.publish("v1.1.0", 'b')
	e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeUnknownImage)

	// A version label that does not parse.
	e = newEnv(t)
	e.rt.container.Version = "1.0"
	e.publish("v1.1.0", 'b')
	e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeUnknownVersion)

	// A development build is never replaced.
	e = newEnv(t)
	e.rt.container.Version = "dev"
	e.publish("v1.1.0", 'b')
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateUpToDate, "")

	// No container at all.
	e = newEnv(t)
	e.rt.container = nil
	e.publish("v1.1.0", 'b')
	e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeNoContainer)

	// The running digest is the manifest's: adopted as installed, whatever
	// the label says.
	e = newEnv(t)
	e.rt.container.Version = ""
	e.serial = 1
	m := e.manifest("v1.0.0", 'a')
	e.feed.Publish(m)
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateUpToDate, "")
	if in := e.state().Installed; in == nil || in.Version != "v1.0.0" || in.Digest != digest('a') {
		t.Fatalf("not adopted: %+v", in)
	}
}

func TestNotReadyOrFailingStepsKeepTheRunningVersion(t *testing.T) {
	for name, tc := range map[string]struct {
		setup func(*env)
		code  string
	}{
		"not ready":                      {func(e *env) { e.rt.images[digest('a')].ready = "" }, codeNotReady},
		"no readiness endpoint":          {func(e *env) { e.rt.images[digest('a')].ready = "404" }, codeReadinessNotFound},
		"backup":                         {func(e *env) { e.rt.failBackup = errors.New("pg_dump failed") }, codeBackupFailed},
		"pull":                           {func(e *env) { e.rt.failPull = errors.New("registry down") }, codePullFailed},
		"unknown tag":                    {func(e *env) { delete(e.rt.images, digest('b')) }, codePullFailed},
		"standby config, active service": {func(e *env) { e.cfg.ReadinessStatus = "standby" }, codeReadinessMismatch},
		"active config, standby service": {func(e *env) { e.rt.images[digest('a')].ready = "standby" }, codeReadinessMismatch},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.publish("v1.1.0", 'b')
			tc.setup(e)
			e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, tc.code)
			if e.rt.count("switch") != 0 || e.pending() != nil || len(e.state().FailedVersions) != 0 ||
				(tc.code == codeReadinessMismatch && e.rt.count("backup") != 0) {
				t.Fatalf("calls %v", e.rt.calls)
			}
		})
	}
}

func TestCorruptStateStopsUpdates(t *testing.T) {
	e := newEnv(t)
	e.publish("v1.1.0", 'b')
	if err := updatestate.EnsureDir(e.cfg.StateDir); err != nil {
		t.Fatal(err)
	}
	if err := saveState(e.cfg.StateDir, stateFile{Component: update.ComponentRelay}); err != nil {
		t.Fatal(err)
	}
	e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeStateCorrupt)
	if len(e.rt.calls) != 0 {
		t.Fatalf("calls %v", e.rt.calls)
	}
}

// A host check that fails before the install starts nothing: no backup,
// pull, pending record or blame, run after run.
func TestPreflightFailureChangesNothing(t *testing.T) {
	e := newEnv(t)
	e.publish("v1.1.0", 'b')
	e.rt.failPreflight = codedError{codeComposeInsecure, errors.New("compose file is group-writable")}
	for range 2 {
		e.rt.calls = nil
		e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeComposeInsecure)
		if e.rt.count("ready")+e.rt.count("backup")+e.rt.count("pull")+e.rt.count("switch") != 0 {
			t.Fatalf("calls %v", e.rt.calls)
		}
		if e.pending() != nil || len(e.state().FailedVersions) != 0 {
			t.Fatal("a preflight failure left a pending record or blamed the version")
		}
	}
	e.rt.failPreflight = errors.New("odd")
	e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codePreflightFailed)
	e.rt.failPreflight = nil
	if res := e.run(); !res.Installed {
		t.Fatalf("not installed once the host is fixed: %+v", res.Status)
	}
}

// A Switch that fails before it changes anything (ErrNotSwitched) drops
// the pending record and blames nothing, also when it keeps failing.
func TestSwitchThatChangedNothingDoesNotBlame(t *testing.T) {
	e := newEnv(t)
	e.publish("v1.1.0", 'b')
	e.rt.failSwitchBefore = codedError{codeComposeInsecure, errors.New("env file is world-writable")}
	for range 2 {
		e.rt.calls = nil
		e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeComposeInsecure)
		if e.pending() != nil || len(e.state().FailedVersions) != 0 || e.state().LastRollback != nil {
			t.Fatalf("pending %+v state %+v", e.pending(), e.state())
		}
		if e.rt.runningDigest() != digest('a') || e.rt.count("switch") != 1 {
			t.Fatalf("calls %v", e.rt.calls)
		}
	}
	e.rt.failSwitchBefore = nil
	if res := e.run(); !res.Installed {
		t.Fatalf("not installed once the host is fixed: %+v", res.Status)
	}
}

// A switch that ran out of time may have left Compose halfway: the
// pending record stays, nothing is blamed, and the next run settles it by
// what runs.
func TestSwitchTimeoutLeavesPendingWithoutBlame(t *testing.T) {
	e := newEnv(t)
	e.publish("v1.1.0", 'b')
	e.rt.failSwitch = fmt.Errorf("docker compose up: signal: killed (%w)", context.DeadlineExceeded)
	e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeSwitchFailed)
	if e.pending() == nil || len(e.state().FailedVersions) != 0 {
		t.Fatalf("pending %+v state %+v", e.pending(), e.state())
	}
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateIdle, "")
	if e.pending() != nil || e.rt.runningDigest() != digest('a') || len(e.state().FailedVersions) != 0 {
		t.Fatal("not settled without blame")
	}
	if res := e.run(); !res.Installed {
		t.Fatalf("not installed later: %+v", res.Status)
	}
}

// Once pending.json is written, a stop request (ctx cancelled) no longer
// cuts the run short: the switch and the health check finish.
func TestCancelAfterPendingFinishesTheInstall(t *testing.T) {
	for _, at := range []string{"switch", "verify"} {
		t.Run(at, func(t *testing.T) {
			e := newEnv(t)
			e.publish("v1.1.0", 'b')
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			e.ctx = ctx
			if at == "switch" {
				e.rt.onSwitch = cancel
			} else {
				e.rt.onReady = cancel
			}
			res := e.run()
			e.expect(res, OutcomeOK, protocol.UpdateStateUpToDate, "")
			if !res.Installed || ctx.Err() == nil || e.pending() != nil {
				t.Fatalf("installed=%v ctx=%v pending=%+v", res.Installed, ctx.Err(), e.pending())
			}
		})
	}
	// Before pending.json, a stop request ends the run without a switch.
	e := newEnv(t)
	e.publish("v1.1.0", 'b')
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	e.ctx = ctx
	res := e.run()
	if res.Outcome != OutcomeFailed || e.rt.count("switch") != 0 || e.pending() != nil {
		t.Fatalf("cancelled run: %+v calls %v", res, e.rt.calls)
	}
}

// Settling a pending update whose service has no container restores the
// previous digest without blaming the new version; a third image is
// blamed as interrupted.
func TestSettleNoContainerOrThirdImage(t *testing.T) {
	e := newEnv(t)
	e.publish("v1.1.0", 'b')
	e.rt.crashAt = "switch"
	e.runCrash()
	e.rt.container = nil
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateIdle, "")
	if e.rt.runningDigest() != digest('a') || e.pending() != nil || len(e.state().FailedVersions) != 0 {
		t.Fatalf("no container: runs %s, pending %+v, state %+v", e.rt.runningDigest(), e.pending(), e.state())
	}
	if res := e.run(); !res.Installed {
		t.Fatalf("not installed later: %+v", res.Status)
	}

	e = newEnv(t)
	e.publish("v1.1.0", 'b')
	e.rt.crashAt = "switch"
	e.runCrash()
	e.rt.addImage('d', "v0.9.0", true)
	e.rt.start(digest('d'))
	e.expect(e.run(), OutcomeRolledBack, protocol.UpdateStateRolledBack, codeUnhealthy)
	st := e.state()
	if e.rt.runningDigest() != digest('a') || e.pending() != nil || !slices.Equal(st.FailedVersions, []string{"v1.1.0"}) ||
		st.LastRollback == nil || st.LastRollback.Reason != reasonInterrupted {
		t.Fatalf("third image: runs %s, state %+v", e.rt.runningDigest(), st)
	}
}

// Restarts a container had before the switch do not make it unhealthy;
// only new ones do.
func TestHistoricRestartsAreNotUnhealthy(t *testing.T) {
	// The switch never took effect; the settling restore keeps the old
	// container, which restarted before.
	e := newEnv(t)
	e.rt.container.RestartCount = 3
	e.publish("v1.1.0", 'b')
	e.rt.crashAt = "switch"
	e.runCrash()
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateIdle, "")

	// A rollback after a refused switch keeps the old container too.
	e = newEnv(t)
	e.rt.container.RestartCount = 3
	e.publish("v1.1.0", 'b')
	e.rt.failSwitch = errors.New("compose: image broken")
	e.expect(e.run(), OutcomeRolledBack, protocol.UpdateStateRolledBack, codeSwitchFailed)
	if e.rt.count("switch "+testRepo+"@"+digest('a')) != 1 || e.rt.container.RestartCount != 3 {
		t.Fatalf("calls %v, container %+v", e.rt.calls, e.rt.container)
	}
}

// The restore makes sure the previous image is present, pulling it by
// digest when it was removed, and refuses an image other than the one
// that ran.
func TestRestorePullsThePreviousImage(t *testing.T) {
	e := newEnv(t)
	e.publish("v1.1.0", 'b')
	e.rt.images[digest('b')].ready = ""
	e.rt.onSwitch = func() { // pruned while the new version runs
		if e.rt.switches == 0 {
			e.rt.images[digest('a')].pulled = false
		}
	}
	e.expect(e.run(), OutcomeRolledBack, protocol.UpdateStateRolledBack, codeUnhealthy)
	if e.rt.count("pull "+testRepo+"@"+digest('a')) != 1 || e.rt.runningDigest() != digest('a') {
		t.Fatalf("calls %v", e.rt.calls)
	}

	e = newEnv(t)
	e.publish("v1.1.0", 'b')
	e.rt.images[digest('b')].ready = ""
	e.rt.pullIDs = map[string]string{digest('a'): imageID('e')}
	e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeRollbackFailed)
	if e.rt.count("switch "+testRepo+"@"+digest('a')) != 0 || e.pending() == nil {
		t.Fatalf("restored another image: calls %v", e.rt.calls)
	}
}

// A compose up that succeeds but leaves the previous image running (the
// compose files name the image some other way) restores the previous
// digest without blaming the new version.
func TestSwitchWithoutEffectDoesNotBlame(t *testing.T) {
	e := newEnv(t)
	e.rt.container.RestartCount = 2
	e.publish("v1.1.0", 'b')
	e.rt.noEffect = true
	for range 2 {
		e.rt.calls = nil
		e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeSwitchNoEffect)
		st := e.state()
		if e.pending() != nil || len(st.FailedVersions) != 0 || st.LastRollback != nil {
			t.Fatalf("pending %+v state %+v", e.pending(), st)
		}
		if e.rt.runningDigest() != digest('a') || e.rt.count("switch "+testRepo+"@"+digest('a')) != 1 {
			t.Fatalf("calls %v", e.rt.calls)
		}
	}
	e.rt.noEffect = false
	if res := e.run(); !res.Installed {
		t.Fatalf("not installed once compose takes effect: %+v", res.Status)
	}
}

// An Inspect error in the health check breaks the stable period like a
// readiness error: the 30 s start again after it.
func TestInspectErrorRestartsTheStablePeriod(t *testing.T) {
	e := newEnv(t)
	e.publish("v1.1.0", 'b')
	var switchedAt, failedAt time.Time
	e.rt.onSwitch = func() { switchedAt = e.now }
	e.rt.onInspect = func() error {
		if !switchedAt.IsZero() && failedAt.IsZero() && e.now.Sub(switchedAt) >= 20*time.Second {
			failedAt = e.now
			return errors.New("Cannot connect to the Docker daemon")
		}
		return nil
	}
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateUpToDate, "")
	if failedAt.IsZero() {
		t.Fatal("the inspect error was not injected")
	}
	if held := e.now.Sub(failedAt); held < stableFor {
		t.Fatalf("committed %s after an inspect error, want at least %s", held, stableFor)
	}
}
