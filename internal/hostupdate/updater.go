package hostupdate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/updatepolicy"
	"github.com/zeroaggro/zeroaggro/internal/updatestate"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// Health check timing.
const (
	// stableFor is how long every health point must hold without a break
	// before a new version counts as healthy.
	stableFor = 30 * time.Second
	// pollInterval is the pause between two health observations.
	pollInterval = 2 * time.Second
	// healthGrace is how far a health check may run past rollback_timeout
	// before its pending Docker calls are cut off.
	healthGrace = 30 * time.Second
	// inspectTimeout bounds an Inspect outside the health loop (the
	// switch's effect, the restore's baseline).
	inspectTimeout = 2 * time.Minute
	// restorePullTimeout bounds pulling the previous image again for a
	// restore; it is normally still present and not pulled at all.
	restorePullTimeout = 10 * time.Minute
)

// Status codes (Status.LastError) the updater adds to the feed's
// (updatepolicy.FeedErrorCode).
const (
	codeNoTrustedKeys      = "no_trusted_keys"
	codeStateCorrupt       = "state_corrupt"
	codeStateDir           = "state_dir_unwritable"
	codeStateDirInsecure   = "state_dir_insecure"
	codeLockFailed         = "lock_failed"
	codeInspectFailed      = "inspect_failed"
	codeNoContainer        = "no_container"
	codeUnknownImage       = "unknown_image"
	codeUnknownVersion     = "unknown_version"
	codeNoImage            = "no_image"
	codeRepositoryMismatch = "repository_mismatch"
	codeInvalidDigest      = "invalid_digest"
	codeInvalidManifest    = "invalid_manifest"
	codeVersionFailed      = "version_failed"
	codeNotReady           = "not_ready"
	codeBackupFailed       = "backup_failed"
	codePullFailed         = "pull_failed"
	codeSwitchFailed       = "switch_failed"
	codeUnhealthy          = "unhealthy"
	codeRollbackFailed     = "rollback_failed"
	codePreflightFailed    = "preflight_failed"
	codeSwitchNoEffect     = "switch_no_effect"
	codeReadinessMismatch  = "readiness_mismatch"
	// codeReadinessNotFound: the readiness URL answered 404, or 200 with
	// something other than the readiness JSON (an older relay's dashboard
	// fallback), so the running version has no readiness endpoint there
	// (a relay before /readyz).
	codeReadinessNotFound = "readiness_not_found"

	// The rollback-unsafe path (unsafe.go).
	codeRollbackUnsafeUnconfigured = "rollback_unsafe_unconfigured"
	// codeRollbackPointUnsupported: the running relay image has no
	// database commands (sqlite.go), so the release is only reported.
	codeRollbackPointUnsupported = "rollback_point_unsupported"
	codeSnapshotExists           = "snapshot_exists"
	codeNoDiskSpace              = "no_disk_space"
	codeSnapshotFailed           = "snapshot_failed"
	codeStopFailed               = "stop_failed"
	codeInterrupted              = "interrupted"
	codeSwapFailed               = "swap_failed"
	codeRolledBackRestored       = "rolled_back_restored"
	codeRestoredUnverified       = "restored_unverified"
	codeUnsafeBackoff            = "unsafe_backoff"
	// codeSwitchCutOff: the switch of a rollback-unsafe install was cut
	// off (a stop, a Docker timeout) with the service stopped; the next
	// run settles it.
	codeSwitchCutOff = "switch_cut_off"
	// The standby's side (standby.go).
	codeStandbyWaits      = "standby_waits_for_primary"
	codeStandbyRunsFailed = "standby_runs_failed_version"
)

// unsafeBackoffPeriod is how long a version's rollback-unsafe install
// waits after an attempt failed with the service stopped
// (stateFile.UnsafeBackoff).
const unsafeBackoffPeriod = 24 * time.Hour

// backoffRunDied is the back-off code of an attempt a later run undid: the
// run died with the service stopped (settleUnsafe).
const backoffRunDied = "run_died"

// Readiness statuses: a ready service, and the cloud's standby host.
const (
	readinessOK      = "ok"
	readinessStandby = "standby"
)

// Outcome is what a run did; the command turns it into an exit code.
type Outcome string

const (
	// OutcomeOK: nothing went wrong. Nothing to do, notify only, deferred,
	// blocked, rollback-unsafe (Status says which), or an install that
	// proved healthy (Result.Installed).
	OutcomeOK Outcome = "ok"
	// OutcomeRolledBack: a new version failed and the previous one runs
	// healthy again. The version is never tried again.
	OutcomeRolledBack Outcome = "rolled_back"
	// OutcomeFailed: the run could not do its job (feed, state, Docker,
	// backup, or a rollback that did not become healthy). Status.LastError
	// has the code.
	OutcomeFailed Outcome = "failed"
	// OutcomeBusy: another run holds the lock; this one did nothing.
	OutcomeBusy Outcome = "busy"
)

