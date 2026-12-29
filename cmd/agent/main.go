// Command zeroaggro-agent reports host health and local metrics to a
// ZeroAggro receiver (cloud, with the home relay as fallback). It only makes
// outbound HTTPS calls; see docs/adr/0002-agent-ingest-http.md.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	// Embed the IANA zone database: update.window may name a zone, and
	// Windows hosts (and minimal images) have no system copy.
	_ "time/tzdata"

	"github.com/zeroaggro/zeroaggro/internal/agent/clockskew"
	"github.com/zeroaggro/zeroaggro/internal/agent/collector"
	"github.com/zeroaggro/zeroaggro/internal/agent/config"
	"github.com/zeroaggro/zeroaggro/internal/agent/ingest"
	"github.com/zeroaggro/zeroaggro/internal/agent/runner"
	"github.com/zeroaggro/zeroaggro/internal/selfupdate"
	"github.com/zeroaggro/zeroaggro/internal/updatepolicy"
	"github.com/zeroaggro/zeroaggro/internal/winsvc"
	"github.com/zeroaggro/zeroaggro/pkg/buildinfo"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// requestTimeout bounds one HTTP request to a receiver. With 4 attempts per
// endpoint it keeps an unresponsive endpoint to about one minute (ADR 0002).
const requestTimeout = 15 * time.Second

