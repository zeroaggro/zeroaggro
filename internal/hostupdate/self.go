package hostupdate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/atomicfile"
	"github.com/zeroaggro/zeroaggro/internal/binswap"
	"github.com/zeroaggro/zeroaggro/internal/updatestate"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// The updater's own binary and the host-wide state of its updates (ADR
// 0010, "The updater updates itself"). Fixed, not configurable: the units
// start this path, and every instance of the host shares the binary.
const (
	DefaultSelfBinary   = "/usr/local/bin/zeroaggro-updater"
	DefaultSelfStateDir = "/var/lib/zeroaggro-updater-self"
	// DefaultConfigDir holds the config of every updater instance on the
	// host (HostConfigs): what the binary must work with, since every
	// instance runs it.
	DefaultConfigDir = "/etc/zeroaggro"
	// SelfGuardEnv is set (to "1") by the shipped units, which also run the
	// start guard (-self-guard) and may write the binary's directory. A run
	// without it only reports a new release of the updater: without the
	// guard nothing rolls a broken binary back.
	SelfGuardEnv = "ZEROAGGRO_UPDATER_SELF_GUARD"
)

// selfCheckTimeout bounds the staged binary's self-check. A var for tests.
var selfCheckTimeout = 30 * time.Second

const (
	// selfLockWait bounds the wait for self.lock, which is only held for
	// short file updates.
	selfLockWait = 30 * time.Second
	// maxSelfStarts is how many unit starts a new binary gets to complete
	// a run before the guard puts the previous one back.
	maxSelfStarts = 2
	// maxSelfCheckOutput caps what is read of the self-check's output.
	maxSelfCheckOutput = 4 << 10
	// maxSelfRefundAge bounds how long after the swap the guard leaves a
	// start refundable (selfPending.openRefund), which its run refunds when
	// its feed check failed (settleSelf): a new binary that never passes
	// one is put back after that, like one that cannot start.
	maxSelfRefundAge = 24 * time.Hour
)

// hostLockWait bounds the wait for the host lock, which an exclusive
// holder (a swap of the binary) keeps for well under a minute. A var for
// tests.
var hostLockWait = 2 * time.Minute

// Status codes of the updater's own update (SelfStatus.LastError). Feed
// errors keep the feed's codes (updatepolicy.FeedErrorCode).
const (
	codeSelfStateDir         = "self_state_dir_unwritable"
	codeSelfStateDirInsecure = "self_state_dir_insecure"
	codeSelfStateCorrupt     = "self_state_corrupt"
	codeSelfLockFailed       = "self_lock_failed"
	// codeSelfBusy: another instance's run holds the host lock, so the
	// binary is not swapped under it; the next run tries again.
	codeSelfBusy = "self_busy"
	// codeSelfWaitsForService: this run changed the service (or left a
	// pending update of it); one change at a time.
	codeSelfWaitsForService = "self_waits_for_service"
	// Reported only, never installed.
	codeSelfInContainer  = "self_in_container"
	codeSelfNotInstalled = "self_not_installed"
	codeSelfUnguarded    = "self_unguarded"
	// codeSelfUnversioned: the running updater is no release build ("dev"
	// or no version), so it cannot tell whether a release is newer. It
	// reports, never installs.
	codeSelfUnversioned = "self_unversioned"
	// Refused.
	codeSelfBinaryInsecure = "self_binary_insecure"
	codeSelfVersionFailed  = "self_version_failed"
	// codeSelfConfigInvalid: an updater config of the host (HostConfigs),
	// or its state file, does not load, so no new binary could be checked
	// against it. Nothing is blamed.
	codeSelfConfigInvalid = "self_config_invalid"
	// Failures of an install; only the self-check blames the version.
	codeSelfDownloadFailed = "self_download_failed"
	codeSelfHashMismatch   = "self_hash_mismatch"
	codeSelfSizeMismatch   = "self_size_mismatch"
	codeSelfCheckFailed    = "self_check_failed"
	codeSelfCheckTimeout   = "self_check_timeout"
	codeSelfSwapFailed     = "self_swap_failed"
	// codeSelfRolledBack: the guard put the previous binary back after the
	// new one failed to complete a run (selfState.LastRollback).
	codeSelfRolledBack = "self_rolled_back"
	// Failures of the start guard (SelfStatus.GuardError); the state
	// directory's codes are used too.
	codeSelfGuardFailed   = "self_guard_failed"
	codeSelfRestoreFailed = "self_restore_failed"
)

