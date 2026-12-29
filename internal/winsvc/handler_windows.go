//go:build windows

package winsvc

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/eventlog"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/zeroaggro/zeroaggro/internal/selfupdate"
)

// Run runs p under the Windows service control manager when the process is
// a service; ok is false otherwise (a console start). Logging goes to the
// Windows Event Log (Application log, source = the service name): a service
// has no console, and the event log is capped and rotated by Windows, needs
// no directory of its own and works before the config is loaded.
func Run(p Program) (code int, ok bool) {
	isService, err := svc.IsWindowsService()
	if err != nil || !isService {
		return 0, false
	}
	h := &handler{name: p.Name, preShutdown: p.PreShutdown, run: func(ctx context.Context, name string) int {
		// Set before the program starts, on the goroutine that runs it.
		serviceName = name
		w := openEventLog(name)
		defer w.Close()
		return p.Run(ctx, w, w.logger())
	}}
	if err := svc.Run(p.Name, h); err != nil {
		return 1, true
	}
	return h.code, true
}

// serviceName is the name the SCM started the program under; empty for a
// console start.
var serviceName string

// Supervised reports whether the SCM starts the program again after it exits
// with selfupdate.ExitRestart. Running as a service is not enough: Execute
// turns that exit into a service-specific error, and the SCM restarts the
// service only when its recovery actions say so (sc.exe failure ... actions=
// restart/...) and apply to exits with an error code (sc.exe failureflag 1).
// Without them an auto update would stop the program for good, so it counts
// as unsupervised (updates only notify), with a warning saying why.
func Supervised(log *slog.Logger) bool {
	if serviceName == "" || !selfupdate.Supervised() {
		return false
	}
	actions, onNonCrash, err := recoveryActions(serviceName)
	if err != nil {
		log.Warn("self-update: cannot read the service's recovery actions; auto updates only notify",
			"service", serviceName, "error", err)
		return false
	}
	if !restartsOnExit(actions, onNonCrash) {
		log.Warn("self-update: the service is not restarted after it exits for an update; auto updates only notify. "+
			"Configure it with: sc.exe failure "+serviceName+" reset= 86400 actions= restart/5000/restart/5000/restart/5000; "+
			"sc.exe failureflag "+serviceName+" 1",
			"service", serviceName)
		return false
	}
	return true
}

// restartsOnExit reports whether recovery actions restart the service after
// every failure, including an exit with a service-specific error code: at
// least one action, every action a restart (the last one repeats for later
// failures), and actions on non-crash failures enabled.
func restartsOnExit(actions []mgr.RecoveryAction, onNonCrash bool) bool {
	if !onNonCrash || len(actions) == 0 {
		return false
	}
	for _, a := range actions {
		if a.Type != mgr.ServiceRestart {
			return false
		}
	}
	return true
}

// recoveryActions reads a service's recovery actions with query-only access
// (mgr.Connect would ask the SCM for full access, which a service running
// as a less privileged account does not have).
func recoveryActions(name string) ([]mgr.RecoveryAction, bool, error) {
	scm, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return nil, false, err
	}
	defer windows.CloseServiceHandle(scm)
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, false, err
	}
	h, err := windows.OpenService(scm, p, windows.SERVICE_QUERY_CONFIG)
	if err != nil {
		return nil, false, err
	}
	s := &mgr.Service{Name: name, Handle: h}
	defer s.Close()
	actions, err := s.RecoveryActions()
	if err != nil {
		return nil, false, err
	}
	onNonCrash, err := s.RecoveryActionsOnNonCrashFailures()
	if err != nil {
		return nil, false, err
	}
	return actions, onNonCrash, nil
}

// handler adapts a Program to svc.Handler.
type handler struct {
	// name is the service name when the SCM passes none.
	name        string
	preShutdown bool
	// run runs the program until ctx ends and returns its exit code; name
	// is the service name.
	run func(ctx context.Context, name string) int
	// code is the program's exit code once Execute returned.
	code int
}

// Execute implements svc.Handler. Stop, Shutdown and PreShutdown cancel the
// program and report Stopped once it has shut down cleanly, with exit code
// 0. When the program ends on its own (a restart request after a
// self-update or a rollback, or a setup error) its exit code becomes a
// service-specific error (exitStatus), so the SCM's recovery actions
// (sc.exe failure, with failureflag 1) start it again.
func (s *handler) Execute(args []string, req <-chan svc.ChangeRequest, status chan<- svc.Status) (svcSpecificEC bool, exitCode uint32) {
	name := s.name
	if len(args) > 0 && args[0] != "" {
		name = args[0]
	}
	status <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan int, 1)
	go func() { done <- s.run(ctx, name) }()
	running := svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	if s.preShutdown {
		running.Accepts |= svc.AcceptPreShutdown
	}
	status <- running
	stopping := false
	for {
		select {
		case s.code = <-done:
			return exitStatus(stopping, s.code)
		case c := <-req:
			switch c.Cmd {
			case svc.Interrogate:
				status <- c.CurrentStatus
			case svc.Stop, svc.Shutdown, svc.PreShutdown:
				if !stopping {
					stopping = true
					status <- svc.Status{State: svc.StopPending, WaitHint: uint32(StopWaitHint / time.Millisecond)}
					cancel()
				}
			}
		}
	}
}

// openEventLog opens the Application log with source name, registering the
// source first when it is missing (LocalSystem may; under a less privileged
// account the registration fails and Windows still records the events, only
// with a "description not found" preamble). Without an event log the
// program runs without logs.
func openEventLog(name string) eventLogWriter {
	registerEventSource(name)
	l, err := eventlog.Open(name)
	if err != nil {
		return eventLogWriter{}
	}
	return eventLogWriter{sink: l}
}

// registerEventSource registers the event log source name if it is missing,
// as well as it can.
func registerEventSource(name string) {
	if !eventSourceRegistered(name) {
		_ = eventlog.InstallAsEventCreate(name, eventlog.Error|eventlog.Warning|eventlog.Info)
	}
}

func eventSourceRegistered(name string) bool {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE,
		`SYSTEM\CurrentControlSet\Services\EventLog\Application\`+name, registry.QUERY_VALUE)
	if err != nil {
		return !errors.Is(err, registry.ErrNotExist)
	}
	k.Close()
	return true
}
