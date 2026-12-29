package hostupdate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// The rollback-unsafe path (ADR 0010, "The rollback-unsafe path";
// docs/host-updater.md, "Rollback-unsafe releases"). A release whose
// migrations the running version cannot run on is installed with the
// service stopped and a snapshot of its database taken first:
//
//  1. checks that change nothing: the host (checkHost), the names, the
//     free disk space (RollbackPoint.Space), that neither the snapshot's nor
//     the failed database's name is taken, and the pull of the new image;
//  2. pending.json (phase stop), stop the service, run the backup hook and
//     take the snapshot: the live database as it was, with nothing writing
//     to it;
//  3. phase snapshotted, then switch and check the health as usual;
//  4. healthy: commit, keep the snapshot until the next rollback-unsafe
//     install proves healthy, and drop the older one recorded in state.json;
//  5. unhealthy: blame the version, phase swap, stop the service, rename
//     the live database to the failed name and the snapshot to the live name
//     (one transaction), phase swapped, then restore the previous digest.
//
// Nothing is ever dropped but the updater's own snapshots: an unused one
// after a step 2 or 3 that did not take effect, and an older one after a
// later install proved healthy. The failed database stays until the
// operator drops it; every run reports it.

// dropTimeout bounds dropping the older snapshots after a healthy install.
const dropTimeout = 2 * time.Minute

// installUnsafe installs a rollback-unsafe release (see above).
func (u *updater) installUnsafe(ctx context.Context, c Container, cur running, version string, target ImageRef) Result {
	before, res, ok := u.checkHost(ctx, cur)
	if !ok {
		return res
	}
	live := u.cfg.Database.Name
	rec := &unsafeRecord{Phase: phaseStop, Database: live, Snapshot: SnapshotName(live, version), Failed: FailedName(live, version)}
	unverified := UnverifiedName(live, version)
	if err := checkNames(rec.Database, rec.Snapshot, rec.Failed, unverified); err != nil {
		return u.fail(codeSnapshotFailed, err, "cannot name the database snapshot; not updating")
	}
	// The running version's image takes the snapshot and swaps it back: the
	// previous version's, whose schema the snapshot holds.
	rp := u.rp.WithImage(DBImage{ID: c.ImageID, User: c.User})
	sp, err := rp.Space(ctx)
	if codeOr(err, "") == codeRollbackPointUnsupported {
		// Nothing changed, and this version cannot snapshot its database:
		// report the release like one without a database section.
		u.status.State, u.status.LastError = protocol.UpdateStateAvailable, codeRollbackPointUnsupported
		u.log.Warn("the running version cannot snapshot its database, so the rollback-unsafe release is not installed; install it by hand",
			"version", version, "running", cur.version, "error", err)
		return Result{Outcome: OutcomeOK}
	}
	if err != nil {
		return u.fail(codeSnapshotFailed, err, "cannot snapshot the database here; not updating")
	}
	if sp.Free < sp.required() {
		return u.fail(codeNoDiskSpace, fmt.Errorf("the snapshot of %s (%d bytes, and a backup of %d bytes before it) needs %d bytes free, %d are", live, sp.Database, sp.Backup, sp.required(), sp.Free),
			"not enough free disk space for the database snapshot; not updating")
	}
	ex, err := rp.Exists(ctx, rec.Snapshot, rec.Failed, unverified)
	if err != nil {
		return u.fail(codeSnapshotFailed, err, "cannot list the databases; not updating")
	}
	if ex[rec.Snapshot] || ex[rec.Failed] || ex[unverified] {
		return u.fail(codeSnapshotExists, fmt.Errorf("database %s exists: %v, %s exists: %v, %s exists: %v",
			rec.Snapshot, ex[rec.Snapshot], rec.Failed, ex[rec.Failed], unverified, ex[unverified]),
			"a database already has the snapshot's or a kept database's name; check and drop it by hand ("+docsFor(u.cfg.Component).section(codeSnapshotExists)+"), not updating")
	}
	u.log.Info("installing rollback-unsafe update", "version", version, "image", target.String(), "from", cur.version,
		"database", live, "snapshot", rec.Snapshot, "database_bytes", sp.Database, "free_bytes", sp.Free)
	// Pulled while the service still runs: the downtime is the backup, the
	// snapshot and the new version's start.
	toID, err := u.rt.Pull(ctx, target)
	if err != nil {
		return u.fail(codeOr(err, codePullFailed), err, "the pull failed; keeping the running version")
	}
	p := u.newPending(c, cur, version, target, toID, before)
	p.Unsafe = rec
	if err := savePending(u.cfg.StateDir, p); err != nil {
		return u.fail(codeStateDir, err, "could not record the pending update; keeping the running version")
	}
	res = u.stopAndInstall(ctx, p, target)
	// The service was stopped for nothing: wait before the next attempt
	// at this version, unless the version is blamed (never tried again) or
	// the run was stopped.
	if res.Outcome == OutcomeFailed && ctx.Err() == nil && u.status.LastError != codeInterrupted &&
		!slices.Contains(u.st.FailedVersions, version) {
		u.setBackoff(version, u.status.LastError)
	}
	return res
}