// SelfOptions configures the updater's own update in Run. nil (the
// zero Options) skips it: tests of the service never touch a binary.
type SelfOptions struct {
	// Binary is the installed updater (DefaultSelfBinary): what the units
	// start and what an install replaces.
	Binary string
	// StateDir is the host-wide self state directory (DefaultSelfStateDir).
	StateDir string
	// Executable is a path that resolves to the running binary's file:
	// "/proc/self/exe" on Linux, which still names the running file after
	// a swap replaced Binary.
	Executable string
	// Version is the running updater's version (buildinfo.Version).
	Version string
	// ConfigPath is the config the run loaded; the self-check of a staged
	// binary verifies the run's feed envelope against its channel and state.
	ConfigPath string
	// ConfigDir holds the other instances' configs (DefaultConfigDir,
	// HostConfigs); the self-check loads them all.
	ConfigDir string
	// InvocationID is the unit start's systemd INVOCATION_ID, which the start
	// guard records when it counts a start (selfPending.Refundable).
	InvocationID string
	// InContainer is set when the updater runs in a container (the
	// sidecar): its binary is the image's, so it only reports.
	InContainer bool
	// Guarded is set when the unit runs the start guard (SelfGuardEnv).
	Guarded bool
	// RunCheck runs the staged binary at path with args (selfCheckArgs) and
	// returns its standard output; nil executes it.
	RunCheck func(ctx context.Context, path string, args []string) ([]byte, error)
}

// HostSelf is the SelfOptions of a run on a host.
func HostSelf(configPath, version string, inContainer bool) *SelfOptions {
	return &SelfOptions{
		Binary:       DefaultSelfBinary,
		StateDir:     DefaultSelfStateDir,
		Executable:   "/proc/self/exe",
		Version:      version,
		ConfigPath:   configPath,
		ConfigDir:    DefaultConfigDir,
		InvocationID: os.Getenv("INVOCATION_ID"),
		InContainer:  inContainer,
		Guarded:      os.Getenv(SelfGuardEnv) == "1",
	}
}

// SelfCheckLine is what "zeroaggro-updater -self-check" prints when the
// binary of version works with the host's config and state.
func SelfCheckLine(version string) string {
	return "zeroaggro-updater " + version + " self-check ok\n"
}

// hostLock is a lock file of the self state directory: the host-wide run
// lock (hostLockName) or the install lock (selfInstallLockName).
type hostLock struct{ f *os.File }

func openHostLock(dir string) (*hostLock, error) { return openLockFile(dir, hostLockName) }

func openLockFile(dir, name string) (*hostLock, error) {
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	return &hostLock{f}, nil
}

