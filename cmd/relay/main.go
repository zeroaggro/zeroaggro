// Command relay is zeroaggro-relay, the local-first home hub: it accepts
// agent ingest on the LAN, reconciles standing issues in SQLite, shows them
// in Telegram (posted on open, deleted on resolve) and serves the read API,
// the Homepage endpoint and the dashboard.
//
// Usage:
//
//	relay -config /etc/zeroaggro/relay.json
//	relay -config /etc/zeroaggro/relay.json -test-sink webhook:nas
//	relay -new-webhook-secret
//	relay -version
//	relay backup -config /etc/zeroaggro/relay.json -dir /var/lib/zeroaggro/backups -keep 5
//	relay db <space|exists|list|snapshot|swap|drop-snapshot|recover> -config …
//	relay service <install|uninstall|start|stop>    (Windows)
//	relay.prev -update-guard -config /etc/zeroaggro/relay.json
//	relay -update-selftest -config /etc/zeroaggro/relay.json
//
// -test-sink loads the config, builds the one sink with that ID (a sinks[]
// ID "<type>:<id>" or a legacy "telegram:<chat_id>") exactly as delivery
// does, sends it one test message and prints "ok", or the error kind
// (api.SinkErrorKind, e.g. "tls_error") with the error on stderr, and
// exits 1 on a failed send, 2 on a config error, an unknown sink or a sink
// that cannot be built (other sinks are not built, so one bad sink does
// not block testing another). It does not open the database, so it works
// while the relay runs. -new-webhook-secret prints a fresh webhook signing
// secret for a sinks[] webhook's secret_file (and the receiver).
//
// The config is strict JSON (unknown fields are rejected); see
// relay.example.json next to this file and the internal/relay/config
// package doc. Its fields:
//
//   - listen_addr: HTTP listen address (default 127.0.0.1:8080).
//   - db_path: SQLite database file (required).
//   - project_id, project_name: the relay's single project.
//   - admin_token or admin_token_sha256: bearer token of the read API.
//   - homepage_token or homepage_token_sha256: optional read-only token for
//     GET /api/v1/homepage.
//   - agents[]: id, name, token or token_sha256, dms_route_tags.
//   - disabled_sources: agent sources whose data is dropped (their open
//     issues resolve at startup).
//   - telegram: bot_token, default_chat_id, routes (route tag → chat ID),
//     refresh_interval_sec, api_base_url. Omit the block to turn Telegram
//     off.
//   - retention: resolved_days (default 7), metrics_hours (default 48).
//   - dms: check_interval_sec (default 15).
//   - update_feed: url, check_interval_sec, disabled: the release feed of
//     the fleet version check.
//   - update: mode, channel, window, check_interval_sec,
//     rollback_timeout_sec, feed_url, state_dir: the self-update of a relay
//     that runs as a bare binary (below).
//   - cloud: url, allow_insecure_http, token_file or token_env (never an
//     inline token), interval_sec (10..3600, default 60), hostname: the
//     relay's own heartbeat to ZeroAggro Cloud, which raises an issue when
//     it stops. Omit the block and the relay never contacts the cloud. See
//     docs/relay-operations.md, "Heartbeat to the cloud".
//   - sinks[]: notification sinks besides the legacy telegram block: id,
//     type ("webhook", "email", "telegram", "ntfy", "gotify", "pushover"
//     or "home_assistant"), name, route_tags, min_severity, and the kind
//     block named
//     by type (webhook: url, secret_file|secret_env, ca_file; email: to,
//     smtp{host, port, tls, username, password_file|password_env, from,
//     ca_file, server_name}; telegram: bot_token_file|bot_token_env,
//     chat_id, api_base_url; ntfy: server_url, topic,
//     token_file|token_env, ca_file, priorities; gotify: server_url,
//     app_token_file|app_token_env, ca_file, priorities; pushover:
//     user_key_file|user_key_env, api_token_file|api_token_env, device,
//     priorities, emergency{retry_sec, expire_sec}; home_assistant:
//     collector (the id of a Home Assistant collector, whose connection
//     is reused) or its own url, allow_insecure_http, ca_file,
//     server_name, token_file|token_env, and notify_service). Secrets
//     are references only. See docs/relay-operations.md, "Sinks".
//   - collectors[]: relay-local collectors (ADR 0006): id, name,
//     interval_sec (60..86400, default 300), route_tags, and exactly one
//     kind block:
//   - imap: host, port, tls ("implicit" or "starttls"), ca_file,
//     server_name, username, password_file or password_env (never an
//     inline password), folders, lookback_hours and rules[] (name, action,
//     from_regex, subject_regex, body_regex, severity, title, detail,
//     stable_key, ttl_hours, route_tags). See docs/relay-operations.md,
//     "IMAP collector".
//   - home_assistant: url, allow_insecure_http, ca_file, server_name,
//     token_file or token_env (never an inline token), presets
//     (unavailable, low_battery, repairs, updates) and rules[] (name,
//     select, exclude, condition, severity, title, detail, route_tags).
//     See docs/relay-operations.md, "Home Assistant collector".
//
// A token given as plaintext must be 16..4096 bytes; the *_sha256 forms
// take `printf %s "$TOKEN" | sha256sum`.
//
// ZEROAGGRO_UNSAFE_PUSHOVER_BASE_URL (tests only) replaces the Pushover
// API for every Pushover sink, for the relay and -test-sink. Its host must
// be loopback (localhost, 127.0.0.0/8 or ::1), or the relay and -test-sink
// refuse to start; while it is set, both warn.
//
// The dashboard is embedded only with the embedui build tag; build the SPA
// first (it writes the gitignored public/ui/dist):
//
//	(cd public/ui && npm ci && npm run build)
//	go build -tags embedui ./cmd/relay    # from public/; also go vet -tags embedui ./...
//
// Without the tag the relay serves a placeholder page instead.
//
// backup writes a checked copy of the database while the relay runs
// (VACUUM INTO), mode 0600, to -to FILE (which must not exist) or to
// -dir DIR/relay-<UTC time>.db, keeping the -keep newest there. db is the
// rollback point the host updater drives in Docker (internal/relay/relaydb).
// Both read only db_path from the config and exit 0 on success, 1 on a
// failure, 2 on a usage or config error, and db 3 while an interrupted swap
// is pending. See docs/relay-operations.md, "Docker".
//
// A relay that runs as a bare binary updates itself from the signed release
// feed like the agent does (issue #187, internal/selfupdate; update.go has
// what is the relay's own): it swaps its binary and exits with status 42,
// and systemd (public/deploy/systemd/zeroaggro-relay.service) or the Windows
// service control manager starts the new version, which must prove itself or
// is rolled back. Without that unit or service it only reports new releases.
// In a container it does nothing. -update-guard and -update-selftest are
// parts of that: the unit runs the previous binary with the first before
// every start (it always exits 0), the updater runs a downloaded binary with
// the second before it installs it. See docs/relay-operations.md,
// "Self-update".
//
// SIGINT or SIGTERM stops the relay gracefully: the HTTP server drains,
// then the engine's loops stop and the database closes. On Windows that is
// Ctrl+C or Ctrl+Break in its console, or closing the console. As a native
// Windows service (service.go, internal/winsvc) a stop, shutdown or
// preshutdown request does the same, and the log goes to the Windows Event
// Log. See docs/relay-operations.md, "Install as a Windows service".
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	// Embed the IANA zone database: update.window may name a zone, and
	// Windows hosts have no system copy.
	_ "time/tzdata"

	"github.com/zeroaggro/zeroaggro"
	"github.com/zeroaggro/zeroaggro/internal/relay/cloudbeat"
	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
	"github.com/zeroaggro/zeroaggro/internal/relay/collector/hacoll"
	"github.com/zeroaggro/zeroaggro/internal/relay/collector/imapcoll"
	"github.com/zeroaggro/zeroaggro/internal/relay/config"
	"github.com/zeroaggro/zeroaggro/internal/relay/engine"
	"github.com/zeroaggro/zeroaggro/internal/relay/httpapi"
	"github.com/zeroaggro/zeroaggro/internal/relay/relaydb"
	"github.com/zeroaggro/zeroaggro/internal/relay/store"
	"github.com/zeroaggro/zeroaggro/internal/selfupdate"
	"github.com/zeroaggro/zeroaggro/internal/winsvc"
	"github.com/zeroaggro/zeroaggro/pkg/buildinfo"
	"github.com/zeroaggro/zeroaggro/pkg/fleet"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
	"github.com/zeroaggro/zeroaggro/pkg/sink/push"
	"github.com/zeroaggro/zeroaggro/pkg/sink/webhook"
)