// Result is the result of Run.
type Result struct {
	Outcome Outcome
	// Installed is set when this run installed (or, settling an earlier
	// run, committed) a new version that proved healthy.
	Installed bool
	// Status is what the run left in status.json.
	Status Status
	// LastRollback is the last failed update in state.json, kept until a
	// later install proves healthy; nil when there is none or the run could
	// not read the state. Reporting keeps its standing issue open with it.
	LastRollback *Rollback
	// FailedDatabases are the databases failed rollback-unsafe installs
	// left behind that still exist; reporting keeps a critical issue open
	// until the operator drops them.
	FailedDatabases []DBName
	// SelfRollback is the last failed update of the updater's own binary
	// (self.json), kept until a later one commits; reporting keeps its
	// standing issue open with it.
	SelfRollback *Rollback
}

// Rollback describes the last failed update: the version From was rolled
// back to To, for Reason (unhealthy, switch_failed, interrupted).
type Rollback struct {
	From, To, Reason string
	At               time.Time
}

// Options configures Run.
type Options struct {
	// Config is the validated config. Required.
	Config Config
	// Runtime drives the Compose service; NewDocker(Config) on a host.
	// Required.
	Runtime Runtime
	// RollbackPoint snapshots and swaps the database for rollback-unsafe
	// releases; NewRollbackPoint(Config, docker) on a host. nil when
	// Config.Database is nil: such releases are then only reported.
	RollbackPoint RollbackPoint
	// Keys are the trusted feed keys; nil means update.TrustedKeys().
	Keys []update.PublicKey
	// HTTPClient is used for the feed; nil means the update package's
	// default.
	HTTPClient *http.Client
	// Logger receives the run's log; nil discards it.
	Logger *slog.Logger
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// Sleep pauses between health observations; nil waits on a timer.
	Sleep func(ctx context.Context, d time.Duration) error
	// Self configures the updater's own update (self.go); nil skips it.
	// HostSelf on a host.
	Self *SelfOptions
}

// updater is one run.
type updater struct {
	cfg   Config
	rt    Runtime
	rp    RollbackPoint
	keys  []update.PublicKey
	http  *http.Client
	log   *slog.Logger
	now   func() time.Time
	sleep func(context.Context, time.Duration) error

	st stateFile
	// loaded is set once st holds the state.json this run loaded: before
	// that (state_corrupt) nothing may save st over the refused file.
	loaded bool
	status Status
	// feed is the run's feed check, once made (checkFeed).
	feed *feedResult

	// self is the updater's own update (self.go); nil skips it.
	self *SelfOptions
	// host is the host-wide run lock this run holds shared (self.go); nil
	// when the run has none.
	host *hostLock
	// selfDirErr is why the self state directory is unusable.
	selfDirErr error
}

// Run is one oneshot run of the host updater (ADR 0010, "The updater"):
//
//  1. take the state lock (another run holding it: OutcomeBusy);
//  2. settle an interrupted run (pending.json): commit the new version if
//     it runs healthy, otherwise restore the previous digest; then stop;
//  3. check the signed feed of the channel (update.Client.Check), persist
//     its State, and decide with update.Evaluate: none, blocked, notify
//     (mode notify, a new major), a version that failed here before
//     (never retried), a rollback-unsafe release without a configured
//     database (reported only), outside the maintenance window (security
//     releases ignore it), or install;
//  4. install: check the host (Runtime.Preflight), record the readiness
//     status, run the backup hook, pull <repository>@<digest> from the
//     verified manifest, write pending.json, switch the service to it and
//     check its health. A rollback-unsafe release stops the service and
//     snapshots its database before the switch instead (unsafe.go);
//  5. an unhealthy new version is blamed for good and the previous
//     digest is restored the same way, after swapping the snapshot back in
//     for the database it migrated.
//
// Every step fails towards "keep the running version".
//
// Cancelling ctx (SIGTERM) stops the run only before pending.json is
// written. From then on (switch, health check, restore, and settling an
// earlier run) the run ignores ctx and finishes: each step has its own
// bound (Docker calls, the rollback timeout), so a stop never cuts Compose
// off halfway or leaves the service between two images without a record.
// A run killed anyway leaves pending.json for the next run.
func Run(ctx context.Context, opts Options) Result {
	u := &updater{
		cfg:   opts.Config,
		rt:    opts.Runtime,
		rp:    opts.RollbackPoint,
		keys:  opts.Keys,
		http:  opts.HTTPClient,
		log:   opts.Logger,
		now:   opts.Now,
		sleep: opts.Sleep,
		self:  opts.Self,
	}
	if u.keys == nil {
		u.keys = update.TrustedKeys()
	}
	if u.log == nil {
		u.log = slog.New(slog.DiscardHandler)
	}
	u.log = u.log.With("component", u.cfg.Component, "service", u.cfg.Compose.Service)
	if u.now == nil {
		u.now = time.Now
	}
	if u.sleep == nil {
		u.sleep = sleepCtx
	}
	u.status = Status{Component: u.cfg.Component, Mode: u.cfg.Mode, Channel: u.cfg.Channel, State: protocol.UpdateStateIdle}

	err := updatestate.EnsureDir(u.cfg.StateDir)
	if err == nil {
		err = updatestate.CheckAncestors(u.cfg.StateDir)
	}
	if err != nil {
		code := codeStateDir
		var insecureDir *updatestate.InsecureDirError
		var insecurePath *updatestate.InsecurePathError
		if errors.As(err, &insecureDir) || errors.As(err, &insecurePath) {
			code = codeStateDirInsecure
		}
		// The state directory is unusable, so there is no status.json.
		u.log.Error("state directory unusable; not updating", "dir", u.cfg.StateDir, "error", err)
		u.status.State, u.status.LastError, u.status.CheckedAt = protocol.UpdateStateError, code, u.now().UTC()
		return Result{Outcome: OutcomeFailed, Status: u.status}
	}
	var res Result
	err = updatestate.WithLock(filepath.Join(u.cfg.StateDir, lockName), 0, func() error {
		res = u.withHostLock(func() Result { return u.locked(ctx) })
		return nil
	})
	switch {
	case errors.Is(err, updatestate.ErrLocked):
		u.log.Warn("another updater run holds the lock; doing nothing", "error", err)
		return Result{Outcome: OutcomeBusy, Status: u.status}
	case err != nil:
		u.log.Error("cannot take the state lock; not updating", "error", err)
		u.status.State, u.status.LastError, u.status.CheckedAt = protocol.UpdateStateError, codeLockFailed, u.now().UTC()
		return Result{Outcome: OutcomeFailed, Status: u.status}
	}
	return res
}

