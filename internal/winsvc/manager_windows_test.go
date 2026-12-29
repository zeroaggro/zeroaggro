//go:build windows

package winsvc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// What Install configures is what Supervised asks for, so an installed
// service updates itself.
func TestInstalledRecoveryIsSupervised(t *testing.T) {
	if !restartsOnExit(installedRecovery, true) {
		t.Fatal("an installed service would count as unsupervised")
	}
	for _, a := range installedRecovery {
		if a.Delay <= startSettle {
			t.Errorf("restart after %v hides a failed start (%v) from Start", a.Delay, startSettle)
		}
	}
}

// A service that runs another program is never touched.
func TestManagerOwns(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "zeroaggro relay.exe")
	other := filepath.Join(dir, "other.exe")
	for _, p := range []string{exe, other} {
		if err := os.WriteFile(p, []byte(p), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(dir, "link.exe")
	if err := os.Link(exe, link); err != nil {
		t.Fatal(err)
	}
	m := Manager{Executable: exe}
	for line, want := range map[string]bool{
		`"` + exe + `" -config "C:\a b\relay.json"`:                true,
		`"` + strings.ToUpper(exe) + `"`:                           true,
		`"` + link + `" -config x`:                                 true,
		`"` + other + `" -config x`:                                false,
		`"` + filepath.Join(dir, "gone.exe") + `"`:                 false,
		`C:\Windows\System32\svchost.exe -k netsvcs "` + exe + `"`: false,
	} {
		if err := m.owns("x", line); (err == nil) != want {
			t.Errorf("owns(%s) = %v, want %v", line, err, want)
		}
	}
}

// statuses answers one status per query and repeats the last one.
func statuses(sts ...svc.Status) func() (svc.Status, error) {
	return func() (svc.Status, error) {
		st := sts[0]
		if len(sts) > 1 {
			sts = sts[1:]
		}
		return st, nil
	}
}

func TestConfirmStart(t *testing.T) {
	pending, running := svc.Status{State: svc.StartPending}, svc.Status{State: svc.Running}
	const settle = 250 * time.Millisecond
	if err := confirmStart(t.Context(), "x", statuses(pending, running), settle); err != nil {
		t.Errorf("a running service: %v", err)
	}
	failed := svc.Status{State: svc.Stopped, Win32ExitCode: uint32(windows.ERROR_SERVICE_SPECIFIC_ERROR), ServiceSpecificExitCode: 1}
	if err := confirmStart(t.Context(), "x", statuses(pending, running, failed), settle); err == nil || !strings.Contains(err.Error(), "exit code 1)") {
		t.Errorf("a config error: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), settle)
	defer cancel()
	if err := confirmStart(ctx, "x", statuses(pending), settle); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a hanging start: %v", err)
	}
}

// fakeService is a service in the SCM's hands. A restart may be queued at
// any time, so a stop counts only once the service is disabled.
type fakeService struct {
	startType uint32
	st        svc.Status
}

func (f *fakeService) Config() (mgr.Config, error)   { return mgr.Config{StartType: f.startType}, nil }
func (f *fakeService) Query() (svc.Status, error)    { return f.st, nil }
func (f *fakeService) setStartType(typ uint32) error { f.startType = typ; return nil }
func (f *fakeService) Start(...string) error {
	if f.startType == mgr.StartDisabled {
		return windows.ERROR_SERVICE_DISABLED
	}
	f.st.State = svc.Running
	return nil
}
func (f *fakeService) Control(svc.Cmd) (svc.Status, error) {
	if f.startType != mgr.StartDisabled {
		return f.st, errors.New("a queued restart can still fire")
	}
	if f.st.State == svc.Stopped {
		return f.st, windows.ERROR_SERVICE_NOT_ACTIVE
	}
	f.st.State = svc.Stopped
	return f.st, nil
}

// A stopped service stays stopped until Start enables it, also when it was
// between two restarts after a failure. A start type the operator chose stays.
func TestStopHoldsUntilStart(t *testing.T) {
	for _, state := range []svc.State{svc.Stopped, svc.Running} {
		f := &fakeService{startType: mgr.StartAutomatic, st: svc.Status{State: state}}
		if err := hold(t.Context(), "x", f); err != nil || f.startType != mgr.StartDisabled || f.st.State != svc.Stopped {
			t.Errorf("stop in state %d: %v, %+v", state, err, f)
		}
		if err := start(t.Context(), "x", f, 0); err != nil || f.startType != mgr.StartAutomatic || f.st.State != svc.Running {
			t.Errorf("start: %v, %+v", err, f)
		}
	}
	f := &fakeService{startType: mgr.StartManual, st: svc.Status{State: svc.Stopped}}
	if err := start(t.Context(), "x", f, 0); err != nil || f.startType != mgr.StartManual {
		t.Errorf("manual: %v, start type %d", err, f.startType)
	}
}

// Every operation checks the name before it reaches the SCM.
func TestManagerRefusesBadNames(t *testing.T) {
	m, ctx := Manager{Executable: `C:\x.exe`}, t.Context()
	for op, err := range map[string]error{
		"install": m.Install(ctx, Config{Name: `a\b`}), "uninstall": m.Uninstall(ctx, `a\b`),
		"start": m.Start(ctx, `a\b`), "stop": m.Stop(ctx, `a\b`),
	} {
		if err == nil || !strings.Contains(err.Error(), "invalid service name") {
			t.Errorf("%s: %v", op, err)
		}
	}
}