// shutdownTimeout bounds how long in-flight requests may take on shutdown.
const shutdownTimeout = 15 * time.Second

func main() {
	if code, ok := winsvc.Run(serviceProgram(os.Args[1:])); ok {
		os.Exit(code)
	}
	// "backup", "db" and "service" are subcommands; an older relay reads
	// them as positional arguments and starts, which is why the host updater
	// only runs them in an image that declares them (dbProtocolLabel).
	if code, ok := dbCommand(os.Args[1:], os.Stdout, os.Stderr); ok {
		os.Exit(code)
	}
	if code, ok := serviceCommand(os.Args[1:], os.Stdout, os.Stderr); ok {
		os.Exit(code)
	}
	os.Exit(relayMain(os.Args[1:], os.Stdout, os.Stderr, slog.New(slog.NewTextHandler(os.Stderr, nil)), run))
}

// relayMain parses args and does what they ask for; serve runs the relay
// itself until it is told to stop. It returns the process exit code: 0, 1
// (a failure), 2 (bad flags) or selfupdate.ExitRestart (the service manager
// starts the relay again, after a self-update or a rollback).
func relayMain(args []string, stdout, stderr io.Writer, log *slog.Logger, serve func(configPath string, log *slog.Logger) error) int {
	fs := flag.NewFlagSet("zeroaggro-relay", flag.ContinueOnError)
	// Buffered and written once: under the Windows service every Write to
	// stderr is one event, and the usage text has a line per flag.
	var usage bytes.Buffer
	fs.SetOutput(&usage)
	configPath := fs.String("config", "relay.json", "path to the relay config (JSON)")
	showVersion := fs.Bool("version", false, "print the version and exit")
	testSink := fs.String("test-sink", "", "send one test message through the configured sink with this ID and exit")
	newSecret := fs.Bool("new-webhook-secret", false, "print a fresh webhook signing secret and exit")
	updateGuard := fs.Bool("update-guard", false, "systemd ExecStartPre= of <binary>.prev: roll back a new version that keeps failing to start; always exits 0")
	updateSelfTest := fs.Bool("update-selftest", false, "check that this binary can use the config and the self-update state, exit 0 or 1 (no network I/O)")
	if err := fs.Parse(args); err != nil {
		_, _ = stderr.Write(usage.Bytes())
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		// A mistyped subcommand must never start the relay.
		fmt.Fprintf(stderr, "unexpected arguments %q (subcommands: backup, db, service)\n", fs.Args())
		return 2
	}
	switch {
	case *showVersion:
		fmt.Fprintln(stdout, versionLine())
		return 0
	case *newSecret:
		return printWebhookSecret(stdout, stderr)
	case *testSink != "":
		return runTestSink(*configPath, *testSink, stdout, stderr)
	case *updateSelfTest:
		return runUpdateSelfTest(*configPath, stderr)
	}
	slog.SetDefault(log)
	if *updateGuard {
		runUpdateGuard(log, *configPath)
		return 0
	}
	switch err := serve(*configPath, log); {
	case errors.Is(err, selfupdate.ErrRestart):
		log.Info("relay stopped; exiting for a restart", "exit_code", selfupdate.ExitRestart)
		return selfupdate.ExitRestart
	case err != nil:
		log.Error("relay stopped", "err", err)
		return 1
	}
	return 0
}