// locked is the run under the state lock. It always leaves status.json.
func (u *updater) locked(ctx context.Context) Result {
	res := u.decide(ctx)
	u.checkFailedDatabases(ctx)
	if u.self != nil {
		u.selfUpdate(ctx, &res)
	}
	u.status.CheckedAt = u.now().UTC()
	res.Status = u.status
	if r := u.st.LastRollback; r != nil {
		res.LastRollback = &Rollback{From: r.From, To: r.To, Reason: r.Reason, At: r.At}
	}
	res.FailedDatabases = slices.Clone(u.st.FailedDatabases)
	if err := saveStatus(u.cfg.StateDir, u.status); err != nil {
		u.log.Error("could not write status.json", "error", err)
	}
	return res
}

func (u *updater) decide(ctx context.Context) Result {
	st, err := loadState(u.cfg.StateDir, u.cfg.Component)
	if err != nil {
		return u.fail(codeStateCorrupt, err, "the state file is unusable; remove it to start over")
	}
	u.st, u.loaded = st, true
	if u.st.Installed != nil {
		u.status.CurrentVersion = u.st.Installed.Version
	}
	p, err := loadPending(u.cfg.StateDir)
	if err != nil {
		return u.fail(codeStateCorrupt, err, "the pending update record is unusable; check the service, then remove it")
	}
	if p != nil {
		return u.settle(ctx, *p)
	}
	if u.cfg.Mode == protocol.UpdateModeOff {
		u.status.State = protocol.UpdateStateOff
		u.log.Info("updates are off")
		return Result{Outcome: OutcomeOK}
	}
	if len(u.keys) == 0 {
		return u.fail(codeNoTrustedKeys, errors.New("this build trusts no release signing key"), "not checking the feed")
	}

	c, err := u.rt.Inspect(ctx)
	if err != nil {
		return u.fail(codeOr(err, codeInspectFailed), err, "cannot inspect the service")
	}
	if c.ID == "" {
		return u.fail(codeNoContainer, errors.New("the service has no container"), "start the service first; not updating")
	}

	man, err := u.checkFeed(ctx)
	if err != nil {
		return u.fail(codeOr(err, codeInvalidManifest), err, "feed check failed; keeping the running version")
	}

	im, ok := man.Image(u.cfg.Component)
	if !ok {
		return u.fail(codeNoImage, fmt.Errorf("release %s has no %s image", man.Version, u.cfg.Component), "not updating")
	}
	if im.Repository != "" && im.Repository != u.cfg.Repository {
		return u.fail(codeRepositoryMismatch, fmt.Errorf("the manifest names repository %q, this host runs %q", im.Repository, u.cfg.Repository),
			"refusing an image from another repository")
	}
	target, err := NewImageRef(u.cfg.Repository, im.Digest)
	if err != nil {
		return u.fail(codeInvalidDigest, err, "refusing the manifest's image reference")
	}

	cur, err := u.current(c, man.Version, target)
	if err != nil {
		return u.fail(codeOr(err, codeUnknownVersion), err, "cannot tell which release runs; not updating")
	}
	u.status.CurrentVersion = cur.version
	standby := u.cfg.ReadinessStatus == readinessStandby
	if standby && u.rp != nil {
		if res, done := u.standbyRunsFailed(ctx, c, cur); done {
			return res
		}
	}
	d, err := update.Evaluate(cur.version, man, u.policy())
	if err != nil {
		code := codeUnknownVersion
		if errors.Is(err, update.ErrInvalidManifest) {
			code = codeInvalidManifest
		}
		return u.fail(code, err, "cannot evaluate the release")
	}
	if d.Action != update.ActionNone {
		u.status.AvailableVersion, u.status.SecurityForced = d.Target, d.SecurityForced
	}
	switch d.Action {
	case update.ActionNone:
		u.status.State = protocol.UpdateStateUpToDate
		u.log.Info("up to date", "version", cur.version, "reason", d.Reason)
		return Result{Outcome: OutcomeOK}
	case update.ActionBlocked:
		u.status.State = protocol.UpdateStateBlocked
		u.log.Warn("a release is available but needs a manual update", "version", d.Target, "reason", d.Reason)
		return Result{Outcome: OutcomeOK}
	case update.ActionNotify:
		u.status.State = protocol.UpdateStateAvailable
		u.log.Info("a release is available", "version", d.Target, "reason", d.Reason)
		return Result{Outcome: OutcomeOK}
	}

	// d.Action is update.
	curVersion, _ := update.ParseVersion(cur.version) // "dev" never gets here
	// A release whose migrations would strand the running version (its
	// rollback floor is above it) takes the rollback-unsafe path: stop,
	// backup, database snapshot, and a swap back if it fails. Not on a
	// standby: its database is a read-only replica that follows the
	// primary's schema, and the standby cloud runs no migrations, so an
	// image rollback is all a rollback needs there; but it installs such a
	// release only once the primary did (standbyGate; docs/host-updater.md,
	// "Two cloud VPS").
	crosses := !im.RollbackSafeTo(curVersion)
	unsafe := crosses && !standby
	switch {
	case slices.Contains(u.st.FailedVersions, d.Target):
		u.status.State, u.status.LastError = protocol.UpdateStateRolledBack, codeVersionFailed
		u.log.Info("not installing a version that failed here before", "version", d.Target)
		return Result{Outcome: OutcomeOK}
	case crosses && u.rp == nil:
		// Without a configured database there is no rollback point (and a
		// standby cannot see what the primary did): never guess. The
		// operator configures it or installs by hand.
		u.status.State, u.status.LastError = protocol.UpdateStateAvailable, codeRollbackUnsafeUnconfigured
		u.log.Warn("the release is rollback-unsafe for the running version and the config has no database section; not installing it",
			"version", d.Target, "running", cur.version, "rollback_floor", im.RollbackFloor)
		return Result{Outcome: OutcomeOK}
	case unsafe && u.backedOff(d.Target):
		b := u.st.UnsafeBackoff
		u.status.State, u.status.LastError = protocol.UpdateStateDeferred, codeUnsafeBackoff
		u.log.Warn("the last rollback-unsafe attempt of this release failed with the service stopped; waiting before the next one "+
			"(zeroaggro-updater -clear-backoff tries at the next run)", "version", d.Target, "failed_with", b.Code, "at", b.At,
			"next_attempt", b.At.Add(unsafeBackoffPeriod))
		return Result{Outcome: OutcomeOK}
	}
	if crosses && standby {
		if res, wait := u.standbyGate(ctx, d.Target, im); wait {
			return res
		}
	}
	switch {
	case !d.SecurityForced && !u.cfg.Window.Contains(u.now()):
		u.status.State = protocol.UpdateStateDeferred
		u.log.Info("update deferred to the maintenance window", "version", d.Target, "window", u.cfg.Window.String())
		return Result{Outcome: OutcomeOK}
	}
	if unsafe {
		u.log.Info("the release is rollback-unsafe for the running version: installing it with a database snapshot",
			"version", d.Target, "running", cur.version, "rollback_floor", im.RollbackFloor)
		return u.installUnsafe(ctx, c, cur, d.Target, target)
	}
	return u.install(ctx, c, cur, d.Target, target)
}