// shared takes the lock shared, waiting up to wait for an exclusive holder.
func (h *hostLock) shared(wait time.Duration) error {
	deadline := time.Now().Add(wait)
	for {
		busy, err := updatestate.TryLockShared(h.f)
		if err == nil {
			return nil
		}
		if !busy {
			return err
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("%w (%v)", updatestate.ErrLocked, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// exclusive tries once to hold the lock exclusively; busy reports another
// holder. Converting a shared hold is not atomic (flock(2)): when busy,
// the caller may have lost its shared hold.
func (h *hostLock) exclusive() (busy bool, err error) { return updatestate.TryLock(h.f) }

func (h *hostLock) close() { h.f.Close() }

// prepareSelfDir creates the self state directory (root-only) and checks
// that nobody else can change it or a directory above it.
func prepareSelfDir(dir string) error {
	err := updatestate.EnsureDir(dir)
	if err == nil {
		err = updatestate.CheckAncestors(dir)
	}
	if err == nil {
		err = updatestate.EnsureDir(filepath.Join(dir, selfStagingName))
	}
	return err
}

func selfDirCode(err error) string {
	var insecureDir *updatestate.InsecureDirError
	var insecurePath *updatestate.InsecurePathError
	if errors.As(err, &insecureDir) || errors.As(err, &insecurePath) {
		return codeSelfStateDirInsecure
	}
	return codeSelfStateDir
}

// withHostLock runs fn holding the host lock shared, so no binary swap of
// any instance happens during this run's service work. A host lock that
// stays held exclusively makes the run busy. Without a usable self state
// directory nothing can swap the binary either, so fn runs without it and
// the self step reports the directory.
func (u *updater) withHostLock(fn func() Result) Result {
	if u.self == nil || u.self.InContainer {
		return fn()
	}
	if err := prepareSelfDir(u.self.StateDir); err != nil {
		u.selfDirErr = err
		return fn()
	}
	h, err := openHostLock(u.self.StateDir)
	if err != nil {
		u.selfDirErr = err
		return fn()
	}
	defer h.close()
	if err := h.shared(hostLockWait); err != nil {
		if errors.Is(err, updatestate.ErrLocked) {
			u.log.Warn("the updater's binary is being swapped; doing nothing this run", "error", err)
			return Result{Outcome: OutcomeBusy, Status: u.status}
		}
		u.selfDirErr = err
		return fn()
	}
	u.host = h
	return fn()
}

// selfUpdate is the last step of a run: the updater's own binary (ADR
// 0010, "The updater updates itself"). It commits a swapped-in binary whose
// run got this far with a feed check that passed, then decides on the feed's tools[] entry for this platform
// with the service's policy rules (self_update for the mode, the config's
// channel and window, majors only notify, security ignores the window, no
// downgrade, a failed version is never retried), and installs at most one
// release: download and verify against the signed manifest, copy next to
// the binary, run its self-check, keep the old one as .prev, rename the new
// one over it. The swapped-in binary proves itself by completing a run that
// fetched and verified the signed feed; the start guard (SelfGuard) puts the
// previous one back if it does not.
//
// It never changes res.Outcome: the exit code stays the service's, and the
// self status shows in status.json and the report.
func (u *updater) selfUpdate(ctx context.Context, res *Result) {
	o := u.self
	defer func() {
		// The last failed self-update, as this step left it.
		if o.InContainer || u.selfDirErr != nil {
			return
		}
		if st, err := loadSelfState(o.StateDir); err == nil && st.LastRollback != nil {
			r := st.LastRollback
			res.SelfRollback = &Rollback{From: r.From, To: r.To, Reason: r.Reason, At: r.At}
		} else if err == nil {
			res.SelfRollback = nil
		}
	}()
	s := &SelfStatus{State: protocol.UpdateStateIdle, CurrentVersion: o.Version}
	u.status.Self = s
	if o.InContainer {
		u.selfNotifyOnly(ctx, s)
		return
	}
	off := u.cfg.SelfUpdate == protocol.UpdateModeOff
	if u.selfDirErr != nil {
		if off && !selfPendingExists(o.StateDir) {
			s.State = protocol.UpdateStateOff
			return
		}
		u.selfFail(s, selfDirCode(u.selfDirErr), u.selfDirErr, "the updater's self state directory is unusable; it does not update itself")
		return
	}
	u.selfGuardStatus(s)
	// A swapped-in binary that this process runs commits only if this run's
	// feed check passed: check it now, outside self.lock (a GET may take a
	// minute), unless the service step did already.
	peek, perr := loadSelfPending(o.StateDir)
	if off && peek == nil && perr == nil {
		s.State = protocol.UpdateStateOff
		return
	}
	if peek != nil && peek.ToVersion == o.Version && u.selfIsTarget() {
		u.checkFeed(ctx)
	}
	var st selfState
	var pending *selfPending
	var stop bool
	err := updatestate.WithLock(filepath.Join(o.StateDir, selfLockName), selfLockWait, func() error {
		var err error
		if st, err = loadSelfState(o.StateDir); err != nil {
			return codedError{codeSelfStateCorrupt, err}
		}
		if pending, err = loadSelfPending(o.StateDir); err != nil {
			return codedError{codeSelfStateCorrupt, err}
		}
		if pending != nil {
			stop, err = u.settleSelf(s, &st, *pending)
		}
		return err
	})
	if err != nil {
		u.selfFail(s, codeOr(err, codeSelfLockFailed), err, "the updater's self state is unusable; it does not update itself (remove the file to start over)")
		return
	}
	if stop {
		return
	}
	if off {
		s.State = protocol.UpdateStateOff
		return
	}
	man, tool, d, ok := u.selfDecide(ctx, s)
	if !ok || d.Action != update.ActionUpdate {
		return
	}
	switch {
	case slices.Contains(st.FailedVersions, d.Target):
		s.State, s.LastError, s.RolledBackFrom = protocol.UpdateStateRolledBack, codeSelfVersionFailed, d.Target
		u.log.Info("not installing an updater version that failed here before", "version", d.Target)
		return
	}
	if err := checkSelfBinary(o.Binary); err != nil {
		u.selfFail(s, codeSelfBinaryInsecure, err, "the installed updater binary is not root's own 0755 file; it does not update itself")
		return
	}
	switch {
	case !u.selfIsTarget():
		s.State, s.LastError = protocol.UpdateStateAvailable, codeSelfNotInstalled
		u.log.Warn("a new updater release is available, but this run's binary is not "+o.Binary+"; install it there by hand (docs/host-updater.md, \"Updating the updater\")",
			"version", d.Target)
		return
	case !o.Guarded:
		s.State, s.LastError = protocol.UpdateStateAvailable, codeSelfUnguarded
		u.log.Warn("a new updater release is available, but the unit has no start guard ("+SelfGuardEnv+"); install the current units (docs/host-updater.md, \"Updating the updater\")",
			"version", d.Target)
		return
	}
	switch {
	case !d.SecurityForced && !u.cfg.Window.Contains(u.now()):
		s.State = protocol.UpdateStateDeferred
		u.log.Info("updater self-update deferred to the maintenance window", "version", d.Target, "window", u.cfg.Window.String())
		return
	case res.Installed || res.Outcome == OutcomeRolledBack || u.servicePending():
		s.State, s.LastError = protocol.UpdateStateDeferred, codeSelfWaitsForService
		u.log.Info("the service changed in this run; the updater updates itself at the next run", "version", d.Target)
		return
	}
	u.selfInstall(ctx, s, man, tool, d)
}

// selfGuardStatus reports the last start guard's failure (self-guard.json):
// the unit starts whatever the guard found, so the run tells.
func (u *updater) selfGuardStatus(s *SelfStatus) {
	r, err := loadGuardRecord(u.self.StateDir)
	switch {
	case err != nil:
		s.GuardError = codeSelfStateCorrupt
		u.log.Error("cannot read the start guard's record", "error", err)
	case r != nil && r.Result == GuardFailed:
		s.GuardError = r.Error
		if s.GuardError == "" {
			s.GuardError = codeSelfGuardFailed
		}
		u.log.Error("the start guard failed at the last unit start, so nothing would put a broken new updater binary back; its journal lines say why (docs/host-updater.md, \"Updating the updater\")",
			"code", s.GuardError, "at", r.At)
	}
}

// selfNotifyOnly is the sidecar's self step: the binary is the image's, so
// a newer release is only reported (docs/host-updater.md, "Sidecar").
func (u *updater) selfNotifyOnly(ctx context.Context, s *SelfStatus) {
	if u.cfg.SelfUpdate == protocol.UpdateModeOff {
		s.State = protocol.UpdateStateOff
		return
	}
	_, _, d, ok := u.selfDecide(ctx, s)
	if ok && d.Action == update.ActionUpdate {
		s.State, s.LastError = protocol.UpdateStateAvailable, codeSelfInContainer
		u.log.Info("a new updater release is available; the sidecar runs the image's binary, so rebuild or re-pin its image (docs/host-updater.md, \"Sidecar\")",
			"version", d.Target)
	}
}

// selfDecide checks the feed (the run's check, if it made one) and
// evaluates its updater for this platform. ok is false when it set the
// final status; otherwise d is update and the caller decides on.
func (u *updater) selfDecide(ctx context.Context, s *SelfStatus) (update.Manifest, update.Artifact, update.Decision, bool) {
	if _, err := update.ParseVersion(u.self.Version); err != nil {
		// A hand build ("dev"): no release is newer or older than it.
		s.LastError = codeSelfUnversioned
		u.log.Warn("the updater is no release build, so it does not update itself (docs/host-updater.md, \"Updating the updater\")",
			"version", u.self.Version)
		return update.Manifest{}, update.Artifact{}, update.Decision{}, false
	}
	man, err := u.checkFeed(ctx)
	if err != nil {
		u.selfFail(s, codeOr(err, codeInvalidManifest), err, "feed check failed; the updater keeps its binary")
		return man, update.Artifact{}, update.Decision{}, false
	}
	tool, ok := man.Tool(update.ComponentUpdater, runtime.GOOS, runtime.GOARCH)
	if !ok {
		// A feed from before tools[], or a release without an updater for
		// this platform: nothing to tell.
		u.log.Debug("the release has no updater binary for this platform", "version", man.Version)
		return man, tool, update.Decision{}, false
	}
	policy := update.PolicyNotify
	if u.cfg.SelfUpdate == protocol.UpdateModeAuto {
		policy = update.PolicyAuto
	}
	d, err := update.Evaluate(u.self.Version, man, policy)
	if err != nil {
		u.selfFail(s, codeInvalidManifest, err, "cannot evaluate the updater release")
		return man, tool, d, false
	}
	if d.Action != update.ActionNone {
		s.AvailableVersion, s.SecurityForced = d.Target, d.SecurityForced
	}
	switch d.Action {
	case update.ActionNone:
		s.State = protocol.UpdateStateUpToDate
		return man, tool, d, false
	case update.ActionBlocked:
		s.State = protocol.UpdateStateBlocked
		u.log.Warn("an updater release is available but needs a manual update", "version", d.Target, "reason", d.Reason)
		return man, tool, d, false
	case update.ActionNotify:
		s.State = protocol.UpdateStateAvailable
		u.log.Info("an updater release is available", "version", d.Target, "reason", d.Reason)
		return man, tool, d, false
	}
	return man, tool, d, true
}

// servicePending reports whether the service's pending.json exists.
func (u *updater) servicePending() bool {
	p, err := loadPending(u.cfg.StateDir)
	return p != nil || err != nil
}

// selfIsTarget reports whether this process runs the installed binary.
func (u *updater) selfIsTarget() bool {
	exe, err := os.Stat(u.self.Executable)
	if err != nil {
		return false
	}
	bin, err := os.Lstat(u.self.Binary)
	return err == nil && os.SameFile(exe, bin)
}

// settleSelf deals with a swap an earlier run left in self-pending.json,
// under self.lock. stop is true when the self step ends here.
//
// The new binary commits when it completes a run whose signed-feed check
// passed: that is its health check. A run whose feed check failed, for any
// reason (unreachable, replayed, expired, invalid, or the verified state
// not saved), is neither: the feed host must not be able to get a release
// blamed, and the self-check already proved before the swap that this
// binary verifies the real feed. So the start the guard counted for this
// unit start is refunded, as long as the guard left it refundable (for
// maxSelfRefundAge after the swap). A start that ends any other way before
// the commit stays counted, and so does every start after the refund
// window: a binary that rejects the good feed is put back after a day.
func (u *updater) settleSelf(s *SelfStatus, st *selfState, p selfPending) (stop bool, err error) {
	o := u.self
	paths := binswap.For(o.Binary)
	if o.Version == p.ToVersion && u.selfIsTarget() {
		if u.feed == nil || u.feed.err != nil {
			return true, u.selfNotProven(s, p)
		}
		st.Installed = &selfInstalled{Version: p.ToVersion, SHA256: p.ToSHA256, At: u.now().UTC()}
		st.FailedVersions = updatestate.PruneVersions(st.FailedVersions, p.ToVersion)
		st.LastRollback = nil
		if err := saveSelfState(o.StateDir, *st); err != nil {
			return true, codedError{codeSelfStateDir, err}
		}
		if err := removeSelfPending(o.StateDir); err != nil {
			return true, codedError{codeSelfStateDir, err}
		}
		s.State = protocol.UpdateStateUpToDate
		u.log.Info("the updater's new binary completed a run; self-update committed", "version", p.ToVersion, "from", p.FromVersion)
		return true, nil
	}
	if binswap.SameFile(paths.Live, paths.Prev) {
		// The run died between writing the record and the rename: the old
		// binary is still live, and the new one never ran.
		u.log.Warn("an earlier self-update did not swap the binary; forgetting it", "version", p.ToVersion)
		return false, removeSelfPending(o.StateDir)
	}
	sum, err := fileSHA256(paths.Live)
	if err != nil {
		return true, codedError{codeSelfBinaryInsecure, err}
	}
	switch sum {
	case p.ToSHA256:
		// The new binary is live; this process started before the swap (the
		// other instance's run, or a long one). The new binary commits when
		// it completes a run.
		s.State, s.AvailableVersion = protocol.UpdateStateVerifying, p.ToVersion
		u.log.Info("the updater's new binary is installed and waits to complete a run", "version", p.ToVersion)
		return true, nil
	case p.FromSHA256:
		u.log.Warn("the previous updater binary is live again; forgetting the self-update", "version", p.ToVersion)
	default:
		u.log.Warn("the updater binary was replaced by hand; forgetting the self-update", "version", p.ToVersion)
	}
	return false, removeSelfPending(o.StateDir)
}

// selfNotProven is settleSelf for a run of the new binary whose feed check
// failed (or that made none): no commit, and the start refunded when the
// feed check failed and the guard left this start refundable.
func (u *updater) selfNotProven(s *SelfStatus, p selfPending) error {
	o := u.self
	if u.feed == nil {
		// No feed check (another run swapped meanwhile): the start counts.
		s.State, s.AvailableVersion = protocol.UpdateStateVerifying, p.ToVersion
		return nil
	}
	code := codeOr(u.feed.err, codeInvalidManifest)
	s.State, s.LastError, s.AvailableVersion = protocol.UpdateStateVerifying, code, p.ToVersion
	if !p.takeRefund(o.InvocationID) {
		u.log.Warn("the updater's new binary did not pass a feed check this run, so it is not committed; this start counts toward putting the previous one back",
			"version", p.ToVersion, "code", code, "starts", p.Starts, "of", maxSelfStarts)
		return nil
	}
	if err := saveSelfPending(o.StateDir, p); err != nil {
		return codedError{codeSelfStateDir, err}
	}
	u.log.Warn("the feed check failed, so the updater's new binary is not committed; this start does not count",
		"version", p.ToVersion, "code", code, "starts", p.Starts, "of", maxSelfStarts)
	return nil
}

// selfPendingExists reports whether self-pending.json may exist in dir,
// which may be unusable: only a missing file is no.
func selfPendingExists(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, selfPendingName))
	return !errors.Is(err, fs.ErrNotExist)
}

// checkSelfBinary checks the installed binary before it is replaced: a
// regular file (never a symlink) that only root (the process's user) can
// change, in directories only it can change, mode 0755 and group root.
// Its own directory must not be writable by group or others even when it
// is sticky (as /tmp): the swap's .new, .tmp and .prev live there, and in
// a sticky directory another user could plant one of those names first.
func checkSelfBinary(path string) error {
	fi, err := binswap.CheckRegular(path)
	if err != nil {
		return err
	}
	if err := updatestate.CheckFileTree(path); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	dir := filepath.Dir(path)
	di, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if perm := di.Mode().Perm(); perm&0o022 != 0 {
		return fmt.Errorf("%s has mode %04o, which lets other users add files next to the binary", dir, perm)
	}
	if perm := fi.Mode().Perm(); perm != 0o755 {
		return fmt.Errorf("%s has mode %04o, want 0755", path, perm)
	}
	return checkRootGroup(fi)
}

// selfInstall installs tool (release d.Target) over the binary. One install
// runs at a time on the host (install.lock, tried once). The download and
// staging run under the run's shared host lock; only the self-check and the
// swap hold it exclusively, so no other instance runs while the binary
// changes, and none waits for a download.
func (u *updater) selfInstall(ctx context.Context, s *SelfStatus, man update.Manifest, tool update.Artifact, d update.Decision) {
	o := u.self
	if u.host == nil {
		u.selfFail(s, codeSelfLockFailed, errors.New("this run does not hold the host lock"), "not updating the updater")
		return
	}
	inst, err := openLockFile(o.StateDir, selfInstallLockName)
	if err != nil {
		u.selfFail(s, codeSelfLockFailed, err, "cannot open the install lock; not updating the updater")
		return
	}
	defer inst.close()
	if busy, err := inst.exclusive(); err != nil {
		if busy {
			s.State, s.LastError = protocol.UpdateStateDeferred, codeSelfBusy
			u.log.Info("another updater instance is updating the updater; this run does not", "version", d.Target)
			return
		}
		u.selfFail(s, codeSelfLockFailed, err, "cannot take the install lock; not updating the updater")
		return
	}
	err = u.selfSwap(ctx, s, man, tool, d)
	if err != nil {
		code := codeOr(err, codeSelfLockFailed)
		switch {
		case code == codeSelfBusy:
			s.State, s.LastError = protocol.UpdateStateDeferred, code
			u.log.Info("another updater instance is running or changed the binary; the updater updates itself at a later run", "version", d.Target, "reason", err)
		case s.RolledBackFrom != "":
			// The staged binary failed its self-check and is blamed: like a
			// service release that was rolled back, never tried again.
			u.selfFail(s, code, err, "the new updater binary failed its self-check; it keeps its binary and never tries that version again")
			s.State = protocol.UpdateStateRolledBack
		default:
			u.selfFail(s, code, err, "the updater did not update itself; it keeps its binary")
		}
	}
}

// selfSwap installs the new binary. Under the run's shared host lock it
// checks that the host's configs load, downloads and stages the binary and
// writes the run's verified feed envelope for it. Then, holding the host
// lock exclusively and self.lock, it makes sure no other run swapped the
// binary meanwhile, runs the staged binary's self-check and swaps it in.
// On every error the live binary is the old one.
func (u *updater) selfSwap(ctx context.Context, s *SelfStatus, man update.Manifest, tool update.Artifact, d update.Decision) error {
	o := u.self
	paths := binswap.For(o.Binary)
	staging := filepath.Join(o.StateDir, selfStagingName)
	selfLock := filepath.Join(o.StateDir, selfLockName)
	noPending := func() error {
		if p, err := loadSelfPending(o.StateDir); err != nil || p != nil {
			return codedError{codeSelfBusy, errors.New("another run swapped the binary meanwhile")}
		}
		return nil
	}
	if err := updatestate.WithLock(selfLock, selfLockWait, noPending); err != nil {
		return err
	}
	if u.feed == nil || u.feed.env == nil {
		return codedError{codeSelfDownloadFailed, errors.New("this run has no verified feed envelope")}
	}
	// The old binary loads what the new one must (SelfCheck), so a config
	// it cannot load either is not the new binary's fault.
	if err := checkHostConfigs(o.ConfigDir, o.ConfigPath); err != nil {
		return codedError{codeSelfConfigInvalid, err}
	}
	sweepStaging(staging)
	for _, f := range []string{paths.Staged, paths.Tmp} {
		if err := binswap.RemoveIfExists(f); err != nil {
			return codedError{codeSelfSwapFailed, err}
		}
	}
	from, err := fileSHA256(paths.Live)
	if err != nil {
		return codedError{codeSelfSwapFailed, err}
	}
	u.log.Info("updating the updater", "version", d.Target, "from", o.Version, "url", tool.URL)
	client, err := u.feedClient()
	if err != nil {
		return codedError{codeSelfDownloadFailed, err}
	}
	dl, err := client.Download(ctx, tool, staging)
	if err != nil {
		code := codeSelfDownloadFailed
		switch {
		case errors.Is(err, update.ErrHashMismatch):
			code = codeSelfHashMismatch
		case errors.Is(err, update.ErrSizeMismatch), errors.Is(err, update.ErrTooLarge):
			code = codeSelfSizeMismatch
		}
		return codedError{code, err}
	}
	defer os.Remove(dl)
	defer binswap.RemoveIfExists(paths.Staged) // gone after a successful swap
	if err := stageBinary(dl, paths, tool); err != nil {
		return codedError{codeOr(err, codeSelfSwapFailed), err}
	}
	envelope := filepath.Join(staging, selfEnvelopeName)
	if err := atomicfile.Write(envelope, u.feed.env, 0o600); err != nil {
		return codedError{codeSelfSwapFailed, err}
	}
	defer os.Remove(envelope)
	if err := ctx.Err(); err != nil {
		return codedError{codeSelfDownloadFailed, fmt.Errorf("stopped: %w", err)}
	}
	if busy, err := u.host.exclusive(); err != nil {
		if busy {
			return codedError{codeSelfBusy, errors.New("another updater instance is running")}
		}
		return codedError{codeSelfLockFailed, err}
	}
	return updatestate.WithLock(selfLock, selfLockWait, func() error {
		// Another instance may have installed, or a guard restored, while
		// this run downloaded.
		if err := noPending(); err != nil {
			return err
		}
		if sum, err := fileSHA256(paths.Live); err != nil || sum != from {
			return codedError{codeSelfBusy, errors.New("the installed binary changed while this run downloaded")}
		}
		return u.selfCheckAndSwap(ctx, s, man, tool, d, from, envelope)
	})
}

// selfCheckAndSwap is the end of selfSwap, under both locks.
func (u *updater) selfCheckAndSwap(ctx context.Context, s *SelfStatus, man update.Manifest, tool update.Artifact, d update.Decision, from, envelope string) error {
	o := u.self
	paths := binswap.For(o.Binary)
	if err := u.selfCheck(ctx, paths.Staged, d.Target, u.selfCheckArgs(envelope)); err != nil {
		code := codeOr(err, codeSelfCheckFailed)
		if ctx.Err() != nil {
			return codedError{codeSelfDownloadFailed, fmt.Errorf("stopped: %w", ctx.Err())}
		}
		st, lerr := loadSelfState(o.StateDir)
		if lerr == nil {
			st.blame(d.Target, o.Version, reasonSelfCheck, u.now())
			lerr = saveSelfState(o.StateDir, st)
		}
		if lerr != nil {
			u.log.Error("could not record the failed updater version; it may be tried again", "version", d.Target, "error", lerr)
		}
		s.RolledBackFrom = d.Target
		return codedError{code, err}
	}
	if err := ctx.Err(); err != nil {
		return codedError{codeSelfDownloadFailed, fmt.Errorf("stopped before the swap: %w", err)}
	}
	p := selfPending{
		SchemaVersion: selfSchemaVersion,
		FromVersion:   o.Version, ToVersion: d.Target,
		FromSHA256: from, ToSHA256: tool.SHA256,
		StartedAt: u.now().UTC(),
	}
	wrote := false
	err := binswap.Swap(paths, func() error {
		wrote = true
		return saveSelfPending(o.StateDir, p)
	})
	if err != nil {
		if wrote {
			if rerr := removeSelfPending(o.StateDir); rerr != nil {
				u.log.Warn("could not remove self-pending.json; the next run settles it", "error", rerr)
			}
		}
		return codedError{codeSelfSwapFailed, err}
	}
	s.State, s.AvailableVersion = protocol.UpdateStateVerifying, d.Target
	u.log.Info("the updater's new binary is installed; the next run commits it once it completes a feed check",
		"version", d.Target, "previous", paths.Prev, "manifest_serial", man.Serial)
	return nil
}

// stageBinary copies the verified download dl to paths.Staged next to the
// live binary, checking size and SHA-256 again on the way, and gives it
// the live binary's mode and owner, synced before anything runs it.
func stageBinary(dl string, paths binswap.Paths, tool update.Artifact) error {
	live, err := binswap.CheckRegular(paths.Live)
	if err != nil {
		return err
	}
	in, err := os.Open(dl)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(paths.Staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
	if err != nil {
		return err
	}
	h := newSHA256()
	n, err := io.Copy(io.MultiWriter(out, h), io.LimitReader(in, tool.Size+1))
	if err == nil && n != tool.Size {
		err = codedError{codeSelfSizeMismatch, fmt.Errorf("staged %d bytes, want %d", n, tool.Size)}
	}
	if err == nil && h.hex() != tool.SHA256 {
		err = codedError{codeSelfHashMismatch, errors.New("the staged binary's SHA-256 differs from the manifest's")}
	}
	if err == nil {
		err = chownLike(out, live)
	}
	if err == nil && runtime.GOOS != "windows" {
		err = out.Chmod(live.Mode().Perm())
	}
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

// selfCheckArgs is the staged binary's fixed self-check command line
// (SelfCheck): this instance's config, and the feed envelope this run
// verified, in the root-only staging directory.
func (u *updater) selfCheckArgs(envelope string) []string {
	return []string{"-self-check", "-config", u.self.ConfigPath, "-envelope", envelope}
}

// selfCheck runs the staged binary's self-check: it must exit 0 within
// selfCheckTimeout and print exactly SelfCheckLine(version).
func (u *updater) selfCheck(ctx context.Context, path, version string, args []string) error {
	run := u.self.RunCheck
	if run == nil {
		run = u.execSelfCheck
	}
	cctx, cancel := context.WithTimeout(ctx, selfCheckTimeout)
	defer cancel()
	out, err := run(cctx, path, args)
	switch {
	case cctx.Err() != nil && ctx.Err() == nil:
		return codedError{codeSelfCheckTimeout, fmt.Errorf("the self-check did not finish within %s", selfCheckTimeout)}
	case err != nil:
		return codedError{codeSelfCheckFailed, fmt.Errorf("the self-check failed: %w", err)}
	case string(out) != SelfCheckLine(version):
		return codedError{codeSelfCheckFailed, fmt.Errorf("the self-check printed %q, want %q", truncate(out, 200), SelfCheckLine(version))}
	}
	return nil
}

func (u *updater) execSelfCheck(ctx context.Context, path string, args []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	var stdout, stderr cappedBuffer
	stdout.max, stderr.max = maxSelfCheckOutput, maxSelfCheckOutput
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	if err != nil {
		u.log.Error("the staged updater binary failed its self-check", "error", err, "stderr", truncate(stderr.Bytes(), 1000))
	}
	return stdout.Bytes(), err
}

// cappedBuffer keeps the first max bytes written to it.
type cappedBuffer struct {
	bytes.Buffer
	max int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.Len(); room > 0 {
		b.Buffer.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func truncate(b []byte, n int) string {
	if len(b) > n {
		return string(b[:n]) + "..."
	}
	return string(b)
}

// sweepStaging removes what an earlier run left in the staging directory.
func sweepStaging(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Type().IsRegular() {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// selfFail sets the self status to error with code and logs err.
func (u *updater) selfFail(s *SelfStatus, code string, err error, msg string) {
	s.State, s.LastError = protocol.UpdateStateError, code
	u.log.Error(msg, "code", code, "error", err)
}
