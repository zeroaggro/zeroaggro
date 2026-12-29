//go:build unix

// The updater runs only on Linux, and these tests need its file trust
// checks (owner and mode), which Windows temp files do not pass.

package hostupdate

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/binswap"
	"github.com/zeroaggro/zeroaggro/internal/updatepolicy"
	"github.com/zeroaggro/zeroaggro/internal/updatestate"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
	"github.com/zeroaggro/zeroaggro/pkg/update/updatetest"
)

// The fake updater binaries are text: "updater <version>[ <behaviour>]".
// The fake self-check (selfEnv.fakeSelfCheck) reads the staged file and
// runs the real SelfCheck as that version: "broken" fails it, "hang" never
// finishes, "wrongkeys" trusts other release keys than the feed's.
func binary(version string, behaviour ...string) []byte {
	return []byte(strings.Join(append([]string{"updater", version}, behaviour...), " "))
}

// fakeSelfCheck is SelfOptions.RunCheck: the staged binary's -self-check
// in-process. The command line must be the fixed one.
func (e *selfEnv) fakeSelfCheck(ctx context.Context, path string, args []string) ([]byte, error) {
	want := []string{"-self-check", "-config", e.self.ConfigPath, "-envelope", filepath.Join(e.self.StateDir, selfStagingName, selfEnvelopeName)}
	if !slices.Equal(args, want) {
		return nil, fmt.Errorf("self-check args %q, want %q", args, want)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	f := strings.Fields(string(b))
	if len(f) < 2 || f[0] != "updater" {
		return nil, errors.New("not an updater")
	}
	keys := e.feed.Keys()
	switch {
	case strings.Contains(string(b), "broken"):
		return []byte("config: bad\n"), errors.New("exit status 1")
	case strings.Contains(string(b), "hang"):
		<-ctx.Done()
		return nil, ctx.Err()
	case strings.Contains(string(b), "wrongkeys"):
		keys = e.otherKeys
	}
	if err := SelfCheck(SelfCheckOptions{
		ConfigPath: args[2], ConfigDir: e.self.ConfigDir, Envelope: args[4], StateDir: e.self.StateDir,
		Keys: keys, Version: f[1], Executable: path, Now: func() time.Time { return e.now },
	}); err != nil {
		return nil, fmt.Errorf("exit status 1: %w", err)
	}
	return []byte(SelfCheckLine(f[1])), nil
}

// selfEnv is a host whose updater v1.0.0 is installed at bin; the service
// is in notify mode, so a run changes only the updater. Its config is on
// disk in the host's config directory, as the self-check loads it.
type selfEnv struct {
	*env
	bin string
	// otherKeys are release keys that did not sign the feed.
	otherKeys []update.PublicKey
}

func newSelfEnv(t *testing.T) *selfEnv {
	t.Helper()
	e := &selfEnv{env: newEnv(t), otherKeys: updatetest.New(t).Keys()}
	e.cfg.Mode = protocol.UpdateModeNotify
	e.cfg.SelfUpdate = protocol.UpdateModeAuto
	dir := t.TempDir()
	e.bin = filepath.Join(dir, "bin", "zeroaggro-updater")
	if err := os.MkdirAll(filepath.Dir(e.bin), 0o755); err != nil {
		t.Fatal(err)
	}
	writeBinary(t, e.bin, binary("v1.0.0"))
	cfgDir := filepath.Join(dir, "etc")
	if err := os.Mkdir(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	e.self = &SelfOptions{
		Binary: e.bin, StateDir: filepath.Join(dir, "self"), Executable: e.bin,
		Version: "v1.0.0", ConfigPath: e.writeConfig(cfgDir, "updater.yaml"), ConfigDir: cfgDir, Guarded: true,
	}
	e.self.RunCheck = e.fakeSelfCheck
	return e
}

// writeConfig writes this instance's config (channel, feed, state_dir) as
// name in dir and returns its path.
func (e *selfEnv) writeConfig(dir, name string) string {
	e.t.Helper()
	return e.writeConfigAt(dir, name, e.cfg.StateDir)
}

// writeConfigAt is writeConfig with another instance's state_dir.
func (e *selfEnv) writeConfigAt(dir, name, stateDir string) string {
	e.t.Helper()
	cfg := withoutReport(e.t, "report:\n  disabled: true\n")
	for old, repl := range map[string]string{
		"channel: edge":                         "channel: " + string(e.cfg.Channel),
		"feed_url: https://feed.example.com/v1": "feed_url: " + e.feed.BaseURL(),
		"state_dir: /var/lib/zeroaggro-updater": "state_dir: " + stateDir,
	} {
		if !strings.Contains(cfg, old) {
			e.t.Fatalf("fixture lacks %q", old)
		}
		cfg = strings.Replace(cfg, old, repl, 1)
	}
	path := filepath.Join(dir, name)
	writeSecret(e.t, path, cfg)
	return path
}

func writeSecret(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeBinary(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

// release publishes version with the cloud image digest(c) and the
// updater binary data for this platform.
func (e *selfEnv) release(version string, c byte, data []byte, edit ...func(*update.Manifest)) update.Manifest {
	e.t.Helper()
	if _, ok := e.rt.images[digest(c)]; !ok {
		e.rt.addImage(c, version, false)
	}
	m := e.manifest(version, c)
	a := e.feed.AddArtifact("zeroaggro-updater_"+version+"_"+runtime.GOOS+"_"+runtime.GOARCH, data)
	a.Component, a.OS, a.Arch = update.ComponentUpdater, runtime.GOOS, runtime.GOARCH
	m.Tools = []update.Artifact{a}
	for _, f := range edit {
		f(&m)
	}
	e.feed.Publish(m)
	return m
}

// runAs runs as the updater version whose process started from exe.
func (e *selfEnv) runAs(version, exe string) Result {
	e.t.Helper()
	e.self.Version, e.self.Executable = version, exe
	return e.run()
}

func (e *selfEnv) guard() GuardResult { e.t.Helper(); return e.guardAt("") }

// guardAt is the guard of the unit start with INVOCATION_ID id.
func (e *selfEnv) guardAt(id string) GuardResult {
	e.t.Helper()
	res, err := SelfGuard(GuardOptions{
		Executable: binswap.For(e.bin).Prev, Binary: e.bin, StateDir: e.self.StateDir,
		InvocationID: id, Now: func() time.Time { return e.now },
	})
	if err != nil {
		e.t.Fatalf("guard: %v", err)
	}
	return res
}

func (e *selfEnv) expectSelf(res Result, state protocol.UpdateState, code string) {
	e.t.Helper()
	s := res.Status.Self
	if s == nil || s.State != state || s.LastError != code {
		e.t.Fatalf("self status %+v, want %s/%q", s, state, code)
	}
	var st Status
	if ok, err := updatestate.ReadJSON(filepath.Join(e.cfg.StateDir, statusName), maxStateFile, &st); !ok || err != nil ||
		st.Self == nil || *st.Self != *s {
		e.t.Fatalf("status.json self_update %+v (ok=%v err=%v), want %+v", st.Self, ok, err, s)
	}
}

func (e *selfEnv) live() string { return string(readFile(e.t, e.bin)) }

func (e *selfEnv) selfPending() *selfPending {
	e.t.Helper()
	p, err := loadSelfPending(e.self.StateDir)
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *selfEnv) selfState() selfState {
	e.t.Helper()
	st, err := loadSelfState(e.self.StateDir)
	if err != nil {
		e.t.Fatal(err)
	}
	return st
}

// expectNoLeftovers checks that no staged or temp file stays next to the
// binary or in the staging directory.
func (e *selfEnv) expectNoLeftovers() {
	e.t.Helper()
	p := binswap.For(e.bin)
	for _, f := range []string{p.Staged, p.Tmp} {
		if _, err := os.Lstat(f); !errors.Is(err, os.ErrNotExist) {
			e.t.Fatalf("%s left behind (%v)", f, err)
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(e.self.StateDir, selfStagingName)); len(entries) != 0 {
		e.t.Fatalf("staging holds %d files", len(entries))
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func sha(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

// TestSelfUpdateInstallsAndCommits: a newer updater in tools[] is
// installed over the binary with the old one kept as .prev; the guard
// counts the next start, and the new binary's completed run commits it.
func TestSelfUpdateInstallsAndCommits(t *testing.T) {
	e := newSelfEnv(t)
	e.release("v1.1.0", 'b', binary("v1.1.0"))
	res := e.run()
	// The service is only notified; the updater is swapped.
	e.expect(res, OutcomeOK, protocol.UpdateStateAvailable, "")
	e.expectSelf(res, protocol.UpdateStateVerifying, "")
	if res.Status.Self.AvailableVersion != "v1.1.0" || res.Status.Self.CurrentVersion != "v1.0.0" {
		t.Fatalf("self status %+v", res.Status.Self)
	}
	if e.live() != "updater v1.1.0" || string(readFile(t, binswap.For(e.bin).Prev)) != "updater v1.0.0" {
		t.Fatalf("live %q", e.live())
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(e.bin); fi.Mode().Perm() != 0o755 {
			t.Fatalf("new binary mode %v", fi.Mode().Perm())
		}
	}
	p := e.selfPending()
	if p == nil || p.FromVersion != "v1.0.0" || p.ToVersion != "v1.1.0" || p.Starts != 0 ||
		p.FromSHA256 != sha(binary("v1.0.0")) || p.ToSHA256 != sha(binary("v1.1.0")) {
		t.Fatalf("self-pending %+v", p)
	}
	e.expectNoLeftovers()

	// The next unit start: the guard (the old binary) counts it, and the new
	// binary completes its run.
	if got := e.guard(); got != GuardCounted {
		t.Fatalf("guard %s", got)
	}
	res = e.runAs("v1.1.0", e.bin)
	e.expectSelf(res, protocol.UpdateStateUpToDate, "")
	if e.selfPending() != nil {
		t.Fatal("self-pending left after the commit")
	}
	if in := e.selfState().Installed; in == nil || in.Version != "v1.1.0" || in.SHA256 != sha(binary("v1.1.0")) {
		t.Fatalf("installed %+v", in)
	}
	// Committed: the guard has nothing to watch, and the next run is up to
	// date without a download.
	if got := e.guard(); got != GuardNothing {
		t.Fatalf("guard after the commit: %s", got)
	}
	e.expectSelf(e.runAs("v1.1.0", e.bin), protocol.UpdateStateUpToDate, "")
}

// TestSelfUpdateOldFeed: a feed from before tools[] (or without an updater
// for this platform) tells nothing and changes nothing.
func TestSelfUpdateOldFeed(t *testing.T) {
	e := newSelfEnv(t)
	e.publish("v1.1.0", 'b')
	res := e.run()
	e.expect(res, OutcomeOK, protocol.UpdateStateAvailable, "")
	e.expectSelf(res, protocol.UpdateStateIdle, "")
	if e.live() != "updater v1.0.0" || e.selfPending() != nil {
		t.Fatal("the binary changed")
	}
	// Another platform's updater only.
	e.release("v1.2.0", 'c', binary("v1.2.0"), func(m *update.Manifest) { m.Tools[0].Arch = "otherarch" })
	e.expectSelf(e.run(), protocol.UpdateStateIdle, "")
	if e.live() != "updater v1.0.0" {
		t.Fatal("the binary changed")
	}
}

// TestSelfUpdateTamperedBinaryRefused: bytes that do not match the signed
// size or hash never replace the binary and blame nothing.
func TestSelfUpdateTamperedBinaryRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*update.Manifest)
		code string
	}{
		{"hash", func(m *update.Manifest) { m.Tools[0].SHA256 = sha(binary("v1.1.1")) }, codeSelfHashMismatch},
		{"size", func(m *update.Manifest) { m.Tools[0].Size++ }, codeSelfSizeMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newSelfEnv(t)
			e.release("v1.1.0", 'b', binary("v1.1.0"), tc.edit)
			e.expectSelf(e.run(), protocol.UpdateStateError, tc.code)
			if e.live() != "updater v1.0.0" || e.selfPending() != nil || len(e.selfState().FailedVersions) != 0 {
				t.Fatal("a tampered binary changed something")
			}
			if _, err := os.Lstat(binswap.For(e.bin).Prev); !errors.Is(err, os.ErrNotExist) {
				t.Fatal(".prev written for a refused binary")
			}
			e.expectNoLeftovers()
		})
	}
}

// TestSelfCheckFailureBlames: a binary that fails its self-check (or
// prints another version, or hangs) is never swapped in and never tried
// again.
func TestSelfCheckFailureBlames(t *testing.T) {
	selfCheckTimeout = 200 * time.Millisecond
	t.Cleanup(func() { selfCheckTimeout = 30 * time.Second })
	for _, tc := range []struct {
		name string
		data []byte
		code string
	}{
		{"broken", binary("v1.1.0", "broken"), codeSelfCheckFailed},
		{"wrong version", binary("v1.0.9"), codeSelfCheckFailed},
		{"hangs", binary("v1.1.0", "hang"), codeSelfCheckTimeout},
		// It trusts other release keys, so it would reject every feed.
		{"rejects the feed", binary("v1.1.0", "wrongkeys"), codeSelfCheckFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newSelfEnv(t)
			e.release("v1.1.0", 'b', tc.data)
			res := e.run()
			e.expectSelf(res, protocol.UpdateStateRolledBack, tc.code)
			if res.Status.Self.RolledBackFrom != "v1.1.0" {
				t.Fatalf("self status %+v", res.Status.Self)
			}
			if e.live() != "updater v1.0.0" || e.selfPending() != nil {
				t.Fatal("the binary changed")
			}
			e.expectNoLeftovers()
			st := e.selfState()
			if len(st.FailedVersions) != 1 || st.FailedVersions[0] != "v1.1.0" || st.LastRollback == nil || st.LastRollback.Reason != reasonSelfCheck {
				t.Fatalf("self state %+v", st)
			}
			// Never again: no download, the version is reported as failed.
			res = e.run()
			e.expectSelf(res, protocol.UpdateStateRolledBack, codeSelfVersionFailed)
			if res.SelfRollback == nil || res.SelfRollback.From != "v1.1.0" {
				t.Fatalf("self rollback %+v", res.SelfRollback)
			}
		})
	}
}

// TestSelfGuardRestoresAfterFailedStarts: a new binary that passed its
// self-check but never completes a run is replaced by the previous one at
// the third start, blamed for good, and the old binary reports it.
func TestSelfGuardRestoresAfterFailedStarts(t *testing.T) {
	e := newSelfEnv(t)
	e.release("v1.1.0", 'b', binary("v1.1.0"))
	e.expectSelf(e.run(), protocol.UpdateStateVerifying, "")
	for i := 1; i <= maxSelfStarts; i++ {
		if got := e.guard(); got != GuardCounted {
			t.Fatalf("start %d: guard %s", i, got)
		}
		// The new binary dies before it completes the run.
	}
	if got := e.guard(); got != GuardRestored {
		t.Fatalf("third start: guard %s", got)
	}
	if e.live() != "updater v1.0.0" || e.selfPending() != nil {
		t.Fatalf("live %q after the restore", e.live())
	}
	st := e.selfState()
	if len(st.FailedVersions) != 1 || st.FailedVersions[0] != "v1.1.0" || st.LastRollback == nil ||
		st.LastRollback.Reason != reasonStartFailed || st.LastRollback.To != "v1.0.0" {
		t.Fatalf("self state %+v", st)
	}
	e.expectNoLeftovers()
	// The restored old binary runs, reports the rollback, never retries.
	res := e.runAs("v1.0.0", e.bin)
	e.expectSelf(res, protocol.UpdateStateRolledBack, codeSelfVersionFailed)
	if res.SelfRollback == nil || res.SelfRollback.Reason != reasonStartFailed {
		t.Fatalf("self rollback %+v", res.SelfRollback)
	}
	// A later release installs again, and its commit clears the rollback.
	e.release("v1.2.0", 'c', binary("v1.2.0"))
	e.expectSelf(e.runAs("v1.0.0", e.bin), protocol.UpdateStateVerifying, "")
	res = e.runAs("v1.2.0", e.bin)
	e.expectSelf(res, protocol.UpdateStateUpToDate, "")
	if res.SelfRollback != nil || e.selfState().LastRollback != nil {
		t.Fatal("the commit kept the old rollback")
	}
}

// TestSelfUpdateCrashSafety: a run that died at any step of an install
// leaves a state the next run (or start guard) settles without blaming a
// version that never ran.
func TestSelfUpdateCrashSafety(t *testing.T) {
	t.Run("died while staging", func(t *testing.T) {
		e := newSelfEnv(t)
		e.release("v1.1.0", 'b', binary("v1.1.0"))
		if err := prepareSelfDir(e.self.StateDir); err != nil {
			t.Fatal(err)
		}
		p := binswap.For(e.bin)
		writeBinary(t, p.Staged, []byte("half a bin"))
		writeBinary(t, filepath.Join(e.self.StateDir, selfStagingName, "download-123"), []byte("half"))
		e.expectSelf(e.run(), protocol.UpdateStateVerifying, "")
		if e.live() != "updater v1.1.0" {
			t.Fatalf("live %q", e.live())
		}
		e.expectNoLeftovers()
	})
	// The record is written after .prev is linked and before the rename: a
	// death in between leaves .prev the same file as the live binary.
	t.Run("died before the rename", func(t *testing.T) {
		for _, settle := range []string{"run", "guard"} {
			t.Run(settle, func(t *testing.T) {
				e := newSelfEnv(t)
				e.release("v1.1.0", 'b', binary("v1.1.0"))
				if err := prepareSelfDir(e.self.StateDir); err != nil {
					t.Fatal(err)
				}
				p := binswap.For(e.bin)
				if err := os.Link(e.bin, p.Prev); err != nil {
					t.Skipf("no hard links here: %v", err)
				}
				writeBinary(t, p.Staged, binary("v1.1.0"))
				if err := saveSelfPending(e.self.StateDir, selfPending{SchemaVersion: selfSchemaVersion, FromVersion: "v1.0.0", ToVersion: "v1.1.0",
					FromSHA256: sha(binary("v1.0.0")), ToSHA256: sha(binary("v1.1.0")), StartedAt: e.now}); err != nil {
					t.Fatal(err)
				}
				if settle == "guard" {
					if got := e.guard(); got != GuardDropped {
						t.Fatalf("guard %s", got)
					}
					if e.selfPending() != nil || e.live() != "updater v1.0.0" {
						t.Fatal("the guard did not forget the swap that never happened")
					}
				}
				// The run forgets the record without blame and installs anew.
				e.expectSelf(e.run(), protocol.UpdateStateVerifying, "")
				if e.live() != "updater v1.1.0" || len(e.selfState().FailedVersions) != 0 {
					t.Fatalf("live %q, failed %v", e.live(), e.selfState().FailedVersions)
				}
				e.expectNoLeftovers()
			})
		}
	})
	// After the rename the new binary is live with its record: the old
	// process (another instance's run, from .prev's file) leaves it alone.
	t.Run("old process after the swap", func(t *testing.T) {
		e := newSelfEnv(t)
		e.release("v1.1.0", 'b', binary("v1.1.0"))
		e.expectSelf(e.run(), protocol.UpdateStateVerifying, "")
		res := e.runAs("v1.0.0", binswap.For(e.bin).Prev)
		e.expectSelf(res, protocol.UpdateStateVerifying, "")
		if e.selfPending() == nil || e.live() != "updater v1.1.0" {
			t.Fatal("the old process changed the pending self-update")
		}
	})
	t.Run("replaced by hand", func(t *testing.T) {
		for _, settle := range []string{"run", "guard"} {
			t.Run(settle, func(t *testing.T) {
				e := newSelfEnv(t)
				e.release("v1.1.0", 'b', binary("v1.1.0"))
				e.expectSelf(e.run(), protocol.UpdateStateVerifying, "")
				// The operator installs another build over it.
				tmp := e.bin + ".manual"
				writeBinary(t, tmp, binary("v1.1.0", "manual"))
				if err := os.Rename(tmp, e.bin); err != nil {
					t.Fatal(err)
				}
				if settle == "guard" {
					if got := e.guard(); got != GuardDropped {
						t.Fatalf("guard %s", got)
					}
				} else {
					e.runAs("v1.0.0", binswap.For(e.bin).Prev)
				}
				if e.selfPending() != nil || len(e.selfState().FailedVersions) != 0 {
					t.Fatal("a binary replaced by hand is still watched, or blamed")
				}
				if e.live() != "updater v1.1.0 manual" {
					t.Fatal("the manual binary was replaced")
				}
			})
		}
	})
}

// TestSelfUpdatePolicy: the service's policy rules, with self_update as
// the mode.
func TestSelfUpdatePolicy(t *testing.T) {
	notInstalled := func(e *selfEnv) {
		e.t.Helper()
		if e.live() != "updater v1.0.0" || e.selfPending() != nil {
			e.t.Fatal("the binary changed")
		}
	}
	t.Run("notify", func(t *testing.T) {
		e := newSelfEnv(t)
		e.cfg.SelfUpdate = protocol.UpdateModeNotify
		e.release("v1.1.0", 'b', binary("v1.1.0"))
		res := e.run()
		e.expectSelf(res, protocol.UpdateStateAvailable, "")
		if res.Status.Self.AvailableVersion != "v1.1.0" {
			t.Fatalf("self %+v", res.Status.Self)
		}
		notInstalled(e)
	})
	t.Run("off", func(t *testing.T) {
		e := newSelfEnv(t)
		e.cfg.SelfUpdate = protocol.UpdateModeOff
		e.release("v1.1.0", 'b', binary("v1.1.0"))
		e.expectSelf(e.run(), protocol.UpdateStateOff, "")
		notInstalled(e)
	})
	t.Run("service off does not stop it", func(t *testing.T) {
		e := newSelfEnv(t)
		e.cfg.Mode = protocol.UpdateModeOff
		e.release("v1.1.0", 'b', binary("v1.1.0"))
		res := e.run()
		e.expect(res, OutcomeOK, protocol.UpdateStateOff, "")
		e.expectSelf(res, protocol.UpdateStateVerifying, "")
	})
	t.Run("major", func(t *testing.T) {
		e := newSelfEnv(t)
		e.release("v2.0.0", 'b', binary("v2.0.0"))
		e.expectSelf(e.run(), protocol.UpdateStateAvailable, "")
		notInstalled(e)
	})
	t.Run("no downgrade", func(t *testing.T) {
		e := newSelfEnv(t)
		e.self.Version = "v1.3.0"
		e.release("v1.2.0", 'b', binary("v1.2.0"))
		e.expectSelf(e.run(), protocol.UpdateStateUpToDate, "")
		notInstalled(e)
	})
	// A hand build cannot tell newer from older: it says so, never "up to
	// date", and never installs.
	for _, v := range []string{"dev", "1.2", ""} {
		t.Run("unversioned "+v, func(t *testing.T) {
			e := newSelfEnv(t)
			e.self.Version = v
			e.release("v1.2.0", 'b', binary("v1.2.0"))
			e.expectSelf(e.run(), protocol.UpdateStateIdle, codeSelfUnversioned)
			notInstalled(e)
		})
	}
	t.Run("blocked", func(t *testing.T) {
		e := newSelfEnv(t)
		e.release("v1.2.0", 'b', binary("v1.2.0"), func(m *update.Manifest) { m.MinUpdateFrom = "v1.1.0" })
		e.expectSelf(e.run(), protocol.UpdateStateBlocked, "")
		notInstalled(e)
	})
	t.Run("window", func(t *testing.T) {
		e := newSelfEnv(t)
		w, err := updatepolicy.ParseWindow("Sat 02:00-04:00 UTC")
		if err != nil {
			t.Fatal(err)
		}
		e.cfg.Window = w
		e.release("v1.1.0", 'b', binary("v1.1.0"))
		e.expectSelf(e.run(), protocol.UpdateStateDeferred, "")
		notInstalled(e)
		// A security release ignores the window.
		e.release("v1.1.1", 'c', binary("v1.1.1"), func(m *update.Manifest) { m.SecurityForced = true })
		res := e.run()
		e.expectSelf(res, protocol.UpdateStateVerifying, "")
		if !res.Status.Self.SecurityForced || e.live() != "updater v1.1.1" {
			t.Fatalf("self %+v live %q", res.Status.Self, e.live())
		}
	})
	t.Run("one change per run", func(t *testing.T) {
		e := newSelfEnv(t)
		e.cfg.Mode = protocol.UpdateModeAuto
		e.release("v1.1.0", 'b', binary("v1.1.0"))
		res := e.run()
		if !res.Installed {
			t.Fatalf("the service did not install: %+v", res)
		}
		e.expectSelf(res, protocol.UpdateStateDeferred, codeSelfWaitsForService)
		notInstalled(e)
		e.expectSelf(e.run(), protocol.UpdateStateVerifying, "")
	})
	t.Run("feed error", func(t *testing.T) {
		e := newSelfEnv(t)
		e.cfg.FeedURL = "https://127.0.0.1:1/feed"
		res := e.run()
		e.expectSelf(res, protocol.UpdateStateError, "feed_unreachable")
	})
}

// TestSelfUpdateRefusals: the updater installs itself only as the root
// binary the guarded units start, outside a container.
func TestSelfUpdateRefusals(t *testing.T) {
	t.Run("not the installed binary", func(t *testing.T) {
		e := newSelfEnv(t)
		other := filepath.Join(t.TempDir(), "zeroaggro-updater")
		writeBinary(t, other, binary("v1.0.0"))
		e.self.Executable = other
		e.release("v1.1.0", 'b', binary("v1.1.0"))
		e.expectSelf(e.run(), protocol.UpdateStateAvailable, codeSelfNotInstalled)
		if e.live() != "updater v1.0.0" {
			t.Fatal("the binary changed")
		}
	})
	t.Run("unguarded unit", func(t *testing.T) {
		e := newSelfEnv(t)
		e.self.Guarded = false
		e.release("v1.1.0", 'b', binary("v1.1.0"))
		e.expectSelf(e.run(), protocol.UpdateStateAvailable, codeSelfUnguarded)
		if e.live() != "updater v1.0.0" {
			t.Fatal("the binary changed")
		}
	})
	t.Run("container", func(t *testing.T) {
		e := newSelfEnv(t)
		e.self.InContainer = true
		e.release("v1.1.0", 'b', binary("v1.1.0"))
		e.expectSelf(e.run(), protocol.UpdateStateAvailable, codeSelfInContainer)
		if e.live() != "updater v1.0.0" {
			t.Fatal("the binary changed")
		}
		if _, err := os.Lstat(e.self.StateDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("the sidecar created the host's self state directory")
		}
		// Nothing newer: nothing to say.
		e.self.Version = "v1.1.0"
		e.expectSelf(e.run(), protocol.UpdateStateUpToDate, "")
	})
	if runtime.GOOS == "windows" {
		return
	}
	t.Run("group-writable binary", func(t *testing.T) {
		e := newSelfEnv(t)
		if err := os.Chmod(e.bin, 0o775); err != nil {
			t.Fatal(err)
		}
		e.release("v1.1.0", 'b', binary("v1.1.0"))
		e.expectSelf(e.run(), protocol.UpdateStateError, codeSelfBinaryInsecure)
		if e.live() != "updater v1.0.0" {
			t.Fatal("the binary changed")
		}
	})
	t.Run("symlinked binary", func(t *testing.T) {
		e := newSelfEnv(t)
		real := filepath.Join(t.TempDir(), "real")
		writeBinary(t, real, binary("v1.0.0"))
		if err := os.Remove(e.bin); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(real, e.bin); err != nil {
			t.Fatal(err)
		}
		e.self.Executable = real
		e.release("v1.1.0", 'b', binary("v1.1.0"))
		e.expectSelf(e.run(), protocol.UpdateStateError, codeSelfBinaryInsecure)
		if string(readFile(t, real)) != "updater v1.0.0" {
			t.Fatal("the link target changed")
		}
	})
	t.Run("sticky world-writable directory", func(t *testing.T) {
		e := newSelfEnv(t)
		if err := os.Chmod(filepath.Dir(e.bin), 0o1777); err != nil {
			t.Fatal(err)
		}
		e.release("v1.1.0", 'b', binary("v1.1.0"))
		e.expectSelf(e.run(), protocol.UpdateStateError, codeSelfBinaryInsecure)
		if e.live() != "updater v1.0.0" {
			t.Fatal("the binary changed")
		}
	})
	// A config the running binary cannot load either is not the new
	// binary's fault: nothing is blamed, nothing downloaded.
	t.Run("another instance's config is broken", func(t *testing.T) {
		e := newSelfEnv(t)
		writeSecret(t, filepath.Join(e.self.ConfigDir, "updater-relay.yaml"), "component: nope\n")
		e.release("v1.1.0", 'b', binary("v1.1.0"))
		e.expectSelf(e.run(), protocol.UpdateStateError, codeSelfConfigInvalid)
		if e.live() != "updater v1.0.0" || len(e.selfState().FailedVersions) != 0 {
			t.Fatal("the binary changed, or the release was blamed")
		}
		e.expectNoLeftovers()
	})
	t.Run("corrupt self state", func(t *testing.T) {
		e := newSelfEnv(t)
		if err := prepareSelfDir(e.self.StateDir); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(e.self.StateDir, selfStateName), []byte(`{"schema_version":9}`), 0o600); err != nil {
			t.Fatal(err)
		}
		e.release("v1.1.0", 'b', binary("v1.1.0"))
		e.expectSelf(e.run(), protocol.UpdateStateError, codeSelfStateCorrupt)
		if e.live() != "updater v1.0.0" {
			t.Fatal("the binary changed")
		}
	})
}

// TestSelfUpdateLocks: the binary is never swapped while another
// instance's run holds the host lock, and a run does not start while a
// swap holds it.
func TestSelfUpdateLocks(t *testing.T) {
	hold := func(t *testing.T, dir string, exclusive bool) (release func()) {
		t.Helper()
		if err := prepareSelfDir(dir); err != nil {
			t.Fatal(err)
		}
		h, err := openHostLock(dir)
		if err != nil {
			t.Fatal(err)
		}
		if exclusive {
			_, err = h.exclusive()
		} else {
			err = h.shared(0)
		}
		if err != nil {
			t.Fatal(err)
		}
		return h.close
	}
	t.Run("another instance runs", func(t *testing.T) {
		e := newSelfEnv(t)
		e.release("v1.1.0", 'b', binary("v1.1.0"))
		release := hold(t, e.self.StateDir, false)
		e.expectSelf(e.run(), protocol.UpdateStateDeferred, codeSelfBusy)
		if e.live() != "updater v1.0.0" {
			t.Fatal("the binary was swapped under another run")
		}
		e.expectNoLeftovers()
		release()
		e.expectSelf(e.run(), protocol.UpdateStateVerifying, "")
	})
	t.Run("a swap is in progress", func(t *testing.T) {
		old := hostLockWait
		hostLockWait = 200 * time.Millisecond
		t.Cleanup(func() { hostLockWait = old })
		e := newSelfEnv(t)
		e.release("v1.1.0", 'b', binary("v1.1.0"))
		release := hold(t, e.self.StateDir, true)
		defer release()
		if res := e.run(); res.Outcome != OutcomeBusy {
			t.Fatalf("outcome %s, want busy", res.Outcome)
		}
		if e.rt.count("inspect") != 0 {
			t.Fatal("the service was looked at during a swap")
		}
	})
	t.Run("another instance installs", func(t *testing.T) {
		e := newSelfEnv(t)
		e.release("v1.1.0", 'b', binary("v1.1.0"))
		if err := prepareSelfDir(e.self.StateDir); err != nil {
			t.Fatal(err)
		}
		inst, err := openLockFile(e.self.StateDir, selfInstallLockName)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := inst.exclusive(); err != nil {
			t.Fatal(err)
		}
		e.expectSelf(e.run(), protocol.UpdateStateDeferred, codeSelfBusy)
		inst.close()
		e.expectSelf(e.run(), protocol.UpdateStateVerifying, "")
	})
	t.Run("the guard does not count during a run", func(t *testing.T) {
		e := newSelfEnv(t)
		e.release("v1.1.0", 'b', binary("v1.1.0"))
		e.expectSelf(e.run(), protocol.UpdateStateVerifying, "")
		release := hold(t, e.self.StateDir, false)
		if got := e.guard(); got != GuardBusy {
			t.Fatalf("guard %s", got)
		}
		release()
		if p := e.selfPending(); p == nil || p.Starts != 0 {
			t.Fatalf("self-pending %+v", p)
		}
	})
}

// TestSelfUpdateTwoInstances: the cloud's and the relay's updater share
// one binary and its self state: either installs, the other's old process
// leaves the swap alone, and either's new process commits it.
func TestSelfUpdateTwoInstances(t *testing.T) {
	cloud := newSelfEnv(t)
	relay := &selfEnv{env: newEnv(t), bin: cloud.bin}
	relay.cfg.Mode = protocol.UpdateModeNotify
	relay.cfg.SelfUpdate = protocol.UpdateModeAuto
	relay.feed = cloud.feed
	relay.cfg.FeedURL = cloud.cfg.FeedURL
	self := *cloud.self
	relay.self = &self
	relay.self.ConfigPath = relay.writeConfig(cloud.self.ConfigDir, "updater-relay.yaml")
	relay.self.RunCheck = relay.fakeSelfCheck
	relay.otherKeys = cloud.otherKeys
	relay.serial = 100

	relay.release("v1.1.0", 'b', binary("v1.1.0"))
	cloud.expectSelf(cloud.run(), protocol.UpdateStateVerifying, "")
	// The relay's run started before the swap (old process).
	relay.expectSelf(relay.runAs("v1.0.0", binswap.For(cloud.bin).Prev), protocol.UpdateStateVerifying, "")
	// The relay's next start runs the new binary, which commits.
	if got := relay.guard(); got != GuardCounted {
		t.Fatalf("guard %s", got)
	}
	relay.expectSelf(relay.runAs("v1.1.0", cloud.bin), protocol.UpdateStateUpToDate, "")
	cloud.expectSelf(cloud.runAs("v1.1.0", cloud.bin), protocol.UpdateStateUpToDate, "")
	if cloud.selfPending() != nil {
		t.Fatal("self-pending left")
	}
}

// TestSelfCheckRunsTheStagedBinary: without the test seam the staged file
// itself runs, next to the binary with the live binary's mode, as
// "<staged> -self-check -config <config> -envelope <file>", the envelope a
// root-only file in the staging directory.
func TestSelfCheckRunsTheStagedBinary(t *testing.T) {
	script := func(body string) []byte { return []byte("#!/bin/sh\n" + body + "\n") }
	for _, tc := range []struct {
		name, body string
		state      protocol.UpdateState
		code       string
	}{
		{"passes", `[ "$1 $2 $4" = "-self-check -config -envelope" ] && [ $# -eq 5 ] || exit 9
[ "$3" = "$ZA_CONFIG" ] && [ "$5" = "$ZA_ENVELOPE" ] && [ -f "$5" ] || exit 8
[ "$(stat -c %a "$5")" = 600 ] || exit 7
[ "$(basename "$0")" = zeroaggro-updater.new ] || exit 6
echo "zeroaggro-updater v1.1.0 self-check ok"`, protocol.UpdateStateVerifying, ""},
		{"fails", `echo "zeroaggro-updater v1.1.0 self-check ok"; exit 1`, protocol.UpdateStateRolledBack, codeSelfCheckFailed},
		{"says more", `echo "zeroaggro-updater v1.1.0 self-check ok"; echo extra`, protocol.UpdateStateRolledBack, codeSelfCheckFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newSelfEnv(t)
			e.self.RunCheck = nil
			t.Setenv("ZA_CONFIG", e.self.ConfigPath)
			t.Setenv("ZA_ENVELOPE", filepath.Join(e.self.StateDir, selfStagingName, selfEnvelopeName))
			data := script(tc.body)
			e.release("v1.1.0", 'b', data)
			e.expectSelf(e.run(), tc.state, tc.code)
			if want := map[bool]string{true: string(data), false: "updater v1.0.0"}[tc.code == ""]; e.live() != want {
				t.Fatalf("live %q", e.live())
			}
			e.expectNoLeftovers()
		})
	}
}

// TestSelfCheck is -self-check, what a staged binary runs: every config of
// the host and its state must load, its own keys must verify the run's
// envelope, the release must be its own, and the self state must be
// readable. It runs inside a real install, where the envelope exists.
func TestSelfCheck(t *testing.T) {
	e := newSelfEnv(t)
	e.release("v1.1.0", 'b', binary("v1.1.0"))
	var checked bool
	e.self.RunCheck = func(ctx context.Context, path string, args []string) ([]byte, error) {
		checked = true
		ok := SelfCheckOptions{
			ConfigPath: args[2], ConfigDir: e.self.ConfigDir, Envelope: args[4], StateDir: e.self.StateDir,
			Keys: e.feed.Keys(), Version: "v1.1.0", Executable: path, Now: func() time.Time { return e.now },
		}
		if err := SelfCheck(ok); err != nil {
			t.Fatalf("a good binary: %v", err)
		}
		bad := map[string]func(o *SelfCheckOptions) (undo func()){
			"no trusted keys": func(o *SelfCheckOptions) func() { o.Keys = nil; return nil },
			"other keys":      func(o *SelfCheckOptions) func() { o.Keys = e.otherKeys; return nil },
			"another version": func(o *SelfCheckOptions) func() { o.Version = "v1.0.9"; return nil },
			"another binary":  func(o *SelfCheckOptions) func() { o.Executable = e.bin; return nil },
			"no envelope":     func(o *SelfCheckOptions) func() { o.Envelope = ""; return nil },
			"missing config": func(o *SelfCheckOptions) func() {
				o.ConfigPath = filepath.Join(o.ConfigDir, "missing.yaml")
				return nil
			},
			"expired envelope": func(o *SelfCheckOptions) func() {
				o.Now = func() time.Time { return e.now.AddDate(1, 0, 0) }
				return nil
			},
			"readable envelope": func(o *SelfCheckOptions) func() {
				os.Chmod(o.Envelope, 0o644)
				return func() { os.Chmod(o.Envelope, 0o600) }
			},
			"tampered envelope": func(o *SelfCheckOptions) func() {
				orig := readFile(t, o.Envelope)
				writeSecret(t, o.Envelope, strings.Replace(string(orig), `"`, `"x`, 1))
				return func() { writeSecret(t, o.Envelope, string(orig)) }
			},
			"another instance's config is broken": func(o *SelfCheckOptions) func() {
				path := filepath.Join(o.ConfigDir, "updater-relay.yaml")
				writeSecret(t, path, "component: nope\n")
				return func() { os.Remove(path) }
			},
			"another instance's state is corrupt": func(o *SelfCheckOptions) func() {
				dir := filepath.Join(t.TempDir(), "relay-state")
				os.Mkdir(dir, 0o700)
				writeSecret(t, filepath.Join(dir, stateName), `{"schema_version":99}`)
				path := e.writeConfigAt(o.ConfigDir, "updater-relay.yaml", dir)
				return func() { os.Remove(path) }
			},
			"corrupt self-pending.json": func(o *SelfCheckOptions) func() {
				path := filepath.Join(o.StateDir, selfPendingName)
				writeSecret(t, path, `{"schema_version":1}`)
				return func() { os.Remove(path) }
			},
		}
		for name, mutate := range bad {
			o := ok
			undo := mutate(&o)
			if err := SelfCheck(o); err == nil {
				t.Errorf("%s: passed", name)
			}
			if undo != nil {
				undo()
			}
		}
		// Another instance with a good config and state is loaded too.
		relay := e.writeConfigAt(e.self.ConfigDir, "updater-relay.yaml", filepath.Join(t.TempDir(), "relay-state"))
		defer os.Remove(relay)
		if err := SelfCheck(ok); err != nil {
			t.Fatalf("two instances: %v", err)
		}
		return []byte(SelfCheckLine("v1.1.0")), nil
	}
	e.expectSelf(e.run(), protocol.UpdateStateVerifying, "")
	if !checked {
		t.Fatal("no self-check ran")
	}
}

// TestHostConfigs: the instance's own config first, then the shipped
// units' configs of the directory, each once.
func TestHostConfigs(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"updater.yaml", "updater-relay.yaml", "updater-b.yaml", "updater.yaml.bak", "other.yaml"} {
		writeSecret(t, filepath.Join(dir, name), "x")
	}
	got, err := HostConfigs(dir, filepath.Join(dir, "updater-relay.yaml"))
	want := []string{filepath.Join(dir, "updater-relay.yaml"), filepath.Join(dir, "updater.yaml"), filepath.Join(dir, "updater-b.yaml")}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("HostConfigs = %q, %v; want %q", got, err, want)
	}
}