// feedResult is the run's one feed check (checkFeed).
type feedResult struct {
	man update.Manifest
	// env is the envelope the check verified (nil on error): the staged
	// binary of a self-update verifies it again (self.go).
	env []byte
	err error
}

// checkFeed checks the signed feed of the channel once per run and
// persists the accepted manifest's State before anyone acts on it, so a
// replay is caught even across a crash right after the check. The service
// and the updater's own update (self.go) share the result. Errors carry
// their status code (codeOr).
func (u *updater) checkFeed(ctx context.Context) (update.Manifest, error) {
	if u.feed != nil {
		return u.feed.man, u.feed.err
	}
	u.feed = u.checkFeedOnce(ctx)
	return u.feed.man, u.feed.err
}

func (u *updater) checkFeedOnce(ctx context.Context) *feedResult {
	fail := func(err error) *feedResult { return &feedResult{err: err} }
	if !u.loaded {
		return fail(codedError{codeStateCorrupt, errors.New("the state file is not loaded")})
	}
	if len(u.keys) == 0 {
		return fail(codedError{codeNoTrustedKeys, errors.New("this build trusts no release signing key")})
	}
	client, err := u.feedClient()
	if err != nil {
		return fail(codedError{codeInvalidManifest, err})
	}
	man, fresh, env, err := client.CheckEnvelope(ctx, u.st.Channels[u.cfg.Channel])
	if err != nil {
		return fail(codedError{updatepolicy.FeedErrorCode(err), err})
	}
	u.st.Channels[u.cfg.Channel] = fresh
	if err := saveState(u.cfg.StateDir, u.st); err != nil {
		return fail(codedError{codeStateDir, fmt.Errorf("could not save the update state: %w", err)})
	}
	return &feedResult{man: man, env: env}
}

func (u *updater) feedClient() (*update.Client, error) {
	return update.NewClient(update.Options{
		FeedBaseURL: u.cfg.FeedURL, Channel: u.cfg.Channel, Keys: u.keys, HTTPClient: u.http, Now: u.now,
	})
}

// running is the release the service runs now.
type running struct {
	version string
	digest  string // a digest of the configured repository
}