// versionLine is the -version output; it says whether the dashboard is
// embedded (-tags embedui).
func versionLine() string {
	_, hasUI := zeroaggro.UI()
	return buildinfo.Line("zeroaggro-relay", buildinfo.UIDetail(hasUI))
}

// openStore opens the relay's database, refusing while the host updater's
// swap back to a snapshot is not finished (relaydb.CheckStart): a relay
// started then could create an empty database under the live name.
func openStore(ctx context.Context, cfg *config.Config) (*store.Store, error) {
	if err := relaydb.CheckStart(cfg.DBPath); err != nil {
		return nil, err
	}
	return store.Open(ctx, cfg.DBPath, cfg.ProjectID, engine.StoreOptions(cfg))
}

// run runs the relay until SIGINT or SIGTERM.
func run(configPath string, log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runRelay(ctx, configPath, log)
}

// runRelay runs the relay until ctx ends. It returns selfupdate.ErrRestart
// when the relay must be started again because its binary was replaced.
func runRelay(ctx context.Context, configPath string, log *slog.Logger) (err error) {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	poBase, err := pushoverBaseURL(os.Getenv)
	if err != nil {
		return err
	}
	if poBase != "" {
		log.Warn("UNSAFE test override: Pushover sinks do not send to the Pushover API", "env", pushoverBaseURLEnv, "base_url", poBase)
	}

	// The self-updater settles a pending update before the database is
	// opened, so a version that is rolled back here never migrates it. From
	// then on it watches the rollback deadline, also while a start hangs.
	upd, err := startUpdater(ctx, log, cfg, configPath)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var updating sync.WaitGroup // everything that uses upd in the background
	if upd != nil {
		var restart atomic.Bool
		var forceExitMu sync.Mutex
		var forceExit *time.Timer
		updating.Go(func() {
			upd.Run(ctx, func() {
				restart.Store(true)
				forceExitMu.Lock()
				if forceExit == nil {
					forceExit = time.AfterFunc(restartTimeout, func() {
						log.Error("the relay did not stop in time; exiting for the restart", "after", restartTimeout)
						exitProcess(selfupdate.ExitRestart)
					})
				}
				forceExitMu.Unlock()
				cancel()
			})
		})
		// Runs last, after the database closed. Never exit in the middle
		// of a swap or a commit: wait for the updater to return.
		defer func() {
			cancel()
			updating.Wait()
			forceExitMu.Lock()
			if forceExit != nil {
				forceExit.Stop()
			}
			forceExitMu.Unlock()
			if restart.Load() {
				if err != nil {
					log.Warn("stopped for the restart", "err", err)
				}
				err = selfupdate.ErrRestart
			}
		}()
	}

	st, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer st.Close()

	// The fleet version check's feed (issue #115, ADR 0013). The engine
	// is built after the cache, so OnChange reaches it through eng, which
	// is set before the cache runs.
	var eng *engine.Engine
	feed, err := newUpdateFeed(cfg.UpdateFeed, func() { eng.FeedChanged() }, log)
	if err != nil {
		return err
	}
	specs := collectorSpecs(cfg, log)
	if upd != nil {
		specs = append(specs, updateSpec(upd))
	}
	opts := engine.Options{
		Config: cfg, Store: st, Logger: log, Collectors: specs, PushoverBaseURL: poBase,
	}
	if feed != nil {
		opts.Feed = feed
	}
	eng, err = engine.New(opts)
	if err != nil {
		return err
	}
	beat, err := newCloudBeat(cfg, st.Ready, upd, eng, log)
	if err != nil {
		return err
	}
	engCtx, stopEngine := context.WithCancel(context.Background())
	var background sync.WaitGroup // the feed and the cloud heartbeat
	defer func() {
		stopEngine()
		eng.Wait()
		background.Wait()
	}()
	if err := eng.Start(engCtx); err != nil {
		return err
	}
	if feed != nil {
		background.Go(func() { feed.Run(engCtx) })
	}

	ui, hasUI := zeroaggro.UI()
	if !hasUI {
		ui = nil
	}
	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           httpapi.New(eng, cfg, httpapi.Options{Logger: log, UI: ui, Ready: st.Ready}),
		ReadHeaderTimeout: 10 * time.Second,
		// Large enough for a protocol.MaxBatchBytes batch on a slow link.
		ReadTimeout:    2 * time.Minute,
		WriteTimeout:   2 * time.Minute,
		IdleTimeout:    2 * time.Minute,
		MaxHeaderBytes: 64 << 10,
		ErrorLog:       slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	ln, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("http: %w", err)
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	if upd != nil {
		updating.Go(func() { watchReady(ctx, ln.Addr(), readyEvery, upd.ReportHealthy) })
	}
	// Once the relay listens, so the cloud never hears of a relay that
	// could not start.
	if beat != nil {
		background.Go(func() { beat.Run(engCtx) })
	}
	log.Info("relay listening", "addr", cfg.ListenAddr, "version", buildinfo.Version, "project", cfg.ProjectID,
		"agents", len(cfg.Agents), "collectors", collectorIDs(cfg), "telegram", cfg.Telegram != nil,
		"sinks", sinkIDs(cfg), "cloud_heartbeat", cfg.Cloud != nil, "ui", hasUI)

	select {
	case err := <-errc:
		return fmt.Errorf("http: %w", err)
	case <-ctx.Done():
	}
	log.Info("shutting down")
	sctx, stopWaiting := context.WithTimeout(context.Background(), shutdownTimeout)
	defer stopWaiting()
	if err := srv.Shutdown(sctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Warn("http shutdown", "err", err)
	}
	return nil
}

