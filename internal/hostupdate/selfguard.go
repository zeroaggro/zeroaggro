package hostupdate

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/binswap"
	"github.com/zeroaggro/zeroaggro/internal/updatestate"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// GuardOptions configures SelfGuard.
type GuardOptions struct {
	// Executable is the guard's own binary: <Binary>.prev, the previous
	// version kept by the last swap (the units run it as ExecStartPre).
	Executable string
	// Binary is the installed updater (DefaultSelfBinary); StateDir the
	// self state directory (DefaultSelfStateDir).
	Binary, StateDir string
	// InvocationID is the unit start's systemd INVOCATION_ID, recorded
	// with a counted start (selfPending.Refundable); "" records none.
	InvocationID string
	// Logger receives the log; nil discards it.
	Logger *slog.Logger
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// GuardResult is what SelfGuard did.
type GuardResult string

const (
	GuardNothing  GuardResult = "nothing"  // no self-update to watch
	GuardCounted  GuardResult = "counted"  // a start of the new binary was counted
	GuardBusy     GuardResult = "busy"     // a run is in progress; not counted
	GuardDropped  GuardResult = "dropped"  // the record did not match the binary; forgotten
	GuardRestored GuardResult = "restored" // the previous binary was put back
	GuardFailed   GuardResult = "failed"   // see the error
)

// SelfGuard is the start guard of the updater's own update (ADR 0010, "The
// updater updates itself"). The units run it before every start, from the
// previous binary (ExecStartPre=-<binary>.prev -self-guard): the known-good
// old code decides whether the new one gets another start, so a new binary
// that cannot even start cannot block its own rollback.
//
// With a self-update pending, it counts the start. Inside the refund window
// (selfPending.openRefund: maxSelfRefundAge after the swap, by a clamped
// clock) it also records the unit start's INVOCATION_ID as refundable, so
// that start's run can refund it when its feed check failed: the guard, not
// the new binary, bounds the refunds. When the new binary has had maxSelfStarts starts without
// completing a run with a good feed check (which commits it), the guard
// blames its version for good (reason start_failed, best effort: an
// unreadable self.json does not stop the restore) and puts the previous
// binary back (binswap.Restore: a hard link of .prev renamed over the live
// path, so .prev stays), so this very start runs the previous one.
//
// It counts only while no run holds the host lock (another instance's run
// in progress may still commit the new binary), and it forgets a record
// that does not match the live binary: a swap that never happened, or a
// binary replaced by hand. It never fails the unit's start: the caller logs
// the error and exits 0. Once it could check the state directory it
// records what it did in self-guard.json, which the next run reports
// (SelfStatus.GuardError).
func SelfGuard(o GuardOptions) (GuardResult, error) {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	pathErr := guardPath(o)
	if _, err := os.Lstat(o.StateDir); errors.Is(err, os.ErrNotExist) {
		if pathErr != nil {
			return GuardFailed, pathErr
		}
		return GuardNothing, nil
	}
	if err := updatestate.CheckDirTree(o.StateDir); err != nil {
		return GuardFailed, err
	}
	res, err := GuardFailed, pathErr
	if err == nil {
		res, err = selfGuard(o)
	}
	if err != nil {
		res = GuardFailed
	}
	rec := guardRecord{SchemaVersion: selfSchemaVersion, At: o.Now().UTC(), Result: res}
	if err != nil {
		rec.Error = guardCode(err)
	}
	if werr := updatestate.WriteJSON(filepath.Join(o.StateDir, selfGuardName), rec); werr != nil {
		o.Logger.Error("could not record the start guard's result", "error", werr)
	}
	return res, err
}

// guardPath refuses a guard that does not run from <Binary>.prev.
func guardPath(o GuardOptions) error {
	live, err := binswap.LiveFromPrev(o.Executable)
	if err != nil {
		return err
	}
	if filepath.Clean(live) != filepath.Clean(o.Binary) {
		return fmt.Errorf("the guard runs from %s, not from %s.prev", o.Executable, o.Binary)
	}
	return nil
}

func selfGuard(o GuardOptions) (GuardResult, error) {
	h, err := openHostLock(o.StateDir)
	if err != nil {
		return GuardFailed, err
	}
	defer h.close()
	if busy, err := h.exclusive(); err != nil {
		if busy {
			o.Logger.Info("an updater run is in progress; not counting this start")
			return GuardBusy, nil
		}
		return GuardFailed, err
	}
	res := GuardNothing
	err = updatestate.WithLock(filepath.Join(o.StateDir, selfLockName), selfLockWait, func() error {
		p, err := loadSelfPending(o.StateDir)
		if err != nil || p == nil {
			return err
		}
		paths := binswap.For(o.Binary)
		if binswap.SameFile(paths.Live, paths.Prev) {
			res = GuardDropped
			o.Logger.Warn("the self-update never swapped the binary; forgetting it", "version", p.ToVersion)
			return removeSelfPending(o.StateDir)
		}
		sum, err := fileSHA256(paths.Live)
		if err != nil {
			return err
		}
		if sum != p.ToSHA256 {
			res = GuardDropped
			o.Logger.Warn("the live updater binary is not the self-update's; forgetting it", "version", p.ToVersion)
			return removeSelfPending(o.StateDir)
		}
		p.Starts++
		if p.Starts <= maxSelfStarts {
			res = GuardCounted
			refundable := p.openRefund(o.Now())
			if refundable && validInvocationID(o.InvocationID) && !slices.Contains(p.Refundable, o.InvocationID) {
				p.Refundable = append(p.Refundable, o.InvocationID)
			}
			o.Logger.Info("starting the updater's new binary", "version", p.ToVersion, "start", p.Starts, "of", maxSelfStarts, "refundable", refundable)
			return saveSelfPending(o.StateDir, *p)
		}
		// Blame best effort; put the previous binary back in any case.
		st, err := loadSelfState(o.StateDir)
		if err == nil {
			st.blame(p.ToVersion, p.FromVersion, reasonStartFailed, o.Now())
			err = saveSelfState(o.StateDir, st)
		}
		if err != nil {
			o.Logger.Error("could not record the failed updater version; it may be tried again", "version", p.ToVersion, "error", err)
		}
		if err := binswap.Restore(paths); err != nil {
			return codedError{codeSelfRestoreFailed, fmt.Errorf("put the previous updater binary back: %w", err)}
		}
		res = GuardRestored
		o.Logger.Warn("the updater's new binary did not complete a run; the previous one is back, and the new version is never tried again",
			"failed", p.ToVersion, "running", p.FromVersion, "starts", p.Starts-1)
		return removeSelfPending(o.StateDir)
	})
	if err != nil {
		return GuardFailed, err
	}
	return res, nil
}

// guardCode is the status code of a guard failure (guardRecord.Error).
func guardCode(err error) string {
	var corrupt *corruptError
	switch {
	case codeOr(err, "") != "":
		return codeOr(err, "")
	case errors.As(err, &corrupt):
		return codeSelfStateCorrupt
	case errors.Is(err, updatestate.ErrLocked):
		return codeSelfLockFailed
	}
	if code := selfDirCode(err); code == codeSelfStateDirInsecure {
		return code
	}
	return codeSelfGuardFailed
}

// HostConfigs lists the updater configs of the host, which every instance
// runs the one binary with: primary first, then updater.yaml and
// updater-*.yaml in dir (the shipped units' configs, DefaultConfigDir),
// each once. An empty dir adds none.
func HostConfigs(dir, primary string) ([]string, error) {
	paths := []string{filepath.Clean(primary)}
	if dir == "" {
		return paths, nil
	}
	for _, pattern := range []string{"updater.yaml", "updater-*.yaml"} {
		found, err := filepath.Glob(filepath.Join(dir, pattern))
		if err != nil {
			return nil, err
		}
		slices.Sort(found)
		for _, p := range found {
			if p = filepath.Clean(p); !slices.Contains(paths, p) {
				paths = append(paths, p)
			}
		}
	}
	return paths, nil
}

// hostInstance is one updater instance of the host: its config and the
// update state the config's state_dir holds.
type hostInstance struct {
	cfg Config
	st  stateFile
}

// loadHostInstances loads every config of HostConfigs(dir, primary) and
// its state file, as a run of each instance would; the first is primary's.
func loadHostInstances(dir, primary string) ([]hostInstance, error) {
	paths, err := HostConfigs(dir, primary)
	if err != nil {
		return nil, err
	}
	var out []hostInstance
	for _, p := range paths {
		cfg, err := LoadConfig(p)
		if err != nil {
			return nil, err
		}
		st, err := loadState(cfg.StateDir, cfg.Component)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		out = append(out, hostInstance{cfg, st})
	}
	return out, nil
}

// checkHostConfigs is what the running binary checks before it stages a
// new one: the host's configs and state files that SelfCheck loads.
func checkHostConfigs(dir, primary string) error {
	_, err := loadHostInstances(dir, primary)
	return err
}

// maxSelfEnvelope caps the envelope file of a self-check: the feed's own
// limit (update.Verify refuses more).
const maxSelfEnvelope = 256 << 10

// SelfCheckOptions configures SelfCheck.
type SelfCheckOptions struct {
	// ConfigPath is the installing instance's config (-config); ConfigDir
	// holds the host's other configs (DefaultConfigDir, HostConfigs).
	ConfigPath, ConfigDir string
	// Envelope is the feed envelope the installing run verified (-envelope).
	Envelope string
	// StateDir is the self state directory (DefaultSelfStateDir).
	StateDir string
	// Keys are this binary's trusted release keys (update.TrustedKeys()).
	Keys []update.PublicKey
	// Version is this binary's version (buildinfo.Version).
	Version string
	// Executable is this binary's file, whose SHA-256 must be the
	// release's; "" skips that.
	Executable string
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// SelfCheck is "zeroaggro-updater -self-check -config <config> -envelope
// <file>": what a staged binary must pass before it is swapped in (the
// command line is fixed: every older updater runs its successor with it).
// It proves the binary can do the job on this host:
//
//   - it loads every updater config of the host (HostConfigs) and each
//     one's state file, as their runs would;
//   - with its own compiled-in keys it verifies the envelope the installing
//     run fetched and verified (a root-only file in the self state
//     directory) against that instance's channel and saved feed state;
//   - the verified release is its own version, with an updater for this
//     platform whose SHA-256 is its own;
//   - it reads the self state (read-only).
//
// So a binary that cannot work with this host's configs, state or feed is
// refused before it replaces the one that can. The caller prints
// SelfCheckLine.
func SelfCheck(o SelfCheckOptions) error {
	if o.Now == nil {
		o.Now = time.Now
	}
	if len(o.Keys) == 0 {
		return errors.New("this build trusts no release signing key")
	}
	inst, err := loadHostInstances(o.ConfigDir, o.ConfigPath)
	if err != nil {
		return err
	}
	env, err := readSelfEnvelope(o.Envelope)
	if err != nil {
		return err
	}
	cfg, st := inst[0].cfg, inst[0].st
	man, _, err := update.Verify(env, cfg.Channel, o.Keys, st.Channels[cfg.Channel], o.Now())
	if err != nil {
		return fmt.Errorf("the run's feed envelope: %w", err)
	}
	if man.Version != o.Version {
		return fmt.Errorf("the verified release is %s, but this binary is %s", man.Version, o.Version)
	}
	tool, ok := man.Tool(update.ComponentUpdater, runtime.GOOS, runtime.GOARCH)
	if !ok {
		return fmt.Errorf("release %s has no updater for %s/%s", man.Version, runtime.GOOS, runtime.GOARCH)
	}
	if o.Executable != "" {
		sum, err := fileSHA256(o.Executable)
		if err != nil {
			return err
		}
		if sum != tool.SHA256 {
			return fmt.Errorf("this binary's SHA-256 is not release %s's updater", man.Version)
		}
	}
	if _, err := os.Lstat(o.StateDir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err := updatestate.CheckDirTree(o.StateDir); err != nil {
		return err
	}
	if _, err := loadSelfState(o.StateDir); err != nil {
		return err
	}
	_, err = loadSelfPending(o.StateDir)
	return err
}

// readSelfEnvelope reads the self-check's envelope file: a regular file
// only this user (root) can read or change, in directories only it can
// change.
func readSelfEnvelope(path string) ([]byte, error) {
	if path == "" {
		return nil, errors.New("no feed envelope (-envelope)")
	}
	if err := updatestate.CheckFileTree(path); err != nil {
		return nil, err
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if perm := fi.Mode().Perm(); perm&0o077 != 0 {
			return nil, fmt.Errorf("%s has mode %04o, want 0600", path, perm)
		}
	}
	env, ok, err := updatestate.ReadFile(path, maxSelfEnvelope)
	if err == nil && !ok {
		err = fmt.Errorf("%s: %w", path, os.ErrNotExist)
	}
	return env, err
}