// current works out the running release from the container's image:
//
//   - the digest this updater installed (or adopted) last: its version;
//   - the digest the verified manifest names: the manifest's version (and
//     it is adopted, so later runs know it without the manifest);
//   - otherwise the image's version label. The image must still carry a
//     digest of the configured repository: that is what a rollback
//     restores, so without one the updater does not install.
func (u *updater) current(c Container, manVersion string, target ImageRef) (running, error) {
	repo := u.cfg.Repository
	if in := u.st.Installed; in != nil && hasDigest(repo, in.Digest, c.RepoDigests) {
		return running{in.Version, in.Digest}, nil
	}
	if hasDigest(repo, target.Digest(), c.RepoDigests) {
		u.st.Installed = &installedRecord{Version: manVersion, Digest: target.Digest(), At: u.now().UTC()}
		if err := saveState(u.cfg.StateDir, u.st); err != nil {
			u.log.Warn("could not record the running release", "error", err)
		}
		return running{manVersion, target.Digest()}, nil
	}
	d := digestOf(repo, c.RepoDigests)
	if d == "" {
		return running{}, codedError{codeUnknownImage,
			fmt.Errorf("the running image %s has no digest of %s, so it could not be restored after a failed update", c.ImageID, repo)}
	}
	if c.Version != "dev" {
		if _, err := update.ParseVersion(c.Version); err != nil {
			return running{}, codedError{codeUnknownVersion, fmt.Errorf("the running image's %s label: %w", versionLabel, err)}
		}
	}
	return running{c.Version, d}, nil
}

func (u *updater) policy() update.Policy {
	if u.cfg.Mode == protocol.UpdateModeAuto {
		return update.PolicyAuto
	}
	return update.PolicyNotify
}

// install checks the host, backs up, pulls and switches to target, then
// verifies it. Nothing about the service changes before pending.json is on
// disk; from then on the run no longer stops for ctx (see Run).
func (u *updater) install(ctx context.Context, c Container, cur running, version string, target ImageRef) Result {
	before, res, ok := u.checkHost(ctx, cur)
	if !ok {
		return res
	}
	u.log.Info("installing update", "version", version, "image", target.String(), "from", cur.version)
	if err := u.rt.Backup(ctx); err != nil {
		return u.fail(codeBackupFailed, err, "the backup failed; not updating")
	}
	toID, err := u.rt.Pull(ctx, target)
	if err != nil {
		return u.fail(codeOr(err, codePullFailed), err, "the pull failed; keeping the running version")
	}
	p := u.newPending(c, cur, version, target, toID, before)
	if err := savePending(u.cfg.StateDir, p); err != nil {
		return u.fail(codeStateDir, err, "could not record the pending update; keeping the running version")
	}
	return u.switchTo(ctx, context.WithoutCancel(ctx), p, target)
}

// checkHost runs the checks every install starts with, before anything
// changes: that the running image has a digest to restore, the host
// (Runtime.Preflight), and the running version's readiness, which must be
// the configured status. It returns that status; ok is false when a check
// failed and res is the run's result.
func (u *updater) checkHost(ctx context.Context, cur running) (before string, res Result, ok bool) {
	if _, err := NewImageRef(u.cfg.Repository, cur.digest); err != nil {
		return "", u.fail(codeInvalidDigest, err, "cannot name the running image by digest"), false
	}
	if err := u.rt.Preflight(ctx); err != nil {
		return "", u.fail(codeOr(err, codePreflightFailed), err, "the host is not safe to update; not updating"), false
	}
	before, err := u.rt.Ready(ctx)
	if err != nil {
		// A relay older than /readyz answers 404 or its dashboard's page
		// (readiness_not_found):
		// updated by hand once (docs/relay-operations.md, "Docker").
		return "", u.fail(codeOr(err, codeNotReady), err, "the running version is not ready; not updating it"), false
	}
	if before != u.cfg.ReadinessStatus {
		// A standby that was promoted, or a primary that became a replica:
		// the host's role changed, and the health check would compare the
		// new version against the wrong one. The operator updates the
		// config (docs/ops.md, failover and failback).
		return "", u.fail(codeReadinessMismatch, fmt.Errorf("the service answers readiness status %q, but readiness_status is %q", before, u.cfg.ReadinessStatus),
			"the service's role is not the configured one; not updating"), false
	}
	return before, Result{}, true
}

// newPending is the pending record of an install from c (running cur) to
// version, image target with local ID toID.
func (u *updater) newPending(c Container, cur running, version string, target ImageRef, toID, before string) pendingFile {
	return pendingFile{
		Repository:      u.cfg.Repository,
		FromVersion:     cur.version,
		FromDigest:      cur.digest,
		FromImageID:     c.ImageID,
		ToVersion:       version,
		ToDigest:        target.Digest(),
		ToImageID:       toID,
		FromContainerID: c.ID,
		FromRestarts:    c.RestartCount,
		FromUser:        c.User,
		ExpectStatus:    before,
		StartedAt:       u.now().UTC(),
	}
}

