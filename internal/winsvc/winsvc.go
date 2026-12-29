// Package winsvc runs a program of this repository as a native Windows
// service and manages that service: the agent (issue #113) and the relay
// (issue #77) share it.
//
//   - Run hands a Program to the service control manager (SCM) when the
//     process was started by it: stop requests end the program's context,
//     its exit code becomes the service's, and its log goes to the Windows
//     Event Log.
//   - Supervised reports whether the service manager starts the program
//     again after it exits for a self-update, on every platform.
//   - Manager installs, uninstalls, starts and stops the service.
//
// The package builds everywhere, so callers need no build tags: outside
// Windows, Run never takes over and a Manager returns ErrUnsupported.
package winsvc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"time"
)

// Program is a program that can run as a Windows service.
type Program struct {
	// Name names the event log source when the SCM passes no service name
	// (it always does).
	Name string
	// PreShutdown also asks for the SCM's preshutdown notification, which
	// comes before a system shutdown ends any service and may take as long
	// as the service's preshutdown timeout. Windows' default for that is
	// only 10 s, so a program that sets it needs a service that Manager
	// installed (Config.PreShutdownTimeout).
	PreShutdown bool
	// Run runs the program until ctx ends and returns its exit code; it
	// must have released everything by then, because the service counts as
	// stopped afterwards. log and stderr both write to the event log;
	// every Write to stderr is one error event.
	Run func(ctx context.Context, stderr io.Writer, log *slog.Logger) int
}

// StopWaitHint is how long the SCM is told to wait for a clean stop. A
// Program must stop within it.
const StopWaitHint = 30 * time.Second

// exitStatus is what a service whose program ended with code reports to the
// SCM; stopping says whether the SCM had asked it to stop. A stop that was
// asked for is always clean: it must never trigger the recovery actions,
// even if the program wanted a restart meanwhile (an update that finished;
// the next start verifies it). Any other non-zero code is a
// service-specific error, which the recovery actions act on.
func exitStatus(stopping bool, code int) (specific bool, exitCode uint32) {
	if stopping || code == 0 {
		return false, 0
	}
	return true, uint32(code)
}

// ErrUnsupported is every Manager method's error outside Windows.
var ErrUnsupported = errors.New("Windows services can only be managed on Windows")

// Manager manages the Windows services that run one executable. All its
// methods need administrator rights. It refuses to touch a service that
// runs another program, so a mistyped name cannot stop or delete one.
type Manager struct {
	// Executable is the absolute path of the program.
	Executable string
}

// Config is a service to install.
type Config struct {
	// Name is the service's name and its event log source (CheckName).
	Name        string
	DisplayName string
	Description string
	// Args are the program's arguments at every start.
	Args []string
	// PreShutdownTimeout is how long a system shutdown waits for the
	// service to stop; it must exceed the program's own drain.
	PreShutdownTimeout time.Duration
}

var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,79}$`)

// CheckName reports whether name can name a service here. It is stricter
// than Windows, because the name is also a registry key (the event log
// source) and appears in command lines.
func CheckName(name string) error {
	if !validName.MatchString(name) {
		return fmt.Errorf("invalid service name %q: use 1 to 80 letters, digits, '.', '_' or '-', starting with a letter or digit", name)
	}
	return nil
}