// TestSelfGuardRunsOnlyFromPrev: the guard refuses to act from any binary
// but <binary>.prev, and without a self state there is nothing to do.
func TestSelfGuardRunsOnlyFromPrev(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "zeroaggro-updater")
	for _, exe := range []string{bin, filepath.Join(dir, "other.prev")} {
		if _, err := SelfGuard(GuardOptions{Executable: exe, Binary: bin, StateDir: filepath.Join(dir, "self")}); err == nil {
			t.Fatalf("the guard ran from %s", exe)
		}
	}
	res, err := SelfGuard(GuardOptions{Executable: bin + ".prev", Binary: bin, StateDir: filepath.Join(dir, "self")})
	if err != nil || res != GuardNothing {
		t.Fatalf("no self state: %s %v", res, err)
	}
}

// TestSelfUpdateCommitNeedsFeed: a new binary commits only in a run whose
// signed-feed check passed. A run whose feed check failed, for any reason,
// refunds the start the guard counted for it, so a feed host cannot get a
// release blamed; but only while the guard (the old code) leaves starts
// refundable, for a day after the swap by a clamped clock. After that the
// starts count, and the guard puts the previous binary back.
func TestSelfUpdateCommitNeedsFeed(t *testing.T) {
	const idA, idB, idC = "0123456789abcdef0123456789abcdef", "fedcba9876543210fedcba9876543210", "00112233445566778899aabbccddeeff"
	swapped := func(t *testing.T) *selfEnv {
		t.Helper()
		e := newSelfEnv(t)
		e.release("v1.1.0", 'b', binary("v1.1.0"))
		e.expectSelf(e.run(), protocol.UpdateStateVerifying, "")
		return e
	}
	starts := func(e *selfEnv, want int, refundable ...string) {
		e.t.Helper()
		if p := e.selfPending(); p == nil || p.Starts != want || !slices.Equal(p.Refundable, refundable) {
			e.t.Fatalf("self-pending %+v, want %d starts, refundable %q", p, want, refundable)
		}
	}
	// start is one unit start of the new binary: the guard, then the run.
	start := func(e *selfEnv, id string) Result {
		e.t.Helper()
		if got := e.guardAt(id); got != GuardCounted {
			e.t.Fatalf("guard %s", got)
		}
		e.self.InvocationID = id
		return e.runAs("v1.1.0", e.bin)
	}
	notBlamed := func(e *selfEnv) {
		e.t.Helper()
		if e.live() != "updater v1.1.0" || e.selfPending() == nil {
			e.t.Fatalf("live %q, want the new binary still pending", e.live())
		}
		if st := e.selfState(); st.Installed != nil || len(st.FailedVersions) != 0 || st.LastRollback != nil {
			e.t.Fatalf("self state %+v", st)
		}
	}
	bad := []struct {
		name, code string
		feed       func(e *selfEnv)
	}{
		{"unreachable", updatepolicy.CodeFeedUnreachable, func(e *selfEnv) { e.cfg.FeedURL = "https://127.0.0.1:1/feed" }},
		{"replayed", "replay", func(e *selfEnv) {
			old := e.manifest("v1.0.0", 'a')
			old.Serial = 1 // the first release's: below the verified state's
			e.feed.Publish(old)
		}},
		{"invalid manifest", "invalid_manifest", func(e *selfEnv) {
			e.feed.PublishRaw(update.ChannelStable, []byte("<html>502 Bad Gateway</html>"))
		}},
		{"foreign-signed", "invalid_signature", func(e *selfEnv) {
			_, key, err := ed25519.GenerateKey(nil)
			if err != nil {
				e.t.Fatal(err)
			}
			env, err := update.Sign(e.manifest("v1.1.0", 'b'), key)
			if err != nil {
				e.t.Fatal(err)
			}
			e.feed.PublishRaw(update.ChannelStable, env)
		}},
	}
	for _, b := range bad {
		t.Run("a "+b.name+" feed refunds the start, then a day after the swap it counts", func(t *testing.T) {
			e := swapped(t)
			b.feed(e)
			for i := 1; i <= maxSelfStarts+1; i++ {
				e.expectSelf(start(e, idA), protocol.UpdateStateVerifying, b.code)
				starts(e, 0)
				notBlamed(e)
			}
			e.now = e.now.Add(maxSelfRefundAge)
			for i := 1; i <= maxSelfStarts; i++ {
				e.expectSelf(start(e, idA), protocol.UpdateStateVerifying, b.code)
				starts(e, i)
			}
			if got := e.guardAt(idA); got != GuardRestored {
				t.Fatalf("guard %s", got)
			}
			if e.live() != "updater v1.0.0" || e.selfPending() != nil {
				t.Fatalf("live %q after the restore", e.live())
			}
			if st := e.selfState(); len(st.FailedVersions) != 1 || st.LastRollback == nil || st.LastRollback.Reason != reasonStartFailed {
				t.Fatalf("self state %+v", st)
			}
		})
	}
	t.Run("a start is refunded once, by its own run", func(t *testing.T) {
		e := swapped(t)
		feed := e.cfg.FeedURL
		e.cfg.FeedURL = "https://127.0.0.1:1/feed"
		if got := e.guardAt(idA); got != GuardCounted {
			t.Fatalf("guard %s", got)
		}
		starts(e, 1, idA)
		// Two instances' starts each keep their own refund.
		if got := e.guardAt(idB); got != GuardCounted {
			t.Fatalf("guard %s", got)
		}
		starts(e, 2, idA, idB)
		e.self.InvocationID = idA
		e.runAs("v1.1.0", e.bin)
		starts(e, 1, idB)
		e.runAs("v1.1.0", e.bin) // the same start again: no second refund
		starts(e, 1, idB)
		e.self.InvocationID = idC // a start the guard did not count
		e.runAs("v1.1.0", e.bin)
		starts(e, 1, idB)
		e.self.InvocationID = idB
		e.runAs("v1.1.0", e.bin)
		starts(e, 0)
		// The feed is back: the next start commits.
		e.cfg.FeedURL = feed
		e.expectSelf(start(e, idC), protocol.UpdateStateUpToDate, "")
		if e.selfPending() != nil || e.selfState().Installed == nil {
			t.Fatal("not committed")
		}
	})
	t.Run("a clock stepped back ends the refunds for good", func(t *testing.T) {
		e := swapped(t)
		e.cfg.FeedURL = "https://127.0.0.1:1/feed"
		e.now = e.now.Add(time.Hour)
		start(e, idA)
		starts(e, 0)
		e.now = e.now.Add(-time.Minute) // before the last counted start
		start(e, idB)
		starts(e, 1)
		e.now = e.now.Add(time.Hour) // forward again: the window stays closed
		start(e, idC)
		starts(e, 2)
		if p := e.selfPending(); !p.RefundsEnded {
			t.Fatalf("self-pending %+v", p)
		}
		if got := e.guardAt(idA); got != GuardRestored {
			t.Fatalf("guard %s", got)
		}
	})
	t.Run("a clock before the swap gives no refund", func(t *testing.T) {
		e := swapped(t)
		e.cfg.FeedURL = "https://127.0.0.1:1/feed"
		e.now = e.now.Add(-48 * time.Hour)
		start(e, idA)
		starts(e, 1)
	})
	t.Run("a start that ends otherwise counts", func(t *testing.T) {
		e := swapped(t)
		// The guard counted the start, and its run died before its feed
		// check: nothing refunds it.
		if got := e.guardAt(idA); got != GuardCounted {
			t.Fatalf("guard %s", got)
		}
		starts(e, 1, idA)
		e.guardAt(idB)
		starts(e, 2, idA, idB)
		if got := e.guardAt(idC); got != GuardRestored {
			t.Fatalf("guard %s", got)
		}
	})
}

