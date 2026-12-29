// Command zeroaggro-updater updates one ZeroAggro Docker service (the cloud
// or the relay) on its host from the signed release feed (ADR 0010). It is
// a oneshot: a systemd timer starts it, it does one run and exits. In a
// container next to the relay (the sidecar mode, docs/host-updater.md,
// "Sidecar") -interval makes it loop instead.
//
// Usage:
//
//	zeroaggro-updater -config /etc/zeroaggro/updater.yaml
//	zeroaggro-updater -config /etc/zeroaggro/updater.yaml -interval 1h
//	zeroaggro-updater -config /etc/zeroaggro/updater.yaml -clear-backoff
//	zeroaggro-updater -config /etc/zeroaggro/updater.yaml -self-check -envelope FILE
//	/usr/local/bin/zeroaggro-updater.prev -self-guard
//	zeroaggro-updater -version
//
// -interval D (5m to 1h) runs again D plus a random delay of up to a
// quarter of D (at most 15 minutes) after each run ends, like the hourly
// timer with its RandomizedDelaySec. Each run is a whole oneshot run: it
// reloads the config, takes the same state lock and reports; its exit
// code is logged ("run finished", exit_code). SIGINT or SIGTERM between
// runs ends the process at once, during a run once the run is done (see
// below); it exits with the last run's code. A bad config at the first
// run exits 2; a later one is logged and tried again at the next run.
//
// -clear-backoff only forgets the wait after a failed rollback-unsafe
// attempt (status code unsafe_backoff), so the next run tries the release
// again, and exits; it changes nothing else. It waits up to five minutes for
// a run that holds the state lock, so "-clear-backoff && systemctl start
// zeroaggro-updater" works while the timer's run is still going.
//
// -self-check is what a new release of the updater must pass before it
// replaces the installed binary; the installed updater runs it with this
// fixed command line. It loads every updater config of the host and their
// state files like their runs, verifies the feed envelope FILE (written by
// the installing run) with its own release keys, checks that the release
// is its own, reads the self state, prints "zeroaggro-updater <version>
// self-check ok" and exits 0, or exits 1 (hostupdate.SelfCheck).
// -self-guard is the start guard the units run from the previous binary
// before every start (ExecStartPre): it counts the starts of a new binary
// and puts the previous one back when the new one did not complete a run
// with a good feed check in two starts. It always exits 0, so the unit
// starts in any case; a failure shows in its log line and in the next
// run's status (hostupdate.SelfGuard).
//
// One run checks the feed, and when the policy allows an install it runs the
// backup hook, pulls <repository>@<digest> from the verified manifest,
// records the pending update, points the Compose service at the digest
// through the override compose file, and waits for the service to stay healthy.
// A version that does not become healthy is rolled back and never tried
// again. Last, the run updates the updater itself from the feed's tools[]
// (self_update in the config; docs/host-updater.md, "Updating the
// updater"); that never changes the exit code. Then it reports the result to the cloud like an agent (heartbeat
// with the update status, snapshot of its standing issues), falling back
// to the home relay; a report that fails is logged and changes nothing.
// See internal/hostupdate for the details and docs/host-updater.md for the
// config and the operation.
//
// Exit codes:
//
//	0   nothing went wrong (also: nothing to do, notify only, deferred)
//	1   the run failed; status.json in the state directory has the code
//	2   bad usage or config
//	3   a new version failed and the previous one runs again
//	75  another run holds the lock (EX_TEMPFAIL)
//
// SIGINT or SIGTERM cancels the run until it records the pending update.
// From then on the run finishes the switch, the health check and a
// rollback, for a rollback-unsafe release also the database snapshot and
// swap (each bounded by its own timeout; together at most twice
// rollback_timeout plus database.snapshot_timeout plus 30 minutes), so give
// the systemd unit a TimeoutStopSec of at least that. A run killed
// anyway (also while a rollback pulls a removed image again) leaves its
// pending record; the next run settles it. A signal also ends the report
// at once; the next run reports the persisted state.
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"os/signal"
	"regexp"
	"runtime"
	"syscall"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/hostupdate"
	"github.com/zeroaggro/zeroaggro/pkg/buildinfo"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// Exit codes.
