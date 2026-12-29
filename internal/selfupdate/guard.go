package selfupdate

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/binswap"
)

// GuardOptions configures RunGuard.
type GuardOptions struct {
	// StateDir is the updater's state directory: the configured
	// update.state_dir, or the program's default.
	StateDir string
	// Executable is the guard's own binary: <live>.prev (Executable()).
	Executable string
	// Logger receives the guard's log; nil discards it.
	Logger *slog.Logger
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// RunGuard is the Linux "-update-guard" (systemd ExecStartPre= run from the
// previous binary, <live>.prev): the known-good old code decides whether a
// new version that keeps crashing before its own Preflight gets another
// start. Under the state lock: without pending.json it does nothing. It
// counts every start it lets through (pending.json guard_starts), so a new
// version that dies before its own Preflight counts its starts is still
// caught. When the new version has used up its starts (its own attempts or
// the guard's count reach maxStartAttempts) or its deadline passed, the
// guard restores the previous binary, remembers the version as failed and
// removes pending.json. The caller exits 0 in every case, so a guard
// problem never keeps the program from starting; an error is for the log.
//
// systemd's start limit must allow maxStartAttempts+1 starts within the
// unit's StartLimitIntervalSec, or it stops restarting before the guard's
// last run (the unit file in slice 3 sets RestartSec and the limits).
func RunGuard(o GuardOptions) error {
	log := o.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	now := o.Now
	if now == nil {
		now = time.Now
	}
	live, err := binswap.LiveFromPrev(o.Executable)
	if err != nil {
		return err
	}
	dir := o.StateDir
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return nil // never updated
	}
	if err := checkStateDir(dir); err != nil {
		// A pending.json another user could have planted decides nothing.
		return fmt.Errorf("update guard: %w", err)
	}
	return withLock(dir, func() error {
		p, err := loadPending(dir)
		if err != nil || p == nil {
			return err
		}
		paths := binswap.For(live)
		if binswap.SameFile(paths.Live, paths.Prev) {
			// The swap never happened (power loss after pending.json was
			// written) or the binary was already restored: the new
			// version never ran, so it is not blamed.
			log.Warn("update guard: dropping an update that was never swapped in", "version", p.To)
			return removePending(dir)
		}
		t := now()
		p.GuardStarts++
		if p.Attempts < maxStartAttempts && p.GuardStarts <= maxStartAttempts && !t.After(p.Deadline) {
			if err := savePending(dir, *p); err != nil {
				// The deadline (and the new version's own count) still
				// bound the verification.
				log.Error("update guard: could not record the start", "error", err)
			}
			log.Info("update guard: the new version gets another start", "version", p.To,
				"attempts", p.Attempts, "guard_starts", p.GuardStarts)
			return nil
		}
		// Blame first: a crash during the restore must not leave the
		// restored version reinstalling it.
		st, stErr := loadState(dir)
		if stErr != nil {
			log.Error("update guard: not recording the failed version", "error", stErr)
		} else {
			st.addFailed(p.To)
			if err := saveState(dir, st); err != nil {
				log.Error("update guard: could not record the failed version", "error", err)
			}
		}
		if err := binswap.Restore(paths); err != nil {
			return fmt.Errorf("update guard: %w", err)
		}
		log.Warn("update guard: restored the previous version", "failed", p.To, "restored", p.From,
			"attempts", p.Attempts, "guard_starts", p.GuardStarts)
		if stErr == nil {
			st.LastRollback = &rollbackRecord{From: p.To, To: p.From, At: t.UTC(), Reason: reasonGuard}
			if err := saveState(dir, st); err != nil {
				log.Error("update guard: could not record the rollback", "error", err)
			}
		}
		return removePending(dir)
	})
}

// RunSelfTest is the staged binary's "-update-selftest": the previous
// version runs it before the swap, with the program's config already loaded
// by the caller (a config the new version cannot parse fails there). It
// checks read-only that the new version can use the update state: the
// state directory is readable and state.json and pending.json, if present,
// are valid for it. It takes no lock (the old version may hold it) and
// writes nothing. dir is the state directory, as in GuardOptions. A nil
// error means exit 0.
func RunSelfTest(dir string) error {
	fi, err := os.Stat(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return err
	case !fi.IsDir():
		return fmt.Errorf("selfupdate: state dir %s is not a directory", dir)
	}
	if _, err := os.ReadDir(dir); err != nil {
		return err
	}
	if _, err := loadState(dir); err != nil {
		return err
	}
	_, err = loadPending(dir)
	return err
}