// TestSelfGuardRestoresWithCorruptSelfState: the blame is best effort; an
// unreadable self.json never keeps the broken binary in place.
func TestSelfGuardRestoresWithCorruptSelfState(t *testing.T) {
	e := newSelfEnv(t)
	e.release("v1.1.0", 'b', binary("v1.1.0"))
	e.expectSelf(e.run(), protocol.UpdateStateVerifying, "")
	for range maxSelfStarts {
		e.guard()
	}
	corrupt := `{"schema_version":9}`
	writeSecret(t, filepath.Join(e.self.StateDir, selfStateName), corrupt)
	if got := e.guard(); got != GuardRestored {
		t.Fatalf("guard %s", got)
	}
	if e.live() != "updater v1.0.0" || e.selfPending() != nil {
		t.Fatalf("live %q", e.live())
	}
	if got := string(readFile(t, filepath.Join(e.self.StateDir, selfStateName))); got != corrupt {
		t.Fatalf("self.json rewritten: %q", got)
	}
}

// TestSelfGuardFailureShows: the unit starts whatever the guard found, so
// a failed guard shows in the next run's status until a guard succeeds.
func TestSelfGuardFailureShows(t *testing.T) {
	e := newSelfEnv(t)
	e.release("v1.0.0", 'a', binary("v1.0.0"))
	if err := prepareSelfDir(e.self.StateDir); err != nil {
		t.Fatal(err)
	}
	// Run from the wrong binary: the guard refuses, and records it.
	if res, err := SelfGuard(GuardOptions{Executable: e.bin, Binary: e.bin, StateDir: e.self.StateDir}); err == nil || res != GuardFailed {
		t.Fatalf("guard %s %v", res, err)
	}
	res := e.run()
	if s := res.Status.Self; s.GuardError != codeSelfGuardFailed {
		t.Fatalf("self status %+v", s)
	}
	e.expectSelf(res, protocol.UpdateStateUpToDate, "")
	if got := e.guard(); got != GuardNothing {
		t.Fatalf("guard %s", got)
	}
	if s := e.run().Status.Self; s.GuardError != "" {
		t.Fatalf("self status %+v after a good guard", s)
	}
}

// TestSelfUpdateOffIgnoresTheSelfDir: with self_update off, an unusable
// self state directory is not this run's business, unless a swap waits in
// it.
func TestSelfUpdateOffIgnoresTheSelfDir(t *testing.T) {
	unusable := func(e *selfEnv) {
		e.t.Helper()
		open := filepath.Join(e.t.TempDir(), "open")
		if err := os.Mkdir(open, 0o700); err != nil {
			e.t.Fatal(err)
		}
		if err := os.Chmod(open, 0o777); err != nil {
			e.t.Fatal(err)
		}
		e.self.StateDir = filepath.Join(open, "self")
	}
	e := newSelfEnv(t)
	e.cfg.SelfUpdate = protocol.UpdateModeOff
	unusable(e)
	e.release("v1.1.0", 'b', binary("v1.1.0"))
	e.expectSelf(e.run(), protocol.UpdateStateOff, "")
	e.cfg.SelfUpdate = protocol.UpdateModeAuto
	e.expectSelf(e.run(), protocol.UpdateStateError, codeSelfStateDirInsecure)
}