const (
	exitOK         = 0
	exitFailed     = 1
	exitUsage      = 2
	exitRolledBack = 3
	exitBusy       = 75
)

// Bounds of -interval: at least 5 minutes, so a failing run does not
// hammer the feed or the service, and at most an hour, so the reports stay
// within the Dead-Man's-Switch's three report intervals as with the timer.
const (
	minInterval = 5 * time.Minute
	maxInterval = time.Hour
	maxJitter   = 15 * time.Minute
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run is the command without the process around it.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("zeroaggro-updater", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", hostupdate.DefaultConfigPath, "path to the updater config (YAML)")
	showVersion := fs.Bool("version", false, "print the version and exit")
	clearBackoff := fs.Bool("clear-backoff", false, "forget the wait after a failed rollback-unsafe attempt, so the next run tries again, and exit")
	interval := fs.Duration("interval", 0, "run every interval (5m..1h, plus a random delay) instead of once: the sidecar mode")
	selfCheck := fs.Bool("self-check", false, "check that this binary works with the host's configs, state and the feed -envelope, print the result and exit")
	envelope := fs.String("envelope", "", "with -self-check: the feed envelope the installing run verified")
	selfGuard := fs.Bool("self-guard", false, "the units' start guard, run from <binary>.prev: count the new binary's starts, put the previous one back after two failed ones; always exits 0")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "zeroaggro-updater: unexpected arguments %q\n", fs.Args())
		return exitUsage
	}
	if *interval != 0 && (*interval < minInterval || *interval > maxInterval) {
		fmt.Fprintf(stderr, "zeroaggro-updater: -interval must be between %v and %v, got %v\n", minInterval, maxInterval, *interval)
		return exitUsage
	}
	if *interval != 0 && *clearBackoff {
		fmt.Fprintln(stderr, "zeroaggro-updater: -clear-backoff runs once; it does not take -interval")
		return exitUsage
	}
	if n := countTrue(*interval != 0, *clearBackoff, *selfCheck, *selfGuard); n > 1 {
		fmt.Fprintln(stderr, "zeroaggro-updater: -interval, -clear-backoff, -self-check and -self-guard exclude each other")
		return exitUsage
	}
	if *showVersion {
		fmt.Fprintln(stdout, buildinfo.Line("zeroaggro-updater"))
		return exitOK
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	if runtime.GOOS == "windows" {
		log.Error("the updater runs only on the Linux Docker hosts of the cloud and the relay")
		return exitUsage
	}
	if *envelope != "" && !*selfCheck {
		fmt.Fprintln(stderr, "zeroaggro-updater: -envelope goes with -self-check")
		return exitUsage
	}
	if *selfGuard {
		return guard(log)
	}
	if *selfCheck {
		if err := hostupdate.SelfCheck(hostupdate.SelfCheckOptions{
			ConfigPath: *configPath, ConfigDir: hostupdate.DefaultConfigDir,
			Envelope: *envelope, StateDir: hostupdate.DefaultSelfStateDir,
			Keys: update.TrustedKeys(), Version: buildinfo.Version, Executable: "/proc/self/exe",
		}); err != nil {
			log.Error("self-check failed", "err", err)
			return exitFailed
		}
		fmt.Fprint(stdout, hostupdate.SelfCheckLine(buildinfo.Version))
		return exitOK
	}
	if *interval != 0 {
		return loop(ctx, log, *interval, func() int { return once(ctx, log, *configPath) }, sleepCtx)
	}
	if !*clearBackoff {
		return once(ctx, log, *configPath)
	}
	cfg, err := hostupdate.LoadConfig(*configPath)
	if err != nil {
		log.Error("config", "err", err)
		return exitUsage
	}
	version, err := hostupdate.ClearBackoff(cfg)
	switch {
	case err != nil:
		log.Error("could not clear the wait", "err", err)
		return exitFailed
	case version == "":
		log.Info("no rollback-unsafe attempt was waiting")
	default:
		log.Info("cleared the wait; the next run tries the release again", "version", version)
	}
	return exitOK
}

