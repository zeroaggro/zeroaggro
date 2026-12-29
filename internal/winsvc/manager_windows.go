//go:build windows

package winsvc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/eventlog"
	"golang.org/x/sys/windows/svc/mgr"
)

const (
	// stopTimeout is how long Stop and Uninstall wait for the service.
	stopTimeout = StopWaitHint + 30*time.Second
	// startTimeout is how long Start waits for the service to run.
	startTimeout = 30 * time.Second
	// startSettle is how long a started service must keep running: a
	// Program reports Running before it reads its config, so a setup error
	// ends it just after that. It is shorter than the first restart delay.
	startSettle = 3 * time.Second
	// recoveryReset is after how many seconds without a failure the SCM
	// starts counting failures from zero.
	recoveryReset = 24 * 60 * 60
)

// installedRecovery restarts the service after every failure (the last
// action repeats): exit code 42 after a self-update as well as a crash.
var installedRecovery = []mgr.RecoveryAction{
	{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
	{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
	{Type: mgr.ServiceRestart, Delay: 30 * time.Second},
}

// Install creates the service c, running as LocalSystem and starting
// (delayed) with Windows, with the recovery actions Supervised asks for,
// and registers its event log source. It does not start it. When a setting
// cannot be made, no service is left behind.
func (m Manager) Install(_ context.Context, c Config) error {
	if err := CheckName(c.Name); err != nil {
		return err
	}
	scm, err := connect()
	if err != nil {
		return err
	}
	defer scm.Disconnect()
	s, err := scm.CreateService(c.Name, m.Executable, mgr.Config{
		StartType:        mgr.StartAutomatic,
		DelayedAutoStart: true,
		ErrorControl:     mgr.ErrorNormal,
		DisplayName:      c.DisplayName,
		Description:      c.Description,
	}, c.Args...)
	if err != nil {
		return fmt.Errorf("create the service %s: %w", c.Name, err)
	}
	defer s.Close()
	if err := configure(s, c.PreShutdownTimeout); err != nil {
		err = fmt.Errorf("configure the service %s: %w", c.Name, err)
		if derr := s.Delete(); derr != nil {
			err = errors.Join(err, fmt.Errorf("remove it again: %w", derr))
		}
		return err
	}
	// Here, as an administrator, so that a service moved to a less
	// privileged account has its source too.
	registerEventSource(c.Name)
	return nil
}

func configure(s *mgr.Service, preShutdown time.Duration) error {
	if err := s.SetRecoveryActions(installedRecovery, recoveryReset); err != nil {
		return fmt.Errorf("recovery actions: %w", err)
	}
	if err := s.SetRecoveryActionsOnNonCrashFailures(true); err != nil {
		return fmt.Errorf("recovery actions on an error exit: %w", err)
	}
	// SERVICE_PRESHUTDOWN_INFO, which x/sys/windows does not define.
	info := struct{ timeoutMS uint32 }{uint32(preShutdown / time.Millisecond)}
	if err := windows.ChangeServiceConfig2(s.Handle, windows.SERVICE_CONFIG_PRESHUTDOWN_INFO, (*byte)(unsafe.Pointer(&info))); err != nil {
		return fmt.Errorf("preshutdown timeout: %w", err)
	}
	return nil
}

// Uninstall stops the service, waits for it, and deletes it and its event
// log source. A service that does not stop is left as it is.
func (m Manager) Uninstall(ctx context.Context, name string) error {
	return m.with(name, func(s *mgr.Service) error {
		if err := stop(ctx, name, scmService{s}); err != nil {
			return err
		}
		if err := s.Delete(); err != nil {
			return fmt.Errorf("delete the service %s: %w", name, err)
		}
		if eventSourceRegistered(name) {
			if err := eventlog.Remove(name); err != nil {
				return fmt.Errorf("the service %s is deleted, but not its event log source: %w", name, err)
			}
		}
		return nil
	})
}

// Start starts the service and checks that it keeps running for a moment.
// A service that already runs is fine. A disabled one (Stop) starts with
// Windows again, delayed, as Install set it up.
func (m Manager) Start(ctx context.Context, name string) error {
	return m.with(name, func(s *mgr.Service) error { return start(ctx, name, scmService{s}, startSettle) })
}

// Stop disables the service, stops it and waits until it has shut down
// cleanly. A service that is already stopped is fine. It stays stopped
// until Start: the SCM cannot cancel a restart it queued after a failure,
// and only a disabled service ignores it.
func (m Manager) Stop(ctx context.Context, name string) error {
	return m.with(name, func(s *mgr.Service) error { return hold(ctx, name, scmService{s}) })
}

// service is what start, hold and stop use of a service (scmService).
type service interface {
	Config() (mgr.Config, error)
	Start(args ...string) error
	Control(c svc.Cmd) (svc.Status, error)
	Query() (svc.Status, error)
	setStartType(startType uint32) error
}

type scmService struct{ *mgr.Service }

// setStartType changes nothing else, unlike mgr.Service.UpdateConfig, which
// would write the account back too; automatic means delayed.
func (s scmService) setStartType(startType uint32) error {
	const keep = windows.SERVICE_NO_CHANGE
	if err := windows.ChangeServiceConfig(s.Handle, keep, startType, keep, nil, nil, nil, nil, nil, nil, nil); err != nil || startType != mgr.StartAutomatic {
		return err
	}
	delayed := windows.SERVICE_DELAYED_AUTO_START_INFO{IsDelayedAutoStartUp: 1}
	return windows.ChangeServiceConfig2(s.Handle, windows.SERVICE_CONFIG_DELAYED_AUTO_START_INFO, (*byte)(unsafe.Pointer(&delayed)))
}

func start(ctx context.Context, name string, s service, settle time.Duration) error {
	c, err := s.Config()
	if err == nil && c.StartType == mgr.StartDisabled {
		err = s.setStartType(mgr.StartAutomatic)
	}
	if err != nil {
		return fmt.Errorf("enable the service %s: %w", name, err)
	}
	if err := s.Start(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
		return fmt.Errorf("start the service %s: %w", name, err)
	}
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	return confirmStart(ctx, name, s.Query, settle)
}

// hold disables the service before it stops it, so that no queued restart
// fits in between.
func hold(ctx context.Context, name string, s service) error {
	if err := s.setStartType(mgr.StartDisabled); err != nil {
		return fmt.Errorf("disable the service %s: %w", name, err)
	}
	if err := stop(ctx, name, s); err != nil {
		return fmt.Errorf("%w (it is disabled until its next service start)", err)
	}
	return nil
}

func stop(ctx context.Context, name string, s service) error {
	st, err := s.Control(svc.Stop)
	switch {
	case errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE):
		return nil
	case errors.Is(err, windows.ERROR_SERVICE_CANNOT_ACCEPT_CTRL) && st.State == svc.StopPending:
		// Somebody else stops it already.
	case err != nil:
		return fmt.Errorf("stop the service %s: %w", name, err)
	}
	ctx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()
	return poll(ctx, name, "stopped", s.Query, func(st svc.Status) (bool, error) { return st.State == svc.Stopped, nil })
}

// confirmStart waits until the service has been running for settle.
func confirmStart(ctx context.Context, name string, query func() (svc.Status, error), settle time.Duration) error {
	var since time.Time
	return poll(ctx, name, "running", query, func(st svc.Status) (bool, error) {
		switch st.State {
		case svc.Running:
			if since.IsZero() {
				since = time.Now()
			}
			return time.Since(since) >= settle, nil
		case svc.Stopped, svc.StopPending:
			code := st.Win32ExitCode
			if code == uint32(windows.ERROR_SERVICE_SPECIFIC_ERROR) {
				code = st.ServiceSpecificExitCode
			}
			return false, fmt.Errorf("the service %s stopped right after its start (exit code %d); its log is in the Application event log, source %s", name, code, name)
		}
		return false, nil
	})
}

// poll queries the service until done returns true or an error, or ctx
// ends; want names the state in the error.
func poll(ctx context.Context, name, want string, query func() (svc.Status, error), done func(svc.Status) (bool, error)) error {
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		st, err := query()
		if err != nil {
			return fmt.Errorf("query the service %s: %w", name, err)
		}
		if ok, err := done(st); ok || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the service %s is not %s yet: %w", name, want, ctx.Err())
		case <-tick.C:
		}
	}
}

