package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/config"
	"github.com/zeroaggro/zeroaggro/internal/selfupdate"
	"github.com/zeroaggro/zeroaggro/internal/winsvc"
)

// The relay as a native Windows service (issue #77): what the service runs
// (serviceProgram) and the command that manages it (serviceCommand). See
// docs/relay-operations.md, "Install as a Windows service".

// defaultServiceName is the service's name, and its event log source.
const defaultServiceName = "zeroaggro-relay"

// preShutdownTimeout is how long Windows waits for the relay at a system
// shutdown: longer than winsvc.StopWaitHint, which covers the drain
// (shutdownTimeout), the cancelled deliveries and the database's close.
// Windows' own default (10 s) would cut the drain off.
const preShutdownTimeout = 45 * time.Second

// serviceProgram is the relay as the service control manager runs it: a
// stop request takes the place of the signals (run). args are the flags on
// the service's command line.
func serviceProgram(args []string) winsvc.Program {
	return winsvc.Program{
		Name:        defaultServiceName,
		PreShutdown: true,
		Run: func(ctx context.Context, stderr io.Writer, log *slog.Logger) int {
			return relayMain(args, io.Discard, stderr, log, func(configPath string, log *slog.Logger) error {
				return runRelay(ctx, configPath, log)
			})
		},
	}
}

const serviceUsage = `usage (Windows, from an elevated prompt):
  zeroaggro-relay service install [-config FILE] [-name NAME]
  zeroaggro-relay service uninstall [-name NAME]
  zeroaggro-relay service start [-name NAME]
  zeroaggro-relay service stop [-name NAME]
install makes this executable a service that starts with Windows; it does
not start it yet. NAME defaults to zeroaggro-relay. stop also disables the
service, so that nothing but start runs it again, not even a reboot; start
enables it. uninstall stops the service first and leaves the config, the
database and the binary alone.
`

// serviceManager manages the relay's Windows service (winsvc.Manager).
type serviceManager interface {
	Install(ctx context.Context, c winsvc.Config) error
	Uninstall(ctx context.Context, name string) error
	Start(ctx context.Context, name string) error
	Stop(ctx context.Context, name string) error
}

// serviceCommand runs "service <op>" and returns the exit code; ok is false
// when args is not that command.
func serviceCommand(args []string, stdout, stderr io.Writer) (code int, ok bool) {
	if len(args) == 0 || args[0] != "service" {
		return 0, false
	}
	exe, err := selfupdate.Executable()
	if err != nil {
		fmt.Fprintln(stderr, "cannot locate the relay binary:", err)
		return 1, true
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runServiceCommand(ctx, args[1:], winsvc.Manager{Executable: exe}, stdout, stderr), true
}

// runServiceCommand returns 0 on success, 1 when the operation failed and
// 2 on a usage or config error.
func runServiceCommand(ctx context.Context, args []string, m serviceManager, stdout, stderr io.Writer) int {
	op := ""
	if len(args) > 0 {
		op, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet("service "+op, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, serviceUsage) }
	name := fs.String("name", defaultServiceName, "the service's name")
	configPath := new(string)
	var act func() error
	var done string
	switch op {
	case "install":
		fs.StringVar(configPath, "config", "relay.json", "path to the relay config (JSON)")
		act = func() error { return installService(ctx, m, *name, *configPath, stderr) }
		done = "installed; start it with: zeroaggro-relay service start"
	case "uninstall":
		act = func() error { return m.Uninstall(ctx, *name) }
		done = "stopped and uninstalled"
	case "start":
		act = func() error { return m.Start(ctx, *name) }
		done = "is running"
	case "stop":
		act = func() error { return m.Stop(ctx, *name) }
		done = "is stopped and disabled, also after a reboot; run it again with: zeroaggro-relay service start"
	default:
		fs.Usage()
		return 2
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return 2
	}
	if err := winsvc.CheckName(*name); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if (op == "install" || op == "stop") && *name != defaultServiceName {
		done += " -name " + *name
	}
	switch err := act(); {
	case errors.Is(err, errServiceConfig):
		fmt.Fprintln(stderr, err)
		return 2
	case err != nil:
		fmt.Fprintf(stderr, "service %s failed: %v\n", op, err)
		return 1
	}
	fmt.Fprintf(stdout, "service %s %s\n", *name, done)
	return 0
}

// errServiceConfig is a relay config the service could not run with.
var errServiceConfig = errors.New("the service cannot use this config")

// installService installs the service name for the relay config at
// configPath. A service starts in Windows' system directory, so the config
// path is made absolute and db_path must be absolute already. Anything else
// wrong with the config is only a warning: it may name secrets that only
// the service's environment or account has.
func installService(ctx context.Context, m serviceManager, name, configPath string, stderr io.Writer) error {
	abs, err := filepath.Abs(configPath)
	if err != nil {
		return fmt.Errorf("%w: %w", errServiceConfig, err)
	}
	if _, err := config.LoadDBPath(abs); err != nil {
		return fmt.Errorf("%w: %w", errServiceConfig, err)
	}
	if _, err := config.Load(abs); err != nil {
		fmt.Fprintf(stderr, "WARN: the relay would not start with this config here; the service will only if its environment differs: %v\n", err)
	}
	return m.Install(ctx, winsvc.Config{
		Name:               name,
		DisplayName:        displayName(name),
		Description:        "ZeroAggro home relay: receives agent reports on the LAN, notifies and serves the dashboard.",
		Args:               []string{"-config", abs},
		PreShutdownTimeout: preShutdownTimeout,
	})
}

// displayName is the name the Services console shows. Windows wants it
// unique, so a service with a name of its own shows that too.
func displayName(name string) string {
	if name == defaultServiceName {
		return "ZeroAggro relay"
	}
	return "ZeroAggro relay (" + name + ")"
}