// stopAndInstall is installUnsafe from the stop on, with pending.json in
// phase stop on disk. From here on every way out starts a version again.
// The backup is the only step a stop still cuts short: the service is down
// meanwhile, and the undo is bounded. Until switchTo, this run never
// switched: every way out before it is undoUnused.
func (u *updater) stopAndInstall(ctx context.Context, p pendingFile, target ImageRef) Result {
	rec := p.Unsafe
	work := context.WithoutCancel(ctx)
	if err := u.rt.Stop(work); err != nil {
		return u.undoUnused(work, p, codeOr(err, codeStopFailed), err)
	}
	if err := u.rt.Backup(ctx); err != nil {
		if ctx.Err() != nil {
			return u.undoUnused(work, p, codeInterrupted, err)
		}
		return u.undoUnused(work, p, codeBackupFailed, err)
	}
	if err := ctx.Err(); err != nil {
		return u.undoUnused(work, p, codeInterrupted, err)
	}
	// Not cut short by a stop: the copy runs inside the database server,
	// which would finish it anyway (snapshotTimeout bounds it).
	if err := u.rp.WithImage(p.fromImage()).Snapshot(work, rec.Snapshot); err != nil {
		return u.undoUnused(work, p, codeSnapshotFailed, err)
	}
	p.Unsafe = &unsafeRecord{Phase: phaseSnapshotted, Database: rec.Database, Snapshot: rec.Snapshot, Failed: rec.Failed}
	if err := savePending(u.cfg.StateDir, p); err != nil {
		// Without the record of a complete snapshot the new version must not
		// start: a crash would then find phase stop and start the previous
		// version on the migrated database.
		return u.undoUnused(work, p, codeStateDir, err)
	}
	if err := ctx.Err(); err != nil {
		return u.undoUnused(work, p, codeInterrupted, err)
	}
	return u.switchTo(ctx, work, p, target)
}

// settleUnsafe settles a rollback-unsafe install by its phase, after the
// checks in settle; ctx no longer cancels. The snapshot is dropped only on
// positive evidence that the new version never ran, never because nothing
// shows it did: a database the new version migrated must not get the
// previous version.
//
//   - stop: the run never switched (phase snapshotted is recorded before
//     the switch, and undoUnused records phase stop again before it drops
//     the snapshot), so the new version never ran: end a copy still
//     running, drop the snapshot if it was made, start the previous
//     version. Unless the new image runs anyway: something else started
//     it, so swap back, unverified;
//   - snapshotted: the new image runs: check its health, commit or roll
//     back (swapping back); the version is blamed: swap back; the stopped
//     previous container is still there (never recreated): the new version
//     never ran, undo as in phase stop; no container, or the previous
//     image in another container: the new version may have run, so swap
//     back without blaming it (unverified); a third image: blame, swap back;
//   - swap: swap back unless that already happened, and restore; the
//     version is blamed (again, if that was lost) unless the swap is
//     unverified;
//   - swapped: restore the previous digest.
//
// An attempt this undoes (the run died with the service stopped) waits a
// day like one that failed (setBackoff), so a crash that repeats does not
// cost an outage every run.
//
// A swap back needs the snapshot: without it the service stays stopped
// (swap_failed), never the previous version on a migrated database.
func (u *updater) settleUnsafe(ctx context.Context, p pendingFile, c Container) Result {
	newRuns := c.ID != "" && c.ImageID == p.ToImageID && p.ToImageID != p.FromImageID
	switch p.Unsafe.Phase {
	case phaseStop:
		if newRuns {
			u.log.Error("the new image runs although the update never switched to it; it may have migrated the database",
				"version", p.ToVersion, "image", c.ImageID)
			return u.swapBackUnverified(ctx, p)
		}
		return u.undoDied(ctx, p)
	case phaseSwap:
		if !p.Unsafe.Unverified && !slices.Contains(u.st.FailedVersions, p.ToVersion) {
			u.blame(p, reasonInterrupted)
		}
		return u.swapBack(ctx, p)
	case phaseSwapped:
		return u.restoreSwapped(ctx, p)
	}
	switch {
	case slices.Contains(u.st.FailedVersions, p.ToVersion):
		return u.swapBack(ctx, p)
	case newRuns:
		return u.verify(ctx, p)
	case c.ID != "" && c.ID == p.FromContainerID && c.ImageID == p.FromImageID:
		// The stopped previous container is still there: Compose never
		// recreated it, so the new version never ran.
		return u.undoDied(ctx, p)
	case c.ID == "" || c.ImageID == p.FromImageID:
		u.log.Error("the service's container is gone or was recreated with the previous image; the new version may have run and migrated the database",
			"version", p.ToVersion, "container", c.ID)
		return u.swapBackUnverified(ctx, p)
	}
	u.log.Error("the service runs neither the previous nor the new image", "image", c.ImageID)
	return u.rollback(ctx, p, reasonInterrupted, codeUnhealthy)
}

