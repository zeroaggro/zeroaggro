package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
	"github.com/zeroaggro/zeroaggro/internal/relay/config"
	"github.com/zeroaggro/zeroaggro/internal/relay/relaydb"
	"github.com/zeroaggro/zeroaggro/internal/selfupdate"
	"github.com/zeroaggro/zeroaggro/internal/winsvc"
	"github.com/zeroaggro/zeroaggro/pkg/buildinfo"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// The self-update of a relay that runs as a bare binary (issue #187): the
// wiring of internal/selfupdate, which holds the rules, into this program.
// What is the relay's own:
//
//   - Never in a container: there the host updater replaces the image, so
//     no updater is even built (newUpdater).
//   - Preflight runs before the database is opened, so a version that is
//     rolled back at its start never migrates it.
//   - A release that would make a rollback unsafe for the database is only
//     reported (selfupdate, "Database"). As a second net, every install
//     first writes a backup (backupBeforeUpdate); nothing restores it by
//     itself.
//   - The proof that a version works is its own GET /readyz over the real
//     listener, several times in a row (watchReady).
//   - The updater's issues go through a built-in collector
//     (updateCollector), since no receiver judges the relay's version.

const (
	// readyStreak is how many answers of /readyz in a row prove that the
	// relay works.
	readyStreak = 3
	// updateBackups is how many backups from before an update are kept.
	updateBackups = 2
	// updateCollectInterval is how often the updater's issues are read.
	updateCollectInterval = time.Minute
)

// Variables only for tests.
var (
	// readyEvery is how often watchReady asks.
	readyEvery = 10 * time.Second
	// restartTimeout is how long the relay may take to stop for a restart
	// into another binary before it just exits. The binary on disk is
	// already the right one, and SQLite survives a killed process, so a
	// version that hangs cannot stay.
	restartTimeout = time.Minute
	// ownBinary is the file a swap replaces.
	ownBinary = selfupdate.Executable
	// exitProcess ends a relay that did not stop within restartTimeout.
	exitProcess = os.Exit
)

// updater is the part of the self-updater (*selfupdate.Manager) the running
// relay uses.
type updater interface {
	// Run checks for and installs updates until ctx ends; it calls
	// requestRestart when the relay must exit with selfupdate.ExitRestart.
	Run(ctx context.Context, requestRestart func())
	// ReportHealthy records that the relay's readiness check keeps passing.
	ReportHealthy()
	// Judged reports whether a feed check has succeeded since the start.
	Judged() bool
	// Status is the updater's status.
	Status() protocol.UpdateStatus
	// Issues are the updater's standing issues.
	Issues() ([]protocol.Observation, bool)
}

// startUpdater builds the self-updater and runs its Preflight. The only
// error is selfupdate.ErrRestart, after a rollback: the relay must exit
// before it opens the database. A nil updater means the relay runs without
// self-updates (logged). Tests replace it.
var startUpdater = newUpdater

func newUpdater(ctx context.Context, log *slog.Logger, cfg *config.Config, configPath string) (updater, error) {
	if selfupdate.InContainer() {
		log.Info("self-update is off: this relay runs in a container, which is updated by its image")
		return nil, nil
	}
	return buildUpdater(ctx, log, cfg, configPath)
}

// buildUpdater is newUpdater outside a container.
func buildUpdater(ctx context.Context, log *slog.Logger, cfg *config.Config, configPath string) (updater, error) {
	if cfg.Update.Mode == protocol.UpdateModeOff {
		// Without a state directory no update of this relay can be
		// pending, so there is nothing to finish either.
		if _, err := os.Stat(cfg.Update.StateDir); errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
	}
	exe, err := ownBinary()
	if err != nil {
		log.Error("self-update disabled: cannot locate the relay binary", "err", err)
		return nil, nil
	}
	if abs, err := filepath.Abs(configPath); err == nil {
		configPath = abs
	}
	m, err := selfupdate.New(selfupdate.Options{
		Component:      update.ComponentRelay,
		Config:         cfg.Update,
		ConfigPath:     configPath,
		Version:        buildinfo.Version,
		Executable:     exe,
		Supervised:     winsvc.Supervised(log),
		HealthInterval: readyEvery,
		BeforeSwap:     func(ctx context.Context) error { return backupBeforeUpdate(ctx, cfg, log) },
		Logger:         log,
	})
	if err != nil {
		log.Error("self-update disabled", "err", err)
		return nil, nil
	}
	switch err := m.Preflight(ctx); {
	case errors.Is(err, selfupdate.ErrRestart):
		return nil, err
	case err != nil:
		// A failed rollback: keep running the version we have; the
		// updater's collector reports it as a standing issue.
		log.Error("self-update preflight", "err", err)
	}
	return m, nil
}