func main() {
	if code, ok := winsvc.Run(winsvc.Program{
		Name: "zeroaggro-agent",
		// The flags come from the service's command line (binPath=).
		Run: func(ctx context.Context, stderr io.Writer, log *slog.Logger) int {
			return runAgent(ctx, os.Args[1:], io.Discard, stderr, log)
		},
	}); ok {
		os.Exit(code)
	}
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is the agent started from a shell or by systemd: it stops on SIGINT
// or SIGTERM and logs to stderr.
func run(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runAgent(ctx, args, stdout, stderr, slog.New(slog.NewTextHandler(stderr, nil)))
}

// runAgent parses args and runs the agent until ctx ends. It returns the
// process exit code: 0, 1 (invalid configuration or setup), 2 (bad flags)
// or selfupdate.ExitRestart (the service manager starts it again, after a
// self-update or a rollback).
func runAgent(ctx context.Context, args []string, stdout, stderr io.Writer, log *slog.Logger) int {
	fs := flag.NewFlagSet("zeroaggro-agent", flag.ContinueOnError)
	// Buffered and written once: under the Windows service every Write to
	// stderr is one event, and the usage text has a line per flag.
	var usage bytes.Buffer
	fs.SetOutput(&usage)
	configPath := fs.String("config", "zeroaggro-agent.yaml", "path to the YAML config file")
	once := fs.Bool("once", false, "send one heartbeat and one collect round, then exit")
	showVersion := fs.Bool("version", false, "print the version and exit")
	checkConfig := fs.Bool("check-config", false, "validate the config file, print \"config ok\" or the error, and exit (no network I/O)")
	updateGuard := fs.Bool("update-guard", false, "systemd ExecStartPre= of <binary>.prev: roll back a new version that keeps failing to start; always exits 0")
	updateSelfTest := fs.Bool("update-selftest", false, "check that this binary can use the config and the self-update state, exit 0 or 1 (no network I/O)")
	if err := fs.Parse(args); err != nil {
		_, _ = stderr.Write(usage.Bytes())
		return 2
	}
	if *showVersion {
		fmt.Fprintln(stdout, buildinfo.Line("zeroaggro-agent"))
		return 0
	}

	cfg, err := config.Load(*configPath)
	switch {
	case *checkConfig:
		if err != nil {
			fmt.Fprintf(stderr, "invalid configuration: %v\n", err)
			return 1
		}
		warnCleartext(log, cfg)
		fmt.Fprintln(stdout, "config ok")
		return 0
	case *updateGuard:
		runUpdateGuard(log, cfg, err)
		return 0
	case *updateSelfTest:
		if err == nil {
			err = selfupdate.RunSelfTest(updateSettings(cfg).StateDir)
		}
		if err != nil {
			fmt.Fprintf(stderr, "update self-test failed: %v\n", err)
			return 1
		}
		return 0
	case err != nil:
		log.Error("invalid configuration", "error", err)
		return 1
	}

	warnCleartext(log, cfg)

	// The self-updater settles a pending update before anything is sent.
	// -once never updates.
	var upd updater
	if !*once {
		var restart bool
		upd, restart = startUpdater(ctx, log, cfg, *configPath)
		if restart {
			return selfupdate.ExitRestart
		}
	}

	// Every accepted request (heartbeat, collect round, mirror) compares
	// the agent's clock with the receiver's; the clock collector reports it.
	clock := clockskew.NewMonitor(log)
	httpTransport := ingest.NewHTTPTransport(buildinfo.Version, requestTimeout)
	httpTransport.ObserveAcks(clock.Observe)
	var transport ingest.Transport = httpTransport
	collectors := collector.FromConfig(cfg, collector.NewSystemProbe(), clock, log)
	var updateStatus func() protocol.UpdateStatus
	if upd != nil {
		// Any receiver that accepts a request, primary or fallback, proves
		// that this version works (and commits a verifying update).
		transport = acceptedTransport{Transport: httpTransport, accepted: upd.ReportHealthy}
		collectors = append(collectors, collector.NewUpdate(cfg.UpdateSourceID(), upd.Issues))
		updateStatus = upd.Status
	}

	client, err := ingest.NewClient(ingest.Options{
		Primary:               ingest.Endpoint(cfg.Primary),
		Fallback:              ingest.Endpoint(cfg.Fallback),
		RecoveryProbeInterval: cfg.RecoveryProbeInterval,
		Transport:             transport,
		Logger:                log,
	})
	if err != nil {
		log.Error("ingest client", "error", err)
		return 1
	}
	if !*once {
		// The protocol source carries protocol:upgrade_required while a
		// receiver refuses this agent's protocol version (ADR 0002 §8), also
		// when the updater could not start. -once sends only the configured
		// collectors.
		collectors = append(collectors, collector.NewProtocol(cfg.ProtocolSourceID(), client))
	}
	r, err := runner.New(runner.Options{
		Sender:            client,
		Collectors:        collectors,
		Heartbeat:         cfg.Heartbeat(buildinfo.Version),
		UpdateStatus:      updateStatus,
		HeartbeatInterval: cfg.HeartbeatInterval,
		CollectInterval:   cfg.CollectInterval,
		Logger:            log,
	})
	if err != nil {
		log.Error("runner", "error", err)
		return 1
	}

	if *once {
		if err := r.Once(ctx); err != nil {
			log.Error("one-shot run failed", "error", err)
			return 1
		}
		return 0
	}
	log.Info("zeroaggro-agent started", "version", buildinfo.Version, "commit", buildinfo.Commit, "hostname", cfg.Hostname,
		"primary", cfg.Primary.URL, "fallback", cfg.Fallback.URL)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var restart atomic.Bool
	var wg sync.WaitGroup
	if upd != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			upd.Run(ctx, func() {
				restart.Store(true)
				cancel()
			})
		}()
	}
	r.Run(ctx)
	// Never exit in the middle of a swap: wait for the updater to return.
	cancel()
	wg.Wait()
	if restart.Load() {
		log.Info("zeroaggro-agent stopped; exiting for a restart", "exit_code", selfupdate.ExitRestart)
		return selfupdate.ExitRestart
	}
	log.Info("zeroaggro-agent stopped")
	return 0
}

// updater is the part of the self-updater (*selfupdate.Manager) the running
// agent uses.
type updater interface {
	// Run checks for and installs updates until ctx ends; it calls
	// requestRestart when the agent must exit with selfupdate.ExitRestart.
	Run(ctx context.Context, requestRestart func())
	// ReportHealthy records that a receiver accepted a request.
	ReportHealthy()
	// Status is the update status every heartbeat carries.
	Status() protocol.UpdateStatus
	// Issues are the updater's standing issues.
	Issues() ([]protocol.Observation, bool)
}