// undoDied undoes an attempt whose run died before the new version ran
// (undoUnused), and makes the next attempt at it wait (see settleUnsafe).
func (u *updater) undoDied(ctx context.Context, p pendingFile) Result {
	res := u.undoUnused(ctx, p, "", nil)
	if !slices.Contains(u.st.FailedVersions, p.ToVersion) {
		u.setBackoff(p.ToVersion, backoffRunDied)
	}
	return res
}

// swapBackUnverified swaps back without blaming p's version: nothing shows
// it failed, but nothing shows it never ran either (Unsafe.Unverified). The
// migrated database is kept as UnverifiedName, not FailedName: a standby
// reads a failed name as the primary's blame.
func (u *updater) swapBackUnverified(ctx context.Context, p pendingFile) Result {
	rec := *p.Unsafe
	rec.Unverified = true
	rec.Failed = UnverifiedName(rec.Database, p.ToVersion)
	p.Unsafe = &rec
	return u.swapBack(ctx, p)
}

// restoreSwapped restores the previous digest once the databases are
// swapped back.
func (u *updater) restoreSwapped(ctx context.Context, p pendingFile) Result {
	if !p.Unsafe.Unverified {
		return u.rolledBack(ctx, p, codeRolledBackRestored)
	}
	if err := u.restore(ctx, p); err != nil {
		u.status.RolledBackFrom = p.ToVersion
		return u.fail(codeRollbackFailed, err, "ROLLBACK FAILED: the previous version is not healthy; fix the service by hand, the next run tries the restore again")
	}
	u.status.CurrentVersion, u.status.RolledBackFrom = p.FromVersion, p.ToVersion
	return u.fail(codeRestoredUnverified, fmt.Errorf("an earlier run of the update to %s ended without a result, and the new version may have run", p.ToVersion),
		"the snapshot is the live database again and the previous version runs; the database the new version may have migrated is kept. "+
			"The version is not blamed: check the kept database, drop it ("+docsFor(u.cfg.Component).section(codeRestoredUnverified)+"), and the next run tries again")
}

// swapBack puts the snapshot back after p's new version was blamed: the
// service stopped, the migrated database renamed to p.Unsafe.Failed and kept,
// the snapshot renamed to the live name; then the previous digest is
// restored. Each step is recorded first, and the swap is checked by the
// names that exist, so a run that dies anywhere in it is settled by the
// next run without renaming anything twice.
func (u *updater) swapBack(ctx context.Context, p pendingFile) Result {
	rec := *p.Unsafe
	if rec.Phase != phaseSwapped {
		if rec.Phase != phaseSwap {
			rec.Phase = phaseSwap
			p.Unsafe = &rec
			if err := savePending(u.cfg.StateDir, p); err != nil {
				// The swap is found by the names that exist, so the next run
				// still sees it; the phase only says the version was blamed.
				u.log.Warn("could not record the database swap in pending.json", "error", err)
			}
		}
		if err := u.swap(ctx, u.rp.WithImage(p.fromImage()), rec); err != nil {
			u.status.RolledBackFrom = p.ToVersion
			return u.fail(codeSwapFailed, err,
				"SWAP FAILED: the new version failed or may have migrated the database, and its database could not be swapped for the snapshot; "+
					"the service stays stopped; do not start it by hand. Fix it as "+docsFor(u.cfg.Component).section(codeSwapFailed)+" says; the next run tries again")
		}
		u.st.FailedDatabases = addDatabase(u.st.FailedDatabases, rec.Failed)
		if err := saveState(u.cfg.StateDir, u.st); err != nil {
			u.log.Error("could not record the failed database; drop it by hand once it is no longer needed", "database", rec.Failed, "error", err)
		}
		rec.Phase = phaseSwapped
		p.Unsafe = &rec
		if err := savePending(u.cfg.StateDir, p); err != nil {
			u.log.Warn("could not record the finished database swap in pending.json; the next run finds it done", "error", err)
		}
		u.log.Warn("the failed version's database is kept; the snapshot is the live database again",
			"failed_database", rec.Failed, "database", rec.Database)
	}
	return u.restoreSwapped(ctx, p)
}

