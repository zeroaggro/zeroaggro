package selfupdate

import (
	"bytes"
	"context"
	"errors"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/binswap"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// The relay (Options.Component "relay") shares everything with the agent
// except what products says; these tests cover that difference and run the
// shared flow once for it.

// relayImage adds the relay image with a rollback floor ("" for none) to a
// manifest.
func relayImage(floor string) func(*update.Manifest) {
	return func(m *update.Manifest) { m.Images = append(m.Images, testImage(update.ComponentRelay, floor)) }
}

func testImage(component, floor string) update.Image {
	return update.Image{
		Component: component, Tag: "test", Digest: "sha256:" + strings.Repeat("a", 64),
		Platforms: []string{"linux/amd64"}, RollbackFloor: floor,
	}
}

func noticeOf(t *testing.T, m *Manager) *protocol.Observation {
	t.Helper()
	issues, ok := m.Issues()
	if !ok {
		t.Fatal("no issues after Preflight")
	}
	for _, o := range issues {
		if o.StableKey == KeyAvailable {
			return &o
		}
	}
	return nil
}

func TestRelayInstallsTheRelayArtifact(t *testing.T) {
	e := newEnvFor(t, update.ComponentRelay)
	var agentBin []byte
	v2 := e.publish("v1.1.0", func(m *update.Manifest) {
		// The agent's artifact comes first and must not be picked.
		agentBin = agentBinary(t, "v1.1.0", update.ComponentAgent)
		a := e.feed.AddArtifact("zeroaggro-agent-v1.1.0", agentBin)
		a.Component, a.OS, a.Arch = update.ComponentAgent, runtime.GOOS, runtime.GOARCH
		m.Artifacts = append([]update.Artifact{a}, m.Artifacts...)
		relayImage("")(m)
	})
	m := e.start(e.options(v1), nil)
	// Not ready yet: nothing is installed.
	if _, restart := e.cycle(m); restart {
		t.Fatal("installed before the relay proved to be ready")
	}
	assertStatus(t, m, protocol.UpdateStateDeferred, codeNotReady)
	m.ReportHealthy()
	if _, restart := e.cycle(m); !restart {
		t.Fatalf("no restart; status %+v\nlog:\n%s", m.Status(), e.logs)
	}
	e.assertLive(v2, "the new relay")
	if bytes.Equal(e.readFile(e.live), agentBin) {
		t.Fatal("installed the agent binary")
	}

	m2 := e.start(e.options("v1.1.0"), nil)
	assertStatus(t, m2, protocol.UpdateStateVerifying, "")
	m2.ReportHealthy()
	assertStatus(t, m2, protocol.UpdateStateIdle, "")
	if p := e.pending(); p != nil {
		t.Fatalf("pending after the commit = %+v", p)
	}
}

func TestRelayWithoutAnArtifact(t *testing.T) {
	e := newEnvFor(t, update.ComponentRelay)
	e.publish("v1.1.0", func(m *update.Manifest) {
		m.Artifacts[0].Component = update.ComponentAgent // an agent-only release
		relayImage("")(m)
	})
	m := e.start(e.options(v1), nil)
	m.ReportHealthy()
	if _, restart := e.cycle(m); restart {
		t.Fatal("installed an agent artifact")
	}
	assertStatus(t, m, protocol.UpdateStateError, codeNoArtifact)
	if o := noticeOf(t, m); o == nil || !strings.Contains(o.Detail, "no binary for") {
		t.Errorf("notice = %+v", o)
	}
	e.assertLive(e.v1, "unchanged")
}

// A release is installed only if the running version can still use the
// database after a rollback; every other one is only reported and leaves
// the binary, the state and so the database alone.
func TestRelayRollbackFloor(t *testing.T) {
	const running, target = "v1.1.0", "v1.3.0"
	for name, tc := range map[string]struct {
		mutate  func(*update.Manifest)
		install bool
	}{
		"no floor":               {relayImage(""), true},
		"floor below running":    {relayImage("v1.0.5"), true},
		"floor equals running":   {relayImage("v1.1.0"), true},
		"floor above running":    {relayImage("v1.1.1"), false},
		"floor is the release":   {relayImage(target), false},
		"no relay image":         {nil, false},
		"only the cloud's image": {func(m *update.Manifest) { m.Images = []update.Image{testImage(update.ComponentCloud, "")} }, false},
		"the cloud's floor does not count": {func(m *update.Manifest) {
			m.Images = []update.Image{testImage(update.ComponentCloud, target), testImage(update.ComponentRelay, "")}
		}, true},
		"security release above the floor": {func(m *update.Manifest) {
			relayImage(target)(m)
			m.SecurityForced = true
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnvFor(t, update.ComponentRelay)
			e.publish(target, tc.mutate)
			o := e.options(running)
			backups := 0
			o.BeforeSwap = func(context.Context) error { backups++; return nil }
			m := e.start(o, nil)
			m.ReportHealthy()
			before := e.rt.n.Load()
			_, restart := e.cycle(m)
			if restart != tc.install {
				t.Fatalf("restart = %v, want %v; status %+v", restart, tc.install, m.Status())
			}
			if tc.install {
				if o := noticeOf(t, m); o != nil {
					t.Errorf("notice for an installed release: %+v", o)
				}
				return
			}
			s := assertStatus(t, m, protocol.UpdateStateAvailable, codeRollbackUnsafe)
			if s.AvailableVersion != target {
				t.Errorf("available_version = %q", s.AvailableVersion)
			}
			e.assertLive(e.v1, "unchanged")
			if e.pending() != nil || e.state().failed(target) || backups != 0 {
				t.Errorf("pending %+v, state %+v, %d backups: want nothing touched", e.pending(), e.state(), backups)
			}
			if n := e.rt.n.Load() - before; n != 1 {
				t.Errorf("%d requests, want only the feed check", n)
			}
			n := noticeOf(t, m)
			want := protocol.SeverityWarn
			if s.SecurityForced {
				want = protocol.SeverityCritical
			}
			if n == nil || n.Severity != want || !strings.Contains(n.Title, target) || !strings.Contains(n.Detail, "Back the database up first") {
				t.Errorf("notice = %+v, want %s naming %s and a backup", n, want, target)
			}
		})
	}
}

// After the operator installed the release at the floor by hand, later
// releases (which carry the floor on) install by themselves again.
func TestRelayUpdatesAgainAboveTheFloor(t *testing.T) {
	e := newEnvFor(t, update.ComponentRelay)
	e.publish("v1.2.0", relayImage("v1.2.0"))
	m := e.start(e.options(v1), nil)
	m.ReportHealthy()
	if _, restart := e.cycle(m); restart {
		t.Fatal("installed a rollback-unsafe release")
	}
	v3 := e.publish("v1.3.0", relayImage("v1.2.0"))
	m = e.start(e.options("v1.2.0"), nil)
	if issues := issueKeys(t, m); len(issues) != 0 {
		t.Errorf("issues after the manual update = %v", issues)
	}
	m.ReportHealthy()
	if _, restart := e.cycle(m); !restart {
		t.Fatalf("no restart; status %+v", m.Status())
	}
	e.assertLive(v3, "the release after the floor")
}

// The floor is the relay's rule: an agent has no database.
func TestAgentIgnoresImages(t *testing.T) {
	e := newEnv(t)
	e.publish("v1.1.0", relayImage("v1.1.0"))
	m := e.start(e.options(v1), nil)
	m.ReportHealthy()
	if _, restart := e.cycle(m); !restart {
		t.Fatalf("the agent did not install; status %+v", m.Status())
	}
}

func TestBeforeSwap(t *testing.T) {
	e := newEnvFor(t, update.ComponentRelay)
	v2 := e.publish("v1.1.0", relayImage(""))
	var fail error = errors.New("disk full")
	calls := 0
	o := e.options(v1)
	o.BeforeSwap = func(context.Context) error {
		calls++
		e.assertLive(e.v1, "still the old one before the swap")
		if e.pending() != nil {
			t.Error("pending.json exists before BeforeSwap returned")
		}
		return fail
	}
	m := e.start(o, nil)
	m.ReportHealthy()
	if _, restart := e.cycle(m); restart {
		t.Fatal("installed without a backup")
	}
	assertStatus(t, m, protocol.UpdateStateError, codeBackupFailed)
	if got := issueKeys(t, m); !slices.Equal(got, []string{string(keyBackup)}) {
		t.Errorf("issues = %v", got)
	}
	if e.pending() != nil || e.state().failed("v1.1.0") {
		t.Errorf("pending %+v, state %+v: a failed backup must not blame the version", e.pending(), e.state())
	}
	if names := e.binDirNames(); len(names) != 1 {
		t.Errorf("binary dir = %v, want only the live binary", names)
	}
	fail = nil
	if _, restart := e.cycle(m); !restart || calls != 2 {
		t.Fatalf("restart %v after %d calls; status %+v", restart, calls, m.Status())
	}
	if got := issueKeys(t, m); len(got) != 0 {
		t.Errorf("issues after the retry = %v", got)
	}
	e.assertLive(v2, "the new relay")
}

// A failed backup is no issue any more once no install is due.
func TestBackupIssueEndsWithTheInstall(t *testing.T) {
	e := newEnvFor(t, update.ComponentRelay)
	e.publish("v1.1.0", relayImage(""))
	o := e.options(v1)
	o.BeforeSwap = func(context.Context) error { return errors.New("disk full") }
	m := e.start(o, nil)
	m.ReportHealthy()
	for _, want := range []string{string(keyBackup), string(keyAvailable)} {
		e.cycle(m)
		if got := issueKeys(t, m); !slices.Equal(got, []string{want}) {
			t.Errorf("issues = %v, want %s", got, want)
		}
		e.publish("v2.0.0", relayImage("")) // a major release: only reported
	}
}

// Shutdown during the backup is no failure and installs nothing.
func TestBeforeSwapCanceled(t *testing.T) {
	e := newEnvFor(t, update.ComponentRelay)
	e.publish("v1.1.0", relayImage(""))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	o := e.options(v1)
	o.BeforeSwap = func(ctx context.Context) error { cancel(); return ctx.Err() }
	m := e.start(o, nil)
	m.ReportHealthy()
	if _, restart := m.cycle(ctx); restart {
		t.Fatal("installed after the shutdown began")
	}
	if got := issueKeys(t, m); len(got) != 0 {
		t.Errorf("issues = %v", got)
	}
	e.assertLive(e.v1, "unchanged")
}

// A bad new relay is rolled back (by the guard when it dies before its
// Preflight, by the deadline when it never becomes ready), never tried
// again, and a newer release is installed.
func TestRelayBadBinaryRollsBackAndIsSkipped(t *testing.T) {
	install := func(t *testing.T) (*env, []byte) {
		e := newEnvFor(t, update.ComponentRelay)
		v2 := e.publish("v1.1.0", relayImage(""))
		m := e.start(e.options(v1), nil)
		m.ReportHealthy()
		if _, restart := e.cycle(m); !restart {
			t.Fatalf("no restart; status %+v", m.Status())
		}
		e.assertLive(v2, "the new relay")
		return e, v2
	}
	skipped := func(t *testing.T, e *env) {
		e.assertLive(e.v1, "restored")
		m := e.start(e.options(v1), nil)
		if got := issueKeys(t, m); !slices.Equal(got, []string{string(keyRollback)}) {
			t.Errorf("issues = %v", got)
		}
		m.ReportHealthy()
		if _, restart := e.cycle(m); restart {
			t.Fatal("installed the failed version again")
		}
		assertStatus(t, m, protocol.UpdateStateRolledBack, codeVersionFailed)
		v3 := e.publish("v1.1.1", relayImage(""))
		if _, restart := e.cycle(m); !restart {
			t.Fatalf("the newer release was not installed; status %+v", m.Status())
		}
		e.assertLive(v3, "the newer release")
	}
	t.Run("guard", func(t *testing.T) {
		e, v2 := install(t)
		guard := GuardOptions{StateDir: e.stateDir, Executable: binswap.For(e.live).Prev, Now: e.clock.Now}
		for range maxStartAttempts {
			if err := RunGuard(guard); err != nil {
				t.Fatal(err)
			}
			e.assertLive(v2, "still the new relay")
		}
		if err := RunGuard(guard); err != nil {
			t.Fatal(err)
		}
		skipped(t, e)
	})
	t.Run("deadline", func(t *testing.T) {
		e, _ := install(t)
		m := e.start(e.options("v1.1.0"), nil)
		e.clock.Advance(6 * time.Minute)
		if !m.rollbackDue() {
			t.Fatal("no rollback at the deadline")
		}
		skipped(t, e)
	})
	t.Run("smoke test", func(t *testing.T) {
		e := newEnvFor(t, update.ComponentRelay)
		e.publish("v1.1.0", relayImage(""), "badselftest")
		m := e.start(e.options(v1), nil)
		m.ReportHealthy()
		if _, restart := e.cycle(m); restart {
			t.Fatal("installed a binary that failed its self-test")
		}
		assertStatus(t, m, protocol.UpdateStateError, codeSmokeTest)
		skipped(t, e)
	})
}

// An artifact that is labelled relay but holds another program fails the
// smoke test.
func TestRelayRefusesAnotherProgram(t *testing.T) {
	e := newEnvFor(t, update.ComponentRelay)
	e.comp = "other" // the fake binary then answers as the agent
	e.publish("v1.1.0", func(m *update.Manifest) {
		m.Artifacts[0].Component = update.ComponentRelay
		relayImage("")(m)
	})
	e.comp = update.ComponentRelay
	m := e.start(e.options(v1), nil)
	m.ReportHealthy()
	if _, restart := e.cycle(m); restart {
		t.Fatal("installed another program")
	}
	assertStatus(t, m, protocol.UpdateStateError, codeSmokeTest)
	e.assertLive(e.v1, "unchanged")
}

// Whatever keeps the relay from installing a release by itself, it says so
// in a standing issue, since nobody else judges its version.
func TestRelayAnnouncesWhatItDoesNotInstall(t *testing.T) {
	for name, tc := range map[string]struct {
		version string
		opts    func(*Options)
		mutate  func(*update.Manifest)
		state   protocol.UpdateState
		code    string
		why     string
	}{
		"notify":         {"v1.1.0", func(o *Options) { o.Config.Mode = protocol.UpdateModeNotify }, nil, protocol.UpdateStateAvailable, "", "update.mode is notify"},
		"container":      {"v1.1.0", func(o *Options) { o.InContainer = true }, nil, protocol.UpdateStateAvailable, codeContainer, "container"},
		"not supervised": {"v1.1.0", func(o *Options) { o.Supervised = false }, nil, protocol.UpdateStateAvailable, codeNotSupervised, supervisionSetting},
		"major":          {"v2.0.0", nil, nil, protocol.UpdateStateAvailable, "", "major version"},
		"blocked":        {"v1.2.0", nil, func(m *update.Manifest) { m.MinUpdateFrom = "v1.1.0" }, protocol.UpdateStateBlocked, "", "min_update_from"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnvFor(t, update.ComponentRelay)
			e.publish(tc.version, func(m *update.Manifest) {
				relayImage("")(m)
				if tc.mutate != nil {
					tc.mutate(m)
				}
			})
			o := e.options(v1)
			if tc.opts != nil {
				tc.opts(&o)
			}
			m := e.start(o, nil)
			m.ReportHealthy()
			if _, restart := e.cycle(m); restart {
				t.Fatal("installed")
			}
			assertStatus(t, m, tc.state, tc.code)
			n := noticeOf(t, m)
			if n == nil || !strings.Contains(n.Title, tc.version) || !strings.Contains(n.Detail, tc.why) {
				t.Fatalf("notice = %+v, want %s and %q", n, tc.version, tc.why)
			}
			// A failed check later on does not take it back.
			e.feed.PublishRaw(update.ChannelStable, []byte("garbage"))
			if _, restart := e.cycle(m); restart {
				t.Fatal("installed from a broken feed")
			}
			if again := noticeOf(t, m); again == nil || again.Title != n.Title {
				t.Errorf("notice after a failed check = %+v", again)
			}
			// After a restart it is unknown until a check succeeds.
			r := e.start(o, nil)
			e.cycle(r)
			if !m.Judged() || r.Judged() || r.Status().LastCheckAt == nil {
				t.Errorf("judged: %v, after a restart and a failed check %v; status %+v", m.Judged(), r.Judged(), r.Status())
			}
			e.assertLive(e.v1, "unchanged")
		})
	}
	// The agent leaves that to its receivers.
	e := newEnv(t)
	e.publish("v2.0.0", nil)
	m := e.start(e.options(v1), nil)
	e.cycle(m)
	if o := noticeOf(t, m); o != nil {
		t.Errorf("the agent announces %+v", o)
	}
}

func TestRelayIssueTextsNameTheRelay(t *testing.T) {
	e := newEnvFor(t, update.ComponentRelay)
	if err := os.WriteFile(e.stateDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := e.start(e.options(v1), nil)
	issues, _ := m.Issues()
	if len(issues) != 1 || !strings.Contains(issues[0].Detail, "The relay keeps running") {
		t.Errorf("issues = %+v", issues)
	}
}