// switchTo switches to p's new version, recorded in pending.json, and
// verifies it; work is ctx without its cancellation.
func (u *updater) switchTo(ctx, work context.Context, p pendingFile, target ImageRef) Result {
	if err := u.rt.Switch(work, target); err != nil {
		return u.switchFailed(ctx, work, p, err)
	}
	// Compose may succeed without changing the service, e.g. when a compose
	// file names the image some other way. The new version never ran, so
	// it is not blamed: the previous digest goes back into the override
	// file like after an interrupted switch.
	ictx, cancel := context.WithTimeout(work, inspectTimeout)
	c, err := u.rt.Inspect(ictx)
	cancel()
	if err == nil && c.ID != "" && c.ImageID == p.FromImageID && p.ToImageID != p.FromImageID {
		return u.undoUnused(work, p, codeSwitchNoEffect,
			fmt.Errorf("docker compose up succeeded, but the service still runs the previous image %s", p.FromImageID))
	}
	return u.verify(work, p)
}

// switchFailed handles a failed switch to p's new version:
//
//   - nothing was switched (ErrNotSwitched: a host check or the override
//     write failed): drop pending.json, blame nothing;
//   - the switch was cut off (ctx stopped, or a Docker call ran out of
//     time): Compose may be halfway, so pending.json stays and the next run
//     settles it by what actually runs; nothing is blamed;
//   - Compose failed: blame the version and restore the previous digest.
func (u *updater) switchFailed(ctx, work context.Context, p pendingFile, err error) Result {
	switch {
	case errors.Is(err, ErrNotSwitched) && p.Unsafe != nil:
		// The service is stopped and the new version never ran: start the
		// previous one on the database as it is.
		return u.undoUnused(work, p, codeOr(err, codeSwitchFailed), err)
	case errors.Is(err, ErrNotSwitched):
		if rerr := removePending(u.cfg.StateDir); rerr != nil {
			u.log.Warn("could not remove pending.json; the next run settles it", "error", rerr)
		}
		return u.fail(codeOr(err, codeSwitchFailed), err, "could not switch; nothing changed, keeping the running version")
	case (ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) && p.Unsafe != nil:
		return u.fail(codeSwitchCutOff, err, "the switch was interrupted with the service stopped; it may stay down until the next run settles the pending update")
	case ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		return u.fail(codeSwitchFailed, err, "the switch was interrupted; the next run settles the pending update")
	}
	u.log.Error("could not switch to the new version", "version", p.ToVersion, "error", err)
	return u.rollback(work, p, reasonSwitchFailed, codeSwitchFailed)
}

// verify checks the health of p's new version and commits or rolls back.
func (u *updater) verify(ctx context.Context, p pendingFile) Result {
	if err := u.health(ctx, p.ToImageID, p.ExpectStatus, baseline{p.FromContainerID, p.FromRestarts}); err != nil {
		u.log.Error("the new version is unhealthy; rolling back", "version", p.ToVersion, "error", err)
		return u.rollback(ctx, p, reasonUnhealthy, codeUnhealthy)
	}
	u.st.Installed = &installedRecord{Version: p.ToVersion, Digest: p.ToDigest, At: u.now().UTC()}
	if prev := (installedRecord{Version: p.FromVersion, Digest: p.FromDigest, At: u.now().UTC()}); prev.valid() && p.FromVersion != p.ToVersion {
		u.st.Previous = &prev
	}
	u.st.FailedVersions = updatestate.PruneVersions(u.st.FailedVersions, p.ToVersion)
	u.st.LastRollback = nil
	u.st.UnsafeBackoff = nil
	var older []snapshotRecord
	if p.Unsafe != nil {
		older = u.keepSnapshot(p)
	}
	if err := saveState(u.cfg.StateDir, u.st); err != nil {
		// pending.json stays, so the next run commits it again.
		return u.fail(codeStateDir, err, "the new version is healthy but could not be recorded; the next run settles it")
	}
	if err := removePending(u.cfg.StateDir); err != nil {
		u.log.Warn("could not remove pending.json; the next run settles it", "error", err)
	}
	if p.Unsafe != nil {
		u.dropSnapshots(ctx, older)
	}
	u.status.State, u.status.LastError, u.status.CurrentVersion = protocol.UpdateStateUpToDate, "", p.ToVersion
	u.status.AvailableVersion, u.status.SecurityForced = "", false
	u.log.Info("update installed and healthy", "version", p.ToVersion, "image", p.Repository+"@"+p.ToDigest)
	return Result{Outcome: OutcomeOK, Installed: true}
}

// rollback blames p's new version for good, then restores the previous
// digest and checks its health. If that fails too, pending.json stays and
// every later run tries the restore again; nothing new is installed
// meanwhile. A rollback-unsafe install swaps the databases back first
// (swapBack).
func (u *updater) rollback(ctx context.Context, p pendingFile, reason, code string) Result {
	u.blame(p, reason)
	if p.Unsafe != nil {
		return u.swapBack(ctx, p)
	}
	return u.rolledBack(ctx, p, code)
}

func (u *updater) blame(p pendingFile, reason string) {
	u.st.FailedVersions = updatestate.AddVersion(u.st.FailedVersions, p.ToVersion, maxFailedVersions)
	u.st.LastRollback = &rollbackRecord{From: p.ToVersion, To: p.FromVersion, At: u.now().UTC(), Reason: reason}
	if err := saveState(u.cfg.StateDir, u.st); err != nil {
		u.log.Error("could not record the failed version; it may be tried again", "version", p.ToVersion, "error", err)
	}
}