// swap stops the service and swaps the databases of rec through rp, unless
// the names show the swap already happened.
func (u *updater) swap(ctx context.Context, rp RollbackPoint, rec unsafeRecord) error {
	if err := u.rt.Stop(ctx); err != nil {
		return fmt.Errorf("stop the service: %w", err)
	}
	// A running service would reconnect to the live name, the snapshot, and
	// migrate it: no swap unless it is down.
	ictx, cancel := context.WithTimeout(ctx, inspectTimeout)
	c, err := u.rt.Inspect(ictx)
	cancel()
	switch {
	case err != nil:
		return fmt.Errorf("inspect the stopped service: %w", err)
	case c.ID != "" && c.Running:
		return errors.New("the service still runs after the stop")
	}
	done, err := swapped(ctx, rp, rec)
	if err != nil {
		return err
	}
	if done {
		u.log.Info("the databases were already swapped", "failed_database", rec.Failed, "database", rec.Database)
		return nil
	}
	if err := rp.Swap(ctx, rec.Failed, rec.Snapshot); err != nil {
		// The renames commit together; an error after the commit (the
		// client cut off) shows in the names.
		if done, derr := swapped(ctx, rp, rec); derr == nil && done {
			return nil
		}
		return err
	}
	return nil
}

// swapped reports whether rec's databases are swapped (the failed name and
// the live name exist, the snapshot's not) or not yet (the snapshot and the
// live name exist, the failed name not). Anything else is an error: the
// updater does not guess which database is which.
func swapped(ctx context.Context, rp RollbackPoint, rec unsafeRecord) (bool, error) {
	ex, err := rp.Exists(ctx, rec.Database, rec.Snapshot, rec.Failed)
	if err != nil {
		return false, fmt.Errorf("list the databases: %w", err)
	}
	switch {
	case ex[rec.Database] && ex[rec.Failed] && !ex[rec.Snapshot]:
		return true, nil
	case ex[rec.Database] && ex[rec.Snapshot] && !ex[rec.Failed]:
		return false, nil
	}
	return false, fmt.Errorf("unexpected databases: %s exists: %v, %s exists: %v, %s exists: %v",
		rec.Database, ex[rec.Database], rec.Snapshot, ex[rec.Snapshot], rec.Failed, ex[rec.Failed])
}

// keepSnapshot records p's snapshot in the state once p's version proved
// healthy, and returns the snapshots recorded before it: the next drop.
// At most maxDatabases are kept; one forgotten here stays in the database
// until dropped by hand.
func (u *updater) keepSnapshot(p pendingFile) []snapshotRecord {
	snap := p.Unsafe.Snapshot
	older := slices.DeleteFunc(slices.Clone(u.st.Snapshots), func(s snapshotRecord) bool { return s.Name == snap })
	if n := len(older) - (maxDatabases - 1); n > 0 {
		for _, s := range older[:n] {
			u.log.Warn("too many snapshots recorded; forgetting the oldest, drop it by hand", "snapshot", s.Name)
		}
		older = older[n:]
	}
	u.st.Snapshots = append(slices.Clone(older), snapshotRecord{Name: snap, Version: p.ToVersion, At: u.now().UTC()})
	return older
}