// testSinkTimeout bounds -test-sink's one sink call.
const testSinkTimeout = 30 * time.Second

// runTestSink is -test-sink: it sends one test message through the sink id
// of the config at configPath and prints "ok", or the error kind on stdout
// and the error on stderr. It returns the exit code (testSinkExit).
func runTestSink(configPath, id string, stdout, stderr io.Writer) int {
	cfg, err := config.Load(configPath)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	poBase, err := pushoverBaseURL(os.Getenv)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if poBase != "" {
		fmt.Fprintf(stderr, "WARN: UNSAFE test override (%s): Pushover sinks send to %s, not the Pushover API\n", pushoverBaseURLEnv, poBase)
	}
	o := engine.TestOptions{Timeout: testSinkTimeout, PushoverBaseURL: poBase}
	return testSinkExit(id, engine.SendTest(context.Background(), cfg, id, o), stdout, stderr)
}

// pushoverBaseURLEnv names the test-only replacement of the Pushover API
// (https://api.pushover.net) for every Pushover sink: the e2e suite points
// it at a fake on the same host. Its host must be loopback (localhost,
// 127.0.0.0/8 or ::1), so whoever controls only the relay's environment
// cannot send the user keys and API tokens to another machine; http:// is
// allowed. Never set it in production. The relay warns at start while it
// is set.
const pushoverBaseURLEnv = "ZEROAGGRO_UNSAFE_PUSHOVER_BASE_URL"