// rolledBack restores p's previous digest after the new version was
// blamed. code is the status code of a successful restore.
func (u *updater) rolledBack(ctx context.Context, p pendingFile, code string) Result {
	if err := u.restore(ctx, p); err != nil {
		u.status.RolledBackFrom = p.ToVersion
		return u.fail(codeRollbackFailed, err, "ROLLBACK FAILED: the previous version is not healthy; fix the service by hand, the next run tries the restore again")
	}
	u.status.State, u.status.LastError = protocol.UpdateStateRolledBack, code
	u.status.CurrentVersion, u.status.RolledBackFrom = p.FromVersion, p.ToVersion
	u.log.Warn("rolled back; the failed version is never tried again", "failed", p.ToVersion, "running", p.FromVersion)
	return Result{Outcome: OutcomeRolledBack}
}

// undoUnused is undo for a switch known not to have taken effect: the
// caller holds positive evidence that p's new version never ran (this run
// never switched, Compose refused before it changed anything, or the
// service was never recreated). For a rollback-unsafe install that means
// the new version never touched the database: no swap, and the snapshot,
// if one was made, is of no use and is dropped first; nothing but the
// updater can have made it, since the install refused a taken name. A copy
// the database server is still finishing cannot be dropped yet and stays
// (the next install refuses with snapshot_exists).
//
// The evidence is recorded first (phase stop, which never swaps), so a
// later settle only drops and restores again: the restore may recreate
// the container with the previous image and then fail, which a settle in
// phase snapshotted would read as "the new version may have run" and swap
// back, over a database that has the previous version's writes since.
// In phase stop a copy may still run in the server (a run killed during
// it): it is ended before the drop.
//
// Never call it on the mere absence of the new version: a settle that
// finds no container cannot tell whether the new version ran (and
// migrated) before it went away; settleUnsafe swaps back instead.
func (u *updater) undoUnused(ctx context.Context, p pendingFile, code string, cause error) Result {
	if p.Unsafe != nil && (p.Unsafe.Phase == phaseStop || p.Unsafe.Phase == phaseSnapshotted) {
		rp := u.rp.WithImage(p.fromImage())
		if p.Unsafe.Phase == phaseStop {
			if err := rp.StopCopy(ctx); err != nil {
				u.log.Warn("could not end a database copy that may still run; the next attempt refuses with snapshot_exists if it finishes", "error", err)
			}
		} else {
			rec := *p.Unsafe
			rec.Phase = phaseStop
			p.Unsafe = &rec
			if err := savePending(u.cfg.StateDir, p); err != nil {
				// Without it a failed restore leaves phase snapshotted: the next
				// run may swap back. After a drop it finds no snapshot
				// (swap_failed, the service stopped); only a drop that fails
				// too leaves the old snapshot to swap in.
				u.log.Warn("could not record that the new version never ran", "error", err)
			}
		}
		if err := rp.Drop(ctx, p.Unsafe.Snapshot); err != nil {
			u.log.Warn("could not drop the unused database snapshot; drop it by hand, or the next attempt refuses with snapshot_exists",
				"snapshot", p.Unsafe.Snapshot, "error", err)
		}
	}
	return u.undo(ctx, p, code, cause)
}

// undo restores p's previous digest without blaming the new version: the
// switch did not take effect. With code "" (settling an interrupted run)
// the run is fine; otherwise it failed with code, for cause. It never
// touches a database: see undoUnused.
func (u *updater) undo(ctx context.Context, p pendingFile, code string, cause error) Result {
	if err := u.restore(ctx, p); err != nil {
		return u.fail(codeRollbackFailed, err, "ROLLBACK FAILED: the previous version is not healthy; fix the service by hand, the next run tries the restore again")
	}
	u.status.CurrentVersion = p.FromVersion
	if code == "" {
		u.status.State = protocol.UpdateStateIdle
		u.log.Info("the interrupted update did not take effect; the previous version runs again", "version", p.FromVersion)
		return Result{Outcome: OutcomeOK}
	}
	return u.fail(code, cause, "the update did not take effect; the previous version runs again and the new one is not blamed")
}

// restore switches back to p's previous digest, checks its health and
// removes pending.json. It makes sure that image is present first
// (pulling it by digest if it is gone) and that it is still the image
// that ran before (FromImageID).
func (u *updater) restore(ctx context.Context, p pendingFile) error {
	from, err := p.from()
	if err != nil {
		return err
	}
	pctx, cancel := context.WithTimeout(ctx, restorePullTimeout)
	id, err := u.rt.Pull(pctx, from)
	cancel()
	if err != nil {
		return err
	}
	if id != p.FromImageID {
		return fmt.Errorf("%s is image %s now, not %s as before the update; not restoring another image", from, id, p.FromImageID)
	}
	// The health baseline is the container before the switch back: Compose
	// keeps it if it already runs the previous image, with its restarts.
	var base baseline
	ictx, cancel := context.WithTimeout(ctx, inspectTimeout)
	if c, err := u.rt.Inspect(ictx); err == nil {
		base = baseline{c.ID, c.RestartCount}
	}
	cancel()
	if err := u.rt.Switch(ctx, from); err != nil {
		return err
	}
	if err := u.health(ctx, p.FromImageID, p.ExpectStatus, base); err != nil {
		return err
	}
	if err := removePending(u.cfg.StateDir); err != nil {
		u.log.Warn("could not remove pending.json; the next run settles it", "error", err)
	}
	return nil
}