// backupBeforeUpdate writes a checked copy of the database, while the relay
// runs, to <state_dir>/backups and keeps the updateBackups newest there.
func backupBeforeUpdate(ctx context.Context, cfg *config.Config, log *slog.Logger) error {
	path, err := filepath.Abs(cfg.DBPath)
	if err != nil {
		return err
	}
	db, err := relaydb.New(path)
	if err != nil {
		return err
	}
	res, err := db.Backup(ctx, relaydb.BackupOptions{Dir: filepath.Join(cfg.Update.StateDir, "backups"), Keep: updateBackups})
	switch {
	case err == nil:
		log.Info("backed the database up before the update", "backup", res.Summary())
	case res.Path != "":
		// The copy is there; only an old one could not be removed.
		log.Warn("backup before the update", "err", err)
	default:
		return fmt.Errorf("back up the relay database: %w", err)
	}
	return nil
}

// watchReady calls healthy while the relay's own GET /readyz on addr (the
// listener's address) keeps answering 200: after readyStreak answers in a
// row, and with every further one, asking once per every. It returns when
// ctx ends.
func watchReady(ctx context.Context, addr net.Addr, every time.Duration, healthy func()) {
	var d net.Dialer
	client := &http.Client{
		Timeout: max(every/2, time.Second),
		Transport: &http.Transport{
			// Straight to the listener: no proxy, no name lookup. Dialing
			// a wildcard address reaches this host.
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return d.DialContext(ctx, addr.Network(), addr.String())
			},
			DisableKeepAlives: true,
		},
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	streak := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if !answersReady(ctx, client) {
			streak = 0
			continue
		}
		if streak++; streak >= readyStreak {
			healthy()
		}
	}
}

func answersReady(ctx context.Context, client *http.Client) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://relay/readyz", nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	return resp.StatusCode == http.StatusOK
}

// updateSpec is the built-in collector of the updater's issues.
func updateSpec(upd updater) collector.Spec {
	return collector.Spec{
		ID: config.UpdateCollectorID, Name: "Relay self-update", Interval: updateCollectInterval,
		Collector: updateCollector{upd: upd, version: buildinfo.Version},
	}
}

// updateCollector reports the updater's issues. A restarted relay checks
// the feed only minutes after its start, and that check may fail; until one
// succeeds it cannot say whether a release still waits for the operator, so
// the collector carries the last such issue over in its State instead of
// resolving and reopening it.
type updateCollector struct {
	upd     updater
	version string // the running version
}

type updateCollectorState struct {
	V int `json:"v"`
	// Version is the release Notice is about; both are empty for none.
	Version string                `json:"version,omitempty"`
	Notice  *protocol.Observation `json:"notice,omitempty"`
}

func (c updateCollector) Collect(_ context.Context, _ time.Time, prev collector.State) (collector.Result, error) {
	// Judged first: if a check ends in between, the issues are the newer.
	judged := c.upd.Judged()
	issues, _ := c.upd.Issues()
	next := updateCollectorState{V: 1}
	for _, o := range issues {
		if o.StableKey == selfupdate.KeyAvailable {
			next.Version, next.Notice = c.upd.Status().AvailableVersion, &o
		}
	}
	if next.Notice == nil && !judged && c.upd.Status().Mode != protocol.UpdateModeOff {
		var old updateCollectorState
		if json.Unmarshal(prev, &old) == nil && old.V == 1 && old.Notice != nil && old.Notice.Validate() == nil && newer(old.Version, c.version) {
			next = old
			issues = append(issues, *old.Notice)
		}
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return collector.Result{}, err
	}
	if bytes.Equal(raw, prev) || prev == nil && next.Notice == nil {
		raw = nil // unchanged: nothing to store
	}
	return collector.Result{Issues: issues, State: raw}, nil
}

// newer reports whether version a is newer than b.
func newer(a, b string) bool {
	va, errA := update.ParseVersion(a)
	vb, errB := update.ParseVersion(b)
	return errA == nil && errB == nil && va.Compare(vb) > 0
}

// runUpdateGuard is -update-guard (systemd ExecStartPre= of <binary>.prev,
// see selfupdate.RunGuard). It never fails the start: every problem is only
// logged.
func runUpdateGuard(log *slog.Logger, configPath string) {
	dir, err := config.LoadUpdateStateDir(configPath)
	if err != nil {
		log.Error("update guard: cannot read the state directory from the config; not checking", "err", err)
		return
	}
	exe, err := ownBinary()
	if err != nil {
		log.Error("update guard: cannot locate its own binary", "err", err)
		return
	}
	if err := selfupdate.RunGuard(selfupdate.GuardOptions{StateDir: dir, Executable: exe, Logger: log}); err != nil {
		log.Error("update guard", "err", err)
	}
}

// runUpdateSelfTest is -update-selftest: the running version starts the new
// binary with it before the swap. It checks that this binary can use the
// config and the update state, and touches neither the database nor the
// network. It returns the exit code.
func runUpdateSelfTest(configPath string, stderr io.Writer) int {
	cfg, err := config.Load(configPath)
	if err == nil {
		_, err = newUpdateFeed(cfg.UpdateFeed, nil, slog.New(slog.DiscardHandler))
	}
	if err == nil {
		err = selfupdate.RunSelfTest(cfg.Update.StateDir)
	}
	if err != nil {
		fmt.Fprintf(stderr, "update self-test failed: %v\n", err)
		return 1
	}
	return 0
}