// pushoverBaseURL reads pushoverBaseURLEnv through getenv: "" when unset,
// else the checked base URL (push.ParseServerURL, http allowed, loopback
// host only).
func pushoverBaseURL(getenv func(string) string) (string, error) {
	v := getenv(pushoverBaseURLEnv)
	if v == "" {
		return "", nil
	}
	u, err := push.ParseServerURL(v, config.AllowsPlainHTTP)
	if err != nil {
		return "", fmt.Errorf("%s %w", pushoverBaseURLEnv, err)
	}
	parsed, err := url.Parse(u)
	if err != nil || !isLoopbackHost(parsed.Hostname()) {
		return "", fmt.Errorf("%s must point at a loopback host (localhost, 127.0.0.0/8 or ::1); it is a test-only override", pushoverBaseURLEnv)
	}
	return u, nil
}

// isLoopbackHost reports whether host is "localhost" or a loopback IP
// literal. A name is never resolved: only the literal is trusted.
func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Zone() == "" && ip.Unmap().IsLoopback()
}

// testSinkExit reports the outcome err of -test-sink for sink id and
// returns the exit code: 0 on success, 1 on a failed send, 2 on an unknown
// sink or a sink that cannot be built from its config.
func testSinkExit(id string, err error, stdout, stderr io.Writer) int {
	switch {
	case err == nil:
		fmt.Fprintln(stdout, "ok")
		return 0
	case errors.Is(err, engine.ErrUnknownSink), errors.Is(err, engine.ErrSinkConfig):
		fmt.Fprintln(stderr, err)
		return 2
	}
	fmt.Fprintln(stdout, sink.ErrorKindOf(err))
	fmt.Fprintf(stderr, "%s: %v\n", id, err)
	return 1
}

