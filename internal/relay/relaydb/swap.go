package relaydb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/zeroaggro/zeroaggro/internal/atomicfile"
	"github.com/zeroaggro/zeroaggro/internal/updatestate"
)

// swapJournal is the content of <db>.swap: the swap that is under way.
type swapJournal struct {
	Failed   Name `json:"failed"`
	Snapshot Name `json:"snapshot"`
}

// maxJournal bounds the journal file.
const maxJournal = 4 << 10

// Swap puts the snapshot snap (pre_) back as the live database and keeps
// the live one as failed (failed_ or unverified_), with its -wal. The relay
// must be stopped. It checks everything first (both files there, no other
// process has the live one open, failed not there, no side file of snap,
// snap passes quick_check), then writes the
// journal (the commit point: from then on the swap counts as done) and
// renames, in an order a crash can be resumed from (Recover):
//
//  1. remove <db>-shm (SQLite rebuilds it from the -wal);
//  2. rename <db>-wal to <failed>-wal;
//  3. rename <db> to <failed>;
//  4. rename <snap> to <db>, refusing if any <db>-wal, -shm or -journal
//     exists by then;
//  5. remove the journal.
//
// Mode and owner move with the files.
func (d DB) Swap(ctx context.Context, failed, snap Name) error {
	switch {
	case failed.Kind() != KindFailed && failed.Kind() != KindUnverified:
		return fmt.Errorf("%w: %s is not a failed_ or unverified_ name", ErrUsage, failed)
	case snap.Kind() != KindPre:
		return fmt.Errorf("%w: %s is not a snapshot name (pre_)", ErrUsage, snap)
	}
	if err := d.checkNoJournal(); err != nil {
		return err
	}
	if _, err := d.checkLive(); err != nil {
		return err
	}
	// Not opened through SQLite: the last connection to close would
	// checkpoint the failed database's log into it and remove it.
	if err := checkNotOpen(d.Path); err != nil {
		return err
	}
	fi, err := os.Lstat(d.File(snap))
	switch {
	case err != nil:
		return fmt.Errorf("the snapshot: %w", err)
	case !fi.Mode().IsRegular():
		return fmt.Errorf("the snapshot %s is not a regular file", d.File(snap))
	}
	if err := refuseExisting(append([]string{d.File(failed)}, sidePaths(d.File(failed))...)...); err != nil {
		return err
	}
	if p, err := anyExists(sidePaths(d.File(snap))...); err != nil || p != "" {
		return fmt.Errorf("the snapshot has a side file %s (was it opened?); not swapping it in (%v)", p, err)
	}
	if p, err := anyExists(d.Path + "-journal"); err != nil || p != "" {
		return fmt.Errorf("the live database has a rollback journal %s; not swapping (%v)", p, err)
	}
	if err := checkFile(ctx, d.File(snap), false); err != nil {
		return fmt.Errorf("the snapshot: %w", err)
	}
	data, err := json.Marshal(swapJournal{Failed: failed, Snapshot: snap})
	if err != nil {
		return err
	}
	if err := atomicfile.Write(d.journal(), data, 0o600); err != nil {
		return err
	}
	if err := syncDir(d.dir()); err != nil {
		return err
	}
	return d.rollForward(swapJournal{Failed: failed, Snapshot: snap})
}

// Recover finishes a swap a crash cut off, if its journal exists: the
// relay must be stopped. It reports whether there was one. Which renames
// are left is decided by which files exist; a state no step of Swap leaves
// behind (another file created meanwhile, a relay started on it) is an
// error, and nothing is renamed.
func (d DB) Recover() (bool, error) {
	var j swapJournal
	ok, err := updatestate.ReadJSON(d.journal(), maxJournal, &j)
	switch {
	case err != nil:
		return false, fmt.Errorf("the swap journal: %w", err)
	case !ok:
		return false, nil
	}
	if f, err := ParseName(string(j.Failed)); err != nil || (f.Kind() != KindFailed && f.Kind() != KindUnverified) {
		return false, fmt.Errorf("the swap journal names %q as the failed database", j.Failed)
	}
	if s, err := ParseName(string(j.Snapshot)); err != nil || s.Kind() != KindPre {
		return false, fmt.Errorf("the swap journal names %q as the snapshot", j.Snapshot)
	}
	return true, d.rollForward(j)
}

// rollForward does what is left of the swap j (see Swap).
func (d DB) rollForward(j swapJournal) error {
	live, failed, snap := d.Path, d.File(j.Failed), d.File(j.Snapshot)
	st, err := states(live, failed, snap)
	if err != nil {
		return err
	}
	// Recover runs without Swap's checks, and a process that ignores the
	// journal (an older relay, an operator's sqlite3) may have opened the
	// live file since: renaming files under it would leave it writing to
	// the wrong one.
	if st[0] {
		if err := checkNotOpen(live); err != nil {
			return err
		}
	}
	if st == [3]bool{true, false, true} { // live, snap; failed not yet
		if err := removeIfExists(live + "-shm"); err != nil {
			return err
		}
		if ok, err := exists(live + "-wal"); err != nil {
			return err
		} else if ok {
			if err := refuseExisting(failed + "-wal"); err != nil {
				// Both: a relay wrote a new log after step 2; whose is which
				// is not for the updater to guess.
				return fmt.Errorf("both %s-wal and %s-wal exist: %w", live, failed, err)
			}
			if err := os.Rename(live+"-wal", failed+"-wal"); err != nil {
				return err
			}
		}
		if err := refuseExisting(failed + "-shm"); err != nil {
			return err
		}
		if err := os.Rename(live, failed); err != nil {
			return err
		}
		if err := syncDir(d.dir()); err != nil {
			return err
		}
		st = [3]bool{false, true, true}
	}
	if st == [3]bool{false, true, true} { // failed and snap; no live
		if err := refuseExisting(sidePaths(live)...); err != nil {
			return fmt.Errorf("not putting the snapshot in place: %w", err)
		}
		if err := os.Rename(snap, live); err != nil {
			return err
		}
		if err := syncDir(d.dir()); err != nil {
			return err
		}
		st = [3]bool{true, true, false}
	}
	if st != [3]bool{true, true, false} { // live and failed; snap gone
		return fmt.Errorf("the swap of %s and %s left an unexpected state: %s exists: %v, %s exists: %v, %s exists: %v; finish it by hand (docs/relay-operations.md)",
			j.Snapshot, j.Failed, live, st[0], failed, st[1], snap, st[2])
	}
	if err := updatestate.Remove(d.journal()); err != nil {
		return err
	}
	return syncDir(d.dir())
}

// states reports whether live, failed and snap exist.
func states(live, failed, snap string) ([3]bool, error) {
	var st [3]bool
	for i, p := range []string{live, failed, snap} {
		ok, err := exists(p)
		if err != nil {
			return st, err
		}
		st[i] = ok
	}
	return st, nil
}

func removeIfExists(p string) error {
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