// with calls f with the service name, which must run m.Executable.
func (m Manager) with(name string, f func(*mgr.Service) error) error {
	if err := CheckName(name); err != nil {
		return err
	}
	scm, err := connect()
	if err != nil {
		return err
	}
	defer scm.Disconnect()
	s, err := scm.OpenService(name)
	if err != nil {
		return fmt.Errorf("open the service %s: %w", name, err)
	}
	defer s.Close()
	c, err := s.Config()
	if err != nil {
		return fmt.Errorf("read the service %s: %w", name, err)
	}
	if err := m.owns(name, c.BinaryPathName); err != nil {
		return err
	}
	return f(s)
}

// owns checks that a service's command line runs m.Executable.
func (m Manager) owns(name, commandLine string) error {
	args, err := windows.DecomposeCommandLine(commandLine)
	if err != nil || len(args) == 0 {
		return fmt.Errorf("the service %s has an unreadable command line %q", name, commandLine)
	}
	if strings.EqualFold(args[0], m.Executable) {
		return nil
	}
	a, errA := os.Stat(args[0])
	b, errB := os.Stat(m.Executable)
	if errA == nil && errB == nil && os.SameFile(a, b) {
		return nil
	}
	return fmt.Errorf("the service %s runs %s, not this program (%s): use that one, or sc.exe", name, args[0], m.Executable)
}

func connect() (*mgr.Mgr, error) {
	scm, err := mgr.Connect()
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return nil, fmt.Errorf("connect to the service control manager: %w (run this from an elevated prompt)", err)
	}
	if err != nil {
		return nil, fmt.Errorf("connect to the service control manager: %w", err)
	}
	return scm, nil
}