// dropSnapshots drops the older snapshots after a rollback-unsafe install
// proved healthy. One that cannot be dropped stays recorded and is tried
// again after the next one. All drops together take at most dropTimeout.
func (u *updater) dropSnapshots(ctx context.Context, older []snapshotRecord) {
	if len(older) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, dropTimeout)
	defer cancel()
	dropped := map[DBName]bool{}
	for _, s := range older {
		if err := u.rp.WithImage(DBImage{}).Drop(ctx, s.Name); err != nil {
			u.log.Warn("could not drop an older database snapshot; the next healthy rollback-unsafe install tries again", "snapshot", s.Name, "error", err)
			continue
		}
		dropped[s.Name] = true
		u.log.Info("dropped the older database snapshot", "snapshot", s.Name, "version", s.Version)
	}
	if len(dropped) == 0 {
		return
	}
	u.st.Snapshots = slices.DeleteFunc(u.st.Snapshots, func(s snapshotRecord) bool { return dropped[s.Name] })
	if err := saveState(u.cfg.StateDir, u.st); err != nil {
		u.log.Warn("could not record the dropped snapshots", "error", err)
	}
}

// backedOff reports whether version's rollback-unsafe install waits
// (stateFile.UnsafeBackoff).
func (u *updater) backedOff(version string) bool {
	b := u.st.UnsafeBackoff
	return b != nil && b.Version == version && u.now().Before(b.At.Add(unsafeBackoffPeriod))
}

// setBackoff records a failed rollback-unsafe attempt at version.
func (u *updater) setBackoff(version, code string) {
	if !codeRE.MatchString(code) {
		code = codeSnapshotFailed
	}
	u.st.UnsafeBackoff = &backoffRecord{Version: version, Code: code, At: u.now().UTC()}
	if err := saveState(u.cfg.StateDir, u.st); err != nil {
		u.log.Warn("could not record the failed attempt; the next run may try again", "version", version, "error", err)
		return
	}
	u.log.Warn("the next rollback-unsafe attempt at this release waits", "version", version,
		"next_attempt", u.st.UnsafeBackoff.At.Add(unsafeBackoffPeriod))
}

// checkFailedDatabases finds the kept databases (FailedName,
// UnverifiedName) by name (Derived): one whose record was lost, or that
// came with the database from another host (a failover), is reported too,
// and one the operator dropped is forgotten, so its standing issue
// resolves. It keeps the recorded ones when it cannot look. Not on a
// standby: the databases there are the primary's, whose updater reports
// them, so a standby forgets its own records (a host rebuilt as the
// standby). Never when the run could not load state.json: saving then
// would overwrite the file it refused.
func (u *updater) checkFailedDatabases(ctx context.Context) {
	if !u.loaded || u.rp == nil || u.cfg.Database == nil {
		return
	}
	if u.cfg.ReadinessStatus == readinessStandby {
		if len(u.st.FailedDatabases) == 0 {
			return
		}
		u.log.Info("forgetting the failed databases recorded before this host became the standby; the primary reports them", "recorded", u.st.FailedDatabases)
		u.st.FailedDatabases = nil
		if err := saveState(u.cfg.StateDir, u.st); err != nil {
			u.log.Warn("could not record the failed databases", "error", err)
		}
		return
	}
	names, err := u.rp.WithImage(DBImage{}).Derived(context.WithoutCancel(ctx))
	if err != nil {
		u.log.Warn("cannot list the databases; still reporting the recorded failed databases", "error", err)
		return
	}
	live := u.cfg.Database.Name
	exists := map[DBName]bool{}
	for _, n := range names {
		if isKeptOf(n, live) {
			exists[n] = true
		}
	}
	// Recorded ones first, in their order, then the ones found.
	found := slices.DeleteFunc(slices.Clone(u.st.FailedDatabases), func(n DBName) bool { return !exists[n] })
	for _, n := range names {
		if exists[n] && !slices.Contains(found, n) {
			u.log.Warn("found a kept database this updater has no record of", "database", n)
			found = append(found, n)
		}
	}
	if len(found) > maxDatabases {
		found = found[len(found)-maxDatabases:]
	}
	if slices.Equal(found, u.st.FailedDatabases) {
		return
	}
	u.log.Info("the failed databases changed", "now", found, "recorded", u.st.FailedDatabases)
	u.st.FailedDatabases = found
	if err := saveState(u.cfg.StateDir, u.st); err != nil {
		u.log.Warn("could not record the failed databases", "error", err)
	}
}

// addDatabase adds n to names once, dropping the oldest beyond
// maxDatabases.
func addDatabase(names []DBName, n DBName) []DBName {
	names = slices.DeleteFunc(slices.Clone(names), func(m DBName) bool { return m == n })
	names = append(names, n)
	if len(names) > maxDatabases {
		names = names[len(names)-maxDatabases:]
	}
	return names
}