// settle finishes the update a previous run left in pending.json. After
// the first Inspect, it runs to the end like an install (see Run).
//
//   - its version is already blamed (the run died during the rollback):
//     restore the previous digest;
//   - the new image runs: check its health, then commit or roll back;
//   - the previous image runs, or no container at all: nothing shows the
//     new version failed (the switch never took effect, or was cut off),
//     so restore the previous digest without blaming it;
//   - a third image: blame and restore.
func (u *updater) settle(ctx context.Context, p pendingFile) Result {
	u.log.Warn("settling an update a previous run did not finish", "from", p.FromVersion, "to", p.ToVersion, "started", p.StartedAt)
	if p.Unsafe != nil {
		switch {
		case u.rp == nil || u.cfg.Database == nil:
			return u.fail(codeRollbackUnsafeUnconfigured, errNoRollbackPoint,
				"pending.json records a rollback-unsafe install, but the config has no database section; put it back, the next run settles the update")
		case p.Unsafe.Database != u.cfg.Database.Name:
			return u.fail(codeStateCorrupt, fmt.Errorf("pending.json names database %s, the config %s", p.Unsafe.Database, u.cfg.Database.Name),
				"the pending rollback-unsafe install is for another database; put the config back")
		}
	}
	c, err := u.rt.Inspect(ctx)
	if err != nil {
		return u.fail(codeOr(err, codeInspectFailed), err, "cannot inspect the service; the next run settles the pending update")
	}
	ctx = context.WithoutCancel(ctx)
	if p.Unsafe != nil {
		return u.settleUnsafe(ctx, p, c)
	}
	switch {
	case slices.Contains(u.st.FailedVersions, p.ToVersion):
		return u.rolledBack(ctx, p, codeUnhealthy)
	case c.ID != "" && c.ImageID == p.ToImageID:
		return u.verify(ctx, p)
	case c.ID == "" || c.ImageID == p.FromImageID:
		return u.undo(ctx, p, "", nil)
	}
	u.log.Error("the service runs neither the previous nor the new image", "image", c.ImageID)
	return u.rollback(ctx, p, reasonInterrupted, codeUnhealthy)
}

// baseline is the container that ran when a switch started and its
// restart count then. Compose keeps that container when the image does not
// change, and restarts it had before do not count against the health.
type baseline struct {
	containerID string
	restarts    int
}

// restartsSince is how often c restarted since the baseline: a container
// other than the baseline's counts every restart.
func (b baseline) restartsSince(c Container) int {
	if b.containerID != "" && c.ID == b.containerID {
		return c.RestartCount - b.restarts
	}
	return c.RestartCount
}

// health waits up to the rollback timeout for the service to run image
// imageID healthy: the same container all along, no restart since base,
// running, and the readiness endpoint answering 200 with status expect,
// all of it without a break for stableFor. A restart, another container
// or image, or another readiness status fails at once.
//
// Its Docker calls are cut off healthGrace after the rollback timeout, so
// a hanging docker CLI cannot stretch it.
func (u *updater) health(ctx context.Context, imageID, expect string, base baseline) error {
	ctx, cancel := context.WithTimeout(ctx, u.cfg.RollbackTimeout+healthGrace)
	defer cancel()
	deadline := u.now().Add(u.cfg.RollbackTimeout)
	var id string
	var since time.Time
	var last error
	for {
		c, err := u.rt.Inspect(ctx)
		switch {
		case err != nil:
			last, since = err, time.Time{}
		case c.ID == "":
			return errors.New("the service has no container")
		case id != "" && c.ID != id:
			return errors.New("the service's container was replaced")
		case base.restartsSince(c) > 0:
			return fmt.Errorf("the container restarted %d times since the switch", base.restartsSince(c))
		case c.ImageID != imageID:
			return fmt.Errorf("the container runs image %s, not %s", c.ImageID, imageID)
		case !c.Running:
			return errors.New("the container is not running")
		default:
			id = c.ID
			status, err := u.rt.Ready(ctx)
			switch {
			case err != nil:
				last, since = err, time.Time{}
			case status != expect:
				return fmt.Errorf("readiness status %q, want %q as before the switch", status, expect)
			case since.IsZero():
				since = u.now()
			}
			if !since.IsZero() && u.now().Sub(since) >= stableFor {
				return nil
			}
		}
		if !u.now().Before(deadline) {
			if last == nil {
				last = errors.New("not stable long enough")
			}
			return fmt.Errorf("not healthy within %s: %w", u.cfg.RollbackTimeout, last)
		}
		if err := u.sleep(ctx, pollInterval); err != nil {
			return err
		}
	}
}

// fail sets the error status and logs err.
func (u *updater) fail(code string, err error, msg string) Result {
	u.status.State, u.status.LastError = protocol.UpdateStateError, code
	u.log.Error(msg, "code", code, "error", err)
	return Result{Outcome: OutcomeFailed}
}

// codedError carries a status code with an error.
type codedError struct {
	code string
	err  error
}

func (e codedError) Error() string { return e.err.Error() }
func (e codedError) Unwrap() error { return e.err }

// codeOr is err's status code, or def when it carries none.
func codeOr(err error, def string) string {
	var ce codedError
	if errors.As(err, &ce) {
		return ce.code
	}
	return def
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
