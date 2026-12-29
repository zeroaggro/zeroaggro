package relaydb

import (
	"context"
	"fmt"
	"os"
)

// Snapshot writes snap (a pre_ name) as a complete, checked copy of the
// live database, with the live file's mode and owner. The relay must be
// stopped: the snapshot takes SQLite's exclusive lock on the live database
// (openExclusive), which fails while any other connection has it open,
// even an idle one, and holds it until the copy is done, so nothing writes
// meanwhile and the copy misses no write. The log is checkpointed into
// the file first. The copy is written to <snap>.partial,
// checked (integrity_check), fsynced and then linked to its name, so snap
// either appears complete or not at all; an earlier partial file (a killed
// snapshot) is removed first.
func (d DB) Snapshot(ctx context.Context, snap Name) error {
	if snap.Kind() != KindPre {
		return fmt.Errorf("%w: %s is not a snapshot name (pre_)", ErrUsage, snap)
	}
	if err := d.checkNoJournal(); err != nil {
		return err
	}
	live, err := d.checkLive()
	if err != nil {
		return err
	}
	target, partial := d.File(snap), d.partial(snap)
	if err := refuseExisting(append([]string{target}, sidePaths(target)...)...); err != nil {
		return err
	}
	removeWithSides(partial)
	if ok, err := exists(partial); err != nil || ok {
		return fmt.Errorf("cannot remove the earlier partial snapshot %s: %v", partial, err)
	}

	src, release, err := openExclusive(ctx, d.Path)
	if err != nil {
		return err
	}
	defer release()
	var busy, logFrames, done int
	if err := src.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &done); err != nil {
		return fmt.Errorf("checkpoint the live database: %w", err)
	}
	if busy != 0 {
		return fmt.Errorf("the live database is in use (checkpoint busy): stop the relay first")
	}
	if err := vacuumInto(ctx, src, partial); err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			removeWithSides(partial)
		}
	}()
	if err := os.Chmod(partial, live.Mode().Perm()); err != nil {
		return err
	}
	if err := copyOwner(partial, live); err != nil {
		return err
	}
	if err := fsyncFile(partial); err != nil {
		return err
	}
	// A link never replaces an existing file: snap appears only if it
	// still does not exist.
	if err := os.Link(partial, target); err != nil {
		return fmt.Errorf("publish the snapshot: %w", err)
	}
	ok = true
	removeWithSides(partial)
	return syncDir(d.dir())
}
