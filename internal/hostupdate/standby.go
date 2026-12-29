package hostupdate

import (
	"context"
	"fmt"
	"slices"

	"github.com/zeroaggro/zeroaggro/internal/updatestate"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// The standby's side of a rollback-unsafe release (docs/host-updater.md,
// "Two cloud VPS"). The standby's database is a read-only replica of the
// primary's: it never snapshots or swaps, and its cloud runs no
// migrations. But the version it runs must fit the schema the primary
// leaves, or a failover starts it on the wrong one. So it follows the
// primary's updater, whose steps show in the replicated database names:
//
//   - <live>_failed_<R> exists: R failed on the primary, which blamed it
//     and put its snapshot back. The standby blames R too: it never
//     installs R, and if it already runs R it switches back to the release
//     R replaced (standbyRunsFailed). It reports that like a rollback of its
//     own (LastRollback, reason primary_rolled_back) until it installs a
//     newer release;
//   - <live>_unverified_<R> exists: the primary swapped back without
//     knowing whether R failed (restored_unverified), and did not blame it.
//     The standby does not either: it switches back from R as above if it
//     runs it, and waits (standby_waits_for_primary) until the operator
//     drops that database and the primary installs R;
//   - a rollback-unsafe release R with rollback floor F is installed only
//     once the primary has crossed F: a snapshot <live>_pre_<v> with v >= F
//     exists, which the primary takes when it installs v the
//     rollback-unsafe way, and no kept database of v does (standbyGate).
//     Otherwise the standby waits (standby_waits_for_primary).
//
// A primary that crossed F with a plain install leaves no such snapshot;
// the standby then waits until the operator updates it by hand (docs/ops.md,
// "standby_waits_for_primary").

// replicaNames are the derived database names on the standby's replica.
type replicaNames struct {
	live DBName
	// snapshots are the versions of the <live>_pre_<v> names that read
	// back (versionOf).
	snapshots map[string]update.Version
	// kept are the kept databases (FailedName, UnverifiedName).
	kept map[DBName]bool
}

func (u *updater) replicaNames(ctx context.Context) (replicaNames, error) {
	live := u.cfg.Database.Name
	names, err := u.rp.WithImage(DBImage{}).Derived(ctx)
	if err != nil {
		return replicaNames{}, err
	}
	r := replicaNames{live: live, snapshots: map[string]update.Version{}, kept: map[DBName]bool{}}
	for _, n := range names {
		if v, s, ok := versionOf(n, live, snapshotInfix); ok {
			r.snapshots[s] = v
		}
		if isKeptOf(n, live) {
			r.kept[n] = true
		}
	}
	return r, nil
}

// failedVersion reports whether the primary rolled version back.
func (r replicaNames) failedVersion(version string) bool {
	return r.kept[FailedName(r.live, version)]
}

// unverifiedVersion reports whether the primary swapped back from version
// without knowing whether it failed.
func (r replicaNames) unverifiedVersion(version string) bool {
	return r.kept[UnverifiedName(r.live, version)]
}

// crossed returns a version at or above floor that the primary installed
// the rollback-unsafe way and did not roll back.
func (r replicaNames) crossed(floor update.Version) (string, bool) {
	for s, v := range r.snapshots {
		if v.Compare(floor) >= 0 && !r.failedVersion(s) && !r.unverifiedVersion(s) {
			return s, true
		}
	}
	return "", false
}

// standbyRunsFailed handles a standby that runs a version the primary
// rolled back: it blames it (unless the primary kept it unverified) and,
// in auto mode, switches back to the release it replaced (state.json's
// Previous), ignoring the window: a failover would start the version on
// the snapshot's schema. It never switches to a Previous that failed too
// (blamed here, or kept failed on the primary). done is false when there
// is nothing to do (or nothing can be checked).
func (u *updater) standbyRunsFailed(ctx context.Context, c Container, cur running) (res Result, done bool) {
	names, err := u.replicaNames(ctx)
	if err != nil {
		u.log.Warn("cannot list the replicated databases; not checking whether the primary rolled the running version back", "error", err)
		return Result{}, false
	}
	failed := names.failedVersion(cur.version)
	switch {
	case failed:
		u.blameReplicated(cur.version, cur.version)
		u.log.Error("the primary rolled the running version back: its failed database is replicated here", "version", cur.version,
			"failed_database", FailedName(names.live, cur.version))
	case names.unverifiedVersion(cur.version):
		u.log.Error("the primary swapped back from the running version without knowing whether it failed (restored_unverified); not blaming it",
			"version", cur.version, "kept_database", UnverifiedName(names.live, cur.version))
	default:
		return Result{}, false
	}
	prev := u.st.Previous
	in := u.st.Installed
	switch {
	case u.cfg.Mode != protocol.UpdateModeAuto:
	case prev == nil || in == nil || in.Version != cur.version || prev.Version == cur.version:
		u.log.Error("this updater does not know the release the running version replaced", "running", cur.version)
	case slices.Contains(u.st.FailedVersions, prev.Version) || names.failedVersion(prev.Version) || names.unverifiedVersion(prev.Version):
		// Switching to it would switch away from it again on the next run.
		u.log.Error("the release the running version replaced failed too; not switching to it", "running", cur.version, "previous", prev.Version)
	default:
		target, err := NewImageRef(u.cfg.Repository, prev.Digest)
		if err != nil {
			return u.fail(codeInvalidDigest, err, "cannot name the previous release by digest"), true
		}
		u.log.Warn("switching the standby back to the release the failed version replaced", "version", prev.Version, "failed", cur.version)
		r := u.install(ctx, c, cur, prev.Version, target)
		if r.Outcome != OutcomeOK {
			return r, true
		}
		u.status.CurrentVersion, u.status.RolledBackFrom = prev.Version, cur.version
		if !failed {
			// Not blamed: the gate makes the standby wait for the primary.
			u.status.State, u.status.LastError = protocol.UpdateStateAvailable, codeStandbyWaits
			u.status.AvailableVersion = cur.version
			return Result{Outcome: OutcomeRolledBack}, true
		}
		u.status.State, u.status.LastError = protocol.UpdateStateRolledBack, codeVersionFailed
		u.blameReplicated(cur.version, prev.Version)
		return Result{Outcome: OutcomeRolledBack}, true
	}
	u.status.RolledBackFrom = cur.version
	return u.fail(codeStandbyRunsFailed, fmt.Errorf("the standby runs %s, which the primary rolled back or swapped back from", cur.version),
		"switch the standby back to the release the primary runs by hand (docs/ops.md, \"standby_runs_failed_version\")"), true
}

// standbyGate decides whether a standby may install target, a release
// whose rollback floor is above the running version (see above). wait is
// true when it may not; res is then the run's result.
func (u *updater) standbyGate(ctx context.Context, target string, im update.Image) (res Result, wait bool) {
	waits := func(msg string, args ...any) (Result, bool) {
		u.status.State, u.status.LastError = protocol.UpdateStateAvailable, codeStandbyWaits
		u.log.Warn(msg, append([]any{"version", target, "rollback_floor", im.RollbackFloor}, args...)...)
		return Result{Outcome: OutcomeOK}, true
	}
	floor, err := update.ParseVersion(im.RollbackFloor)
	if err != nil {
		return waits("the release's rollback floor does not parse; not installing it on the standby", "error", err)
	}
	names, err := u.replicaNames(ctx)
	if err != nil {
		return waits("cannot list the replicated databases; the standby waits for the primary", "error", err)
	}
	if names.failedVersion(target) {
		u.blameReplicated(target, u.status.CurrentVersion)
		u.status.State, u.status.LastError = protocol.UpdateStateRolledBack, codeVersionFailed
		u.log.Warn("the primary rolled the release back; the standby never installs it", "version", target)
		return Result{Outcome: OutcomeOK}, true
	}
	if names.unverifiedVersion(target) {
		return waits("the primary swapped back from the release without knowing whether it failed (restored_unverified); the standby waits until its kept database is dropped and the primary installs it",
			"kept_database", UnverifiedName(names.live, target))
	}
	v, ok := names.crossed(floor)
	if !ok {
		return waits("the release is rollback-unsafe for the running version and the primary has not installed it yet; the standby waits for the primary")
	}
	u.log.Info("the primary installed a release at or above the rollback floor; the standby follows", "version", target, "primary_snapshot_of", v)
	return Result{}, false
}

// blameReplicated records version as failed on the standby, as the
// primary did, and LastRollback (reason primary_rolled_back, to the version
// the standby runs), so the standby reports it holds back until it
// installs a newer release (verify clears it).
func (u *updater) blameReplicated(version, runs string) {
	r := u.st.LastRollback
	if slices.Contains(u.st.FailedVersions, version) && r != nil && r.From == version && r.To == runs {
		return
	}
	u.st.FailedVersions = updatestate.AddVersion(u.st.FailedVersions, version, maxFailedVersions)
	u.st.LastRollback = &rollbackRecord{From: version, To: runs, At: u.now().UTC(), Reason: reasonPrimaryRolledBack}
	if err := saveState(u.cfg.StateDir, u.st); err != nil {
		u.log.Error("could not record the failed version; it may be tried again", "version", version, "error", err)
	}
}