// loop is the sidecar mode: runOnce, then again after interval plus a
// random delay, until ctx ends; it returns the last run's exit code. A
// bad config at the first run ends it.
func loop(ctx context.Context, log *slog.Logger, interval time.Duration, runOnce func() int, sleep func(context.Context, time.Duration) error) int {
	for first := true; ; first = false {
		code := runOnce()
		if first && code == exitUsage {
			return code
		}
		if ctx.Err() != nil {
			return code
		}
		wait := interval + jitter(interval)
		log.Info("run finished", "exit_code", code, "next_run", time.Now().Add(wait).UTC().Format(time.RFC3339))
		if sleep(ctx, wait) != nil {
			return code
		}
	}
}

// jitter is a random delay of up to a quarter of interval, at most
// maxJitter: it spreads the hosts' feed requests like the timer's
// RandomizedDelaySec.
func jitter(interval time.Duration) time.Duration {
	return rand.N(min(interval/4, maxJitter) + 1)
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// once is one run: load the config, update, report.
func once(ctx context.Context, log *slog.Logger, configPath string) int {
	cfg, err := hostupdate.LoadConfig(configPath)
	if err != nil {
		log.Error("config", "err", err)
		return exitUsage
	}
	docker := hostupdate.NewDocker(cfg)
	id := selfContainerID()
	if id != "" {
		docker.RefuseContainer(id)
	}
	res := hostupdate.Run(ctx, hostupdate.Options{
		Config:        cfg,
		Runtime:       docker,
		RollbackPoint: hostupdate.NewRollbackPoint(cfg, docker),
		Logger:        log,
		Self:          hostupdate.HostSelf(configPath, buildinfo.Version, id != ""),
	})
	// The outcome is decided and in status.json, and the lock is free: the
	// report cannot change either, so its failure is only logged.
	if cfg.Report.Disabled {
		log.Warn("reporting is disabled (report.disabled); no Dead-Man's-Switch watches this updater")
	} else if err := hostupdate.SendReport(ctx, hostupdate.ReportOptions{
		Config: cfg, Result: res, Version: buildinfo.Version, Logger: log,
	}); err != nil {
		log.Error("could not report the run; the next run reports again", "error", err)
	}
	return exitCode(res.Outcome)
}

// guard is -self-guard. It always returns exitOK: the unit must start
// whatever the guard found (systemd ignores its exit code anyway, "-"). It
// logs its result at every start, so the journal shows the guard ran.
func guard(log *slog.Logger) int {
	exe, err := os.Executable()
	if err != nil {
		log.Error("self-guard: cannot find its own binary", "err", err)
		return exitOK
	}
	res, err := hostupdate.SelfGuard(hostupdate.GuardOptions{
		Executable:   exe,
		Binary:       hostupdate.DefaultSelfBinary,
		StateDir:     hostupdate.DefaultSelfStateDir,
		InvocationID: os.Getenv("INVOCATION_ID"),
		Logger:       log,
	})
	if err != nil {
		log.Error("self-guard failed; the unit starts the installed binary, and nothing puts a broken new one back", "result", string(res), "err", err)
		return exitOK
	}
	log.Info("self-guard", "result", string(res))
	return exitOK
}

func countTrue(bs ...bool) int {
	n := 0
	for _, b := range bs {
		if b {
			n++
		}
	}
	return n
}

// containerIDInMountinfo is the container ID in the bind mount of the
// container's /etc/hostname, which the Docker engine puts under
// .../containers/<id>/hostname.
var containerIDInMountinfo = regexp.MustCompile(`/containers/([0-9a-f]{64})/hostname `)

// selfContainerID is this process's Docker container ID, or "" outside a
// container (or when it cannot tell): the updater refuses to update its
// own container (hostupdate.Docker.RefuseContainer).
func selfContainerID() string {
	raw, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return ""
	}
	return containerIDFromMountinfo(raw)
}

func containerIDFromMountinfo(raw []byte) string {
	for line := range bytes.Lines(raw) {
		if m := containerIDInMountinfo.FindSubmatch(line); m != nil {
			return string(m[1])
		}
	}
	return ""
}

// exitCode maps a run's outcome to the process exit code.
func exitCode(o hostupdate.Outcome) int {
	switch o {
	case hostupdate.OutcomeOK:
		return exitOK
	case hostupdate.OutcomeRolledBack:
		return exitRolledBack
	case hostupdate.OutcomeBusy:
		return exitBusy
	default:
		return exitFailed
	}
}