// updateSettings is the update block with the agent's default state
// directory filled in.
func updateSettings(cfg *config.Config) updatepolicy.Settings {
	s := cfg.Update
	if s.StateDir == "" {
		s.StateDir = selfupdate.DefaultAgentStateDir()
	}
	return s
}

// startUpdater builds the self-updater and runs its Preflight. restart is
// true when Preflight rolled a failed update back: the agent must exit with
// selfupdate.ExitRestart before it sends anything. A nil updater means the
// agent runs without self-updates (logged). Tests replace it.
var startUpdater = newUpdater

func newUpdater(ctx context.Context, log *slog.Logger, cfg *config.Config, configPath string) (updater, bool) {
	exe, err := selfupdate.Executable()
	if err != nil {
		log.Error("self-update disabled: cannot locate the agent binary", "error", err)
		return nil, false
	}
	if abs, err := filepath.Abs(configPath); err == nil {
		configPath = abs
	}
	m, err := selfupdate.New(selfupdate.Options{
		Component:      update.ComponentAgent,
		Config:         updateSettings(cfg),
		ConfigPath:     configPath,
		Version:        buildinfo.Version,
		GOOS:           runtime.GOOS,
		GOARCH:         runtime.GOARCH,
		Executable:     exe,
		Supervised:     winsvc.Supervised(log),
		InContainer:    selfupdate.InContainer(),
		HealthInterval: cfg.HeartbeatInterval,
		Logger:         log,
	})
	if err != nil {
		log.Error("self-update disabled", "error", err)
		return nil, false
	}
	switch err := m.Preflight(ctx); {
	case errors.Is(err, selfupdate.ErrRestart):
		log.Warn("rolled back a failed update; exiting for a restart", "exit_code", selfupdate.ExitRestart)
		return m, true
	case err != nil:
		// A failed rollback: keep running the version we have; the
		// updater's collector reports it as a standing issue.
		log.Error("self-update preflight", "error", err)
	}
	return m, false
}

// runUpdateGuard is -update-guard (systemd ExecStartPre= of <binary>.prev,
// see selfupdate.RunGuard). It never fails the start: every problem is only
// logged.
func runUpdateGuard(log *slog.Logger, cfg *config.Config, cfgErr error) {
	if cfgErr != nil {
		log.Error("update guard: invalid configuration; not checking", "error", cfgErr)
		return
	}
	exe, err := selfupdate.Executable()
	if err != nil {
		log.Error("update guard: cannot locate its own binary", "error", err)
		return
	}
	if err := selfupdate.RunGuard(selfupdate.GuardOptions{StateDir: updateSettings(cfg).StateDir, Executable: exe, Logger: log}); err != nil {
		log.Error("update guard", "error", err)
	}
}

// acceptedTransport calls accepted after every request a receiver accepted
// (a nil error from Post means 2xx): heartbeats, ingest batches and
// heartbeat mirrors, to the primary or the fallback.
type acceptedTransport struct {
	ingest.Transport
	accepted func()
}

func (t acceptedTransport) Post(ctx context.Context, url, token string, body []byte) error {
	err := t.Transport.Post(ctx, url, token, body)
	if err == nil {
		t.accepted()
	}
	return err
}

// warnCleartext warns once per ingest endpoint that sends the agent token
// over plain http to a non-loopback host.
func warnCleartext(log *slog.Logger, cfg *config.Config) {
	for _, ep := range []struct {
		name string
		config.Endpoint
	}{{"primary", cfg.Primary}, {"fallback", cfg.Fallback}} {
		if ep.Cleartext() {
			log.Warn("ingest: "+ep.name+"_url uses plain http to a non-loopback host; the agent token is sent unencrypted, so use it only on a trusted network",
				"url", ep.URL)
		}
	}
}