// printWebhookSecret is -new-webhook-secret.
func printWebhookSecret(stdout, stderr io.Writer) int {
	s, err := webhook.NewSecret()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintln(stdout, s)
	return 0
}

// collectorSpecs builds the engine's collectors from the config: one
// adapter per collectors[] entry, logging under its ID.
func collectorSpecs(cfg *config.Config, log *slog.Logger) []collector.Spec {
	specs := make([]collector.Spec, 0, len(cfg.Collectors))
	for _, c := range cfg.Collectors {
		spec := collector.Spec{ID: c.ID, Name: c.Name, Interval: c.Interval, RouteTags: c.RouteTags}
		switch {
		case c.IMAP != nil:
			spec.Kind = protocol.CollectorKindIMAP
			spec.Collector = imapcoll.New(c.IMAP, c.RouteTags, log.With("collector", c.ID))
		case c.HomeAssistant != nil:
			spec.Kind = protocol.CollectorKindHomeAssistant
			spec.Collector = hacoll.New(c.HomeAssistant, c.RouteTags, log.With("collector", c.ID))
		default:
			// config.Parse guarantees one kind; a new kind must be wired here.
			panic("relay: collector " + c.ID + " has no kind")
		}
		specs = append(specs, spec)
	}
	return specs
}

// newCloudBeat builds the heartbeat to the cloud, or nil without a cloud
// block. upd is nil when the relay does not update itself.
func newCloudBeat(cfg *config.Config, ready func(context.Context) error, upd updater, eng *engine.Engine, log *slog.Logger) (*cloudbeat.Sender, error) {
	if cfg.Cloud == nil {
		return nil, nil
	}
	works := func(ctx context.Context) error {
		if err := ready(ctx); err != nil {
			return err
		}
		return cloudbeat.ProbeWrite(filepath.Dir(cfg.DBPath))
	}
	o := cloudbeat.Options{
		Cloud: *cfg.Cloud, Version: buildinfo.Version, Ready: works, Collectors: eng.CollectorHealth, Logger: log,
	}
	if upd != nil {
		o.Update = upd.Status
	}
	return cloudbeat.New(o)
}

// collectorIDs lists the configured collector IDs for the startup log
// (IDs only, never config values).
func collectorIDs(cfg *config.Config) []string {
	ids := make([]string, 0, len(cfg.Collectors))
	for _, c := range cfg.Collectors {
		ids = append(ids, c.ID)
	}
	return ids
}

// sinkIDs lists the sinks[] IDs for the startup log (IDs only, never
// config values).
func sinkIDs(cfg *config.Config) []string {
	ids := make([]string, 0, len(cfg.Sinks))
	for _, s := range cfg.Sinks {
		ids = append(ids, s.ID)
	}
	return ids
}

// newUpdateFeed builds the release feed cache of the fleet version check
// from the update_feed block, or nil when it is disabled. URL and interval
// go to fleet.FeedOptions unchanged; NewFeedCache validates them. The cache
// uses the release keys compiled into the binary; without any it stays
// idle (logged once), and every channel is unknown.
func newUpdateFeed(c config.UpdateFeed, onChange func(), log *slog.Logger) (*fleet.FeedCache, error) {
	if c.Disabled {
		log.Info("release feed checks are off (update_feed.disabled)")
		return nil, nil
	}
	feed, err := fleet.NewFeedCache(fleet.FeedOptions{
		FeedBaseURL: c.URL, Interval: c.CheckInterval, Logger: log, OnChange: onChange,
	})
	if err != nil {
		return nil, fmt.Errorf("config: update_feed: %w", err)
	}
	return feed, nil
}
