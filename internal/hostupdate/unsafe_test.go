package hostupdate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/updatepolicy"
	"github.com/zeroaggro/zeroaggro/internal/updatestate"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

const (
	liveDB   DBName = "zeroaggro"
	snap120  DBName = "zeroaggro_pre_v1_2_0"
	fail120  DBName = "zeroaggro_failed_v1_2_0"
	unver120 DBName = "zeroaggro_unverified_v1_2_0"
	snap140  DBName = "zeroaggro_pre_v1_4_0"
	floor110        = "v1.1.0"
)

// expectDBs checks the fake server's databases.
func (e *env) expectDBs(want map[DBName]string) {
	e.t.Helper()
	if got := e.dbs(); !maps.Equal(got, want) {
		e.t.Fatalf("databases %v, want %v (calls %v)", got, want, e.rt.calls)
	}
}

// expectRunning checks the service runs digest(c), started.
func (e *env) expectRunning(c byte) {
	e.t.Helper()
	if got := e.rt.runningDigest(); got != digest(c) || !e.rt.container.Running {
		e.t.Fatalf("runs %s (running %v), want digest %c (calls %v)", got, e.rt.container != nil && e.rt.container.Running, c, e.rt.calls)
	}
}

// before reports whether call a comes before call b (both by prefix).
func (e *env) before(a, b string) bool {
	ia := slices.IndexFunc(e.rt.calls, func(c string) bool { return strings.HasPrefix(c, a) })
	ib := slices.IndexFunc(e.rt.calls, func(c string) bool { return strings.HasPrefix(c, b) })
	return ia >= 0 && ib >= 0 && ia < ib
}

func TestUnsafeInstallHealthy(t *testing.T) {
	e := newEnv(t)
	e.withDB()
	e.publishUnsafe("v1.2.0", 'b', floor110)
	res := e.run()
	e.expect(res, OutcomeOK, protocol.UpdateStateUpToDate, "")
	if !res.Installed {
		t.Fatal("not installed")
	}
	e.expectRunning('b')
	// The snapshot is the database as v1.0.0 left it; the live one is
	// migrated.
	e.expectDBs(map[DBName]string{liveDB: "v1.2.0", snap120: "v1.0.0"})
	// Checks first (nothing changes), the pull while the service runs, then
	// stop, backup, snapshot, switch.
	for _, order := range [][2]string{
		{"db space", "pull"}, {"db exists", "pull"}, {"pull", "stop"}, {"stop", "backup"},
		{"backup", "db snapshot " + string(snap120)}, {"db snapshot", "switch"},
	} {
		if !e.before(order[0], order[1]) {
			t.Fatalf("%q not before %q: %v", order[0], order[1], e.rt.calls)
		}
	}
	if e.pending() != nil {
		t.Fatal("pending.json left")
	}
	st := e.state()
	if len(st.Snapshots) != 1 || st.Snapshots[0].Name != snap120 || st.Snapshots[0].Version != "v1.2.0" {
		t.Fatalf("snapshots %+v", st.Snapshots)
	}

	// The next rollback-unsafe install keeps its own snapshot and drops the
	// older one, which proved unneeded.
	e.publishUnsafe("v1.4.0", 'c', "v1.3.0")
	res = e.run()
	e.expect(res, OutcomeOK, protocol.UpdateStateUpToDate, "")
	e.expectRunning('c')
	e.expectDBs(map[DBName]string{liveDB: "v1.4.0", snap140: "v1.2.0"})
	if st := e.state(); len(st.Snapshots) != 1 || st.Snapshots[0].Name != snap140 {
		t.Fatalf("snapshots %+v", st.Snapshots)
	}
}

func TestUnsafeOlderSnapshotDropFailsKeepsIt(t *testing.T) {
	e := newEnv(t)
	rp := e.withDB()
	e.publishUnsafe("v1.2.0", 'b', floor110)
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateUpToDate, "")
	rp.failDrop = errors.New(`ERROR:  database "zeroaggro_pre_v1_2_0" is being accessed by other users`)
	e.publishUnsafe("v1.4.0", 'c', "v1.3.0")
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateUpToDate, "")
	if st := e.state(); len(st.Snapshots) != 2 || st.Snapshots[0].Name != snap120 || st.Snapshots[1].Name != snap140 {
		t.Fatalf("snapshots %+v, want the undroppable one kept", st.Snapshots)
	}
	// A plain install drops nothing.
	rp.failDrop = nil
	e.publish("v1.5.0", 'd')
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateUpToDate, "")
	if _, ok := e.dbs()[snap120]; !ok || e.rt.count("db drop") != 1 {
		t.Fatalf("a plain install dropped a snapshot: %v", e.rt.dbCalls())
	}
}

func TestUnsafeUnhealthySwapsBack(t *testing.T) {
	e := newEnv(t)
	e.withDB()
	e.publishUnsafe("v1.2.0", 'b', floor110)
	e.rt.images[digest('b')].ready = ""
	res := e.run()
	e.expect(res, OutcomeRolledBack, protocol.UpdateStateRolledBack, codeRolledBackRestored)
	if res.Status.RolledBackFrom != "v1.2.0" || res.Status.CurrentVersion != "v1.0.0" {
		t.Fatalf("status %+v", res.Status)
	}
	e.expectRunning('a')
	// The live database is the snapshot again; the migrated one is kept.
	e.expectDBs(map[DBName]string{liveDB: "v1.0.0", fail120: "v1.2.0"})
	if !e.before("db swap", "switch "+testRepo+"@"+digest('a')) {
		t.Fatalf("restored before the swap: %v", e.rt.calls)
	}
	if !slices.Equal(res.FailedDatabases, []DBName{fail120}) {
		t.Fatalf("failed databases %v", res.FailedDatabases)
	}
	st := e.state()
	if !slices.Equal(st.FailedVersions, []string{"v1.2.0"}) || !slices.Equal(st.FailedDatabases, []DBName{fail120}) || len(st.Snapshots) != 0 {
		t.Fatalf("state %+v", st)
	}
	if e.pending() != nil {
		t.Fatal("pending.json left")
	}

	// Every later run reports the failed database until it is dropped.
	res = e.run()
	e.expect(res, OutcomeOK, protocol.UpdateStateRolledBack, codeVersionFailed)
	if !slices.Equal(res.FailedDatabases, []DBName{fail120}) {
		t.Fatalf("failed databases %v", res.FailedDatabases)
	}
	delete(e.rt.db.dbs, fail120)
	if res := e.run(); len(res.FailedDatabases) != 0 || len(e.state().FailedDatabases) != 0 {
		t.Fatalf("a dropped failed database is still reported: %v", res.FailedDatabases)
	}
}

func TestUnsafeFailedDatabaseKeptWhenUnchecked(t *testing.T) {
	e := newEnv(t)
	rp := e.withDB()
	e.publishUnsafe("v1.2.0", 'b', floor110)
	e.rt.images[digest('b')].ready = ""
	e.run()
	rp.failExists = errors.New("postgres is down")
	if res := e.run(); !slices.Equal(res.FailedDatabases, []DBName{fail120}) {
		t.Fatalf("failed databases %v, want them kept while unchecked", res.FailedDatabases)
	}
}

func TestUnsafeSwitchFailedSwapsBack(t *testing.T) {
	e := newEnv(t)
	e.withDB()
	e.publishUnsafe("v1.2.0", 'b', floor110)
	e.rt.failSwitch = errors.New("compose up: container exited")
	e.expect(e.run(), OutcomeRolledBack, protocol.UpdateStateRolledBack, codeRolledBackRestored)
	e.expectRunning('a')
	// Compose failed: the new version may have run, so the snapshot goes
	// back in all the same.
	e.expectDBs(map[DBName]string{liveDB: "v1.0.0", fail120: "v1.0.0"})
}

func TestUnsafeNotSwitchedStartsPrevious(t *testing.T) {
	e := newEnv(t)
	e.withDB()
	e.publishUnsafe("v1.2.0", 'b', floor110)
	// The first switch fails before it changes anything; the restore works.
	n := 0
	e.rt.onSwitch = func() {
		n++
		e.rt.mu.Lock()
		defer e.rt.mu.Unlock()
		e.rt.failSwitchBefore = nil
		if n == 1 {
			e.rt.failSwitchBefore = errors.New("override file unwritable")
		}
	}
	e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeSwitchFailed)
	e.expectRunning('a')
	e.expectDBs(map[DBName]string{liveDB: "v1.0.0"})
	if st := e.state(); len(st.FailedVersions) != 0 {
		t.Fatalf("blamed %v", st.FailedVersions)
	}
}

// A failure before the new version runs blames nothing, drops what it
// made, and starts the previous version on the database as it was.
func TestUnsafeFailsBeforeSwitch(t *testing.T) {
	for _, tc := range []struct {
		name    string
		set     func(e *env, rp *fakeRollbackPoint)
		code    string
		stopped bool // the service was stopped (and started again)
	}{
		{"space refused", func(_ *env, rp *fakeRollbackPoint) { rp.failSpace = errors.New("database zeroaggro is in recovery") }, codeSnapshotFailed, false},
		{"no disk space", func(_ *env, rp *fakeRollbackPoint) { rp.free = rp.size }, codeNoDiskSpace, false},
		{"exists fails", func(_ *env, rp *fakeRollbackPoint) { rp.failExists = errors.New("psql: timeout") }, codeSnapshotFailed, false},
		{"snapshot name taken", func(e *env, _ *fakeRollbackPoint) { e.rt.db.dbs[snap120] = "x" }, codeSnapshotExists, false},
		{"failed name taken", func(e *env, _ *fakeRollbackPoint) { e.rt.db.dbs[fail120] = "x" }, codeSnapshotExists, false},
		{"pull fails", func(e *env, _ *fakeRollbackPoint) { e.rt.failPull = errors.New("registry down") }, codePullFailed, false},
		{"stop fails", func(e *env, _ *fakeRollbackPoint) { e.rt.failStop = errors.New("compose stop: timeout") }, codeStopFailed, false},
		{"backup fails", func(e *env, _ *fakeRollbackPoint) { e.rt.failBackup = errors.New("pg_dump failed") }, codeBackupFailed, true},
		{"other session", func(_ *env, rp *fakeRollbackPoint) { rp.otherSession = true }, codeSnapshotFailed, true},
		{"snapshot fails", func(_ *env, rp *fakeRollbackPoint) { rp.failSnapshot = errors.New("No space left on device") }, codeSnapshotFailed, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			rp := e.withDB()
			e.publishUnsafe("v1.2.0", 'b', floor110)
			before := e.dbs()
			tc.set(e, rp)
			if tc.name == "snapshot name taken" || tc.name == "failed name taken" {
				before = e.dbs()
			}
			e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, tc.code)
			e.expectRunning('a')
			e.expectDBs(before)
			if got := e.rt.count("stop") > 0 && e.rt.failStop == nil; got != tc.stopped {
				t.Fatalf("stopped %v, want %v: %v", got, tc.stopped, e.rt.calls)
			}
			if e.rt.count("switch "+testRepo+"@"+digest('b')) != 0 {
				t.Fatalf("switched to the new version: %v", e.rt.calls)
			}
			if e.pending() != nil {
				t.Fatal("pending.json left")
			}
			st := e.state()
			if len(st.FailedVersions) != 0 || len(st.Snapshots) != 0 || st.LastRollback != nil {
				t.Fatalf("state %+v", st)
			}
			// The service was stopped for nothing: the next attempt waits.
			if backoff := st.UnsafeBackoff != nil; backoff != (tc.stopped || tc.code == codeStopFailed) {
				t.Fatalf("backoff %+v", st.UnsafeBackoff)
			}
		})
	}
}

// A copy the server finishes after the client gave up is never taken for
// the updater's own: the next install refuses its name.
func TestUnsafeLateSnapshotFailsClosed(t *testing.T) {
	e := newEnv(t)
	rp := e.withDB()
	e.publishUnsafe("v1.2.0", 'b', floor110)
	rp.lateSnapshot = true
	e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeSnapshotFailed)
	e.expectRunning('a')
	rp.lateSnapshot = false
	e.now = e.now.Add(unsafeBackoffPeriod + time.Minute)
	e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeSnapshotExists)
	e.expectRunning('a')
	if len(e.state().Snapshots) != 0 {
		t.Fatal("the late snapshot was recorded")
	}
}

func TestUnsafeStopDuringBackupUndoes(t *testing.T) {
	e := newEnv(t)
	e.withDB()
	e.publishUnsafe("v1.2.0", 'b', floor110)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.ctx = ctx
	e.rt.onBackup = cancel
	e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeInterrupted)
	e.expectRunning('a')
	e.expectDBs(map[DBName]string{liveDB: "v1.0.0"})
	if e.rt.count("db snapshot") != 0 || e.pending() != nil {
		t.Fatalf("calls %v", e.rt.calls)
	}
}

// A rollback-unsafe switch cut off (a stop request, a Compose timeout)
// leaves the service stopped until the next run settles it, and says so
// (switch_cut_off); the next run undoes it.
func TestUnsafeSwitchCutOff(t *testing.T) {
	for name, cut := range map[string]func(e *env, cancel func()){
		"stop request": func(e *env, cancel func()) {
			e.rt.onSwitch, e.rt.failSwitch = cancel, errors.New("signal: killed")
		},
		"compose timeout": func(e *env, _ func()) {
			e.rt.failSwitch = fmt.Errorf("compose up: %w", context.DeadlineExceeded)
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.withDB()
			e.publishUnsafe("v1.2.0", 'b', floor110)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			e.ctx = ctx
			cut(e, cancel)
			e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeSwitchCutOff)
			if c := e.rt.container; c == nil || c.Running {
				t.Fatalf("container %+v, want the previous one stopped", c)
			}
			e.ctx, e.rt.onSwitch = context.Background(), nil
			e.expect(e.run(), OutcomeOK, protocol.UpdateStateIdle, "")
			e.expectRunning('a')
			e.expectDBs(map[DBName]string{liveDB: "v1.0.0"})
		})
	}
}

func TestUnsafeSwapFailedKeepsServiceStopped(t *testing.T) {
	e := newEnv(t)
	rp := e.withDB()
	e.publishUnsafe("v1.2.0", 'b', floor110)
	e.rt.images[digest('b')].ready = ""
	rp.failSwap = errors.New("psql: connection refused")
	res := e.run()
	e.expect(res, OutcomeFailed, protocol.UpdateStateError, codeSwapFailed)
	if res.Status.RolledBackFrom != "v1.2.0" {
		t.Fatalf("status %+v", res.Status)
	}
	if e.rt.container.Running {
		t.Fatal("the service runs on the migrated database after a failed swap")
	}
	e.expectDBs(map[DBName]string{liveDB: "v1.2.0", snap120: "v1.0.0"})
	if p := e.pending(); p == nil || p.Unsafe.Phase != phaseSwap {
		t.Fatalf("pending %+v", p)
	}
	if !slices.Equal(e.state().FailedVersions, []string{"v1.2.0"}) {
		t.Fatal("not blamed")
	}

	// The next run swaps and restores.
	rp.failSwap = nil
	e.expect(e.run(), OutcomeRolledBack, protocol.UpdateStateRolledBack, codeRolledBackRestored)
	e.expectRunning('a')
	e.expectDBs(map[DBName]string{liveDB: "v1.0.0", fail120: "v1.2.0"})
}

func TestUnsafeSwapRefusedWhileServiceRuns(t *testing.T) {
	e := newEnv(t)
	e.withDB()
	e.publishUnsafe("v1.2.0", 'b', floor110)
	e.rt.images[digest('b')].ready = ""
	// The swap's stop fails: the unhealthy version keeps running.
	e.rt.onSwitch = func() { e.rt.failStop = errors.New("compose stop: timeout") }
	e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeSwapFailed)
	if e.rt.count("db swap") != 0 {
		t.Fatalf("swapped while the service runs: %v", e.rt.calls)
	}
	e.expectDBs(map[DBName]string{liveDB: "v1.2.0", snap120: "v1.0.0"})
}

func TestUnsafeSwapNamesUnexpected(t *testing.T) {
	e := newEnv(t)
	e.withDB()
	e.publishUnsafe("v1.2.0", 'b', floor110)
	img := e.rt.images[digest('b')]
	img.ready = ""
	// Someone dropped the snapshot while the new version ran.
	e.rt.onSwitch = func() {
		if e.rt.switches == 0 {
			e.rt.mu.Lock()
			delete(e.rt.db.dbs, snap120)
			e.rt.mu.Unlock()
		}
	}
	e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeSwapFailed)
	if e.rt.count("db swap") != 0 || e.rt.container.Running {
		t.Fatalf("calls %v", e.rt.calls)
	}
	e.expectDBs(map[DBName]string{liveDB: "v1.2.0"})
}

// The previous version's image takes the snapshot and swaps it back (the
// relay's commands run in an image, sqlite.go); the drop after a healthy
// install and the listing run in the image that runs then.
func TestUnsafeRollbackPointImages(t *testing.T) {
	e := newEnv(t)
	rp := e.withDB()
	e.publishUnsafe("v1.2.0", 'b', floor110)
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateUpToDate, "")
	from := imageID('a')
	for call, want := range map[string][]string{"space": {from}, "snapshot": {from}} {
		if got := rp.imagesOf(call); !slices.Equal(got, want) {
			t.Fatalf("%s ran in %q, want %q", call, got, want)
		}
	}
	if got := rp.imagesOf("exists"); len(got) == 0 || slices.ContainsFunc(got, func(s string) bool { return s != from }) {
		t.Fatalf("exists ran in %q, want only %q", got, from)
	}
	e.publishUnsafe("v1.4.0", 'c', "v1.3.0")
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateUpToDate, "")
	if got := rp.imagesOf("drop"); !slices.Equal(got, []string{""}) {
		t.Fatalf("drop ran in %q, want the running image", got)
	}
	if got := rp.imagesOf("derived"); len(got) == 0 || slices.ContainsFunc(got, func(s string) bool { return s != "" }) {
		t.Fatalf("derived ran in %q, want the running image", got)
	}

	// The swap back after a blamed release: the previous version's image.
	e = newEnv(t)
	rp = e.withDB()
	e.publishUnsafe("v1.2.0", 'b', floor110)
	e.rt.images[digest('b')].ready = ""
	e.expect(e.run(), OutcomeRolledBack, protocol.UpdateStateRolledBack, codeRolledBackRestored)
	if got := rp.imagesOf("swap"); !slices.Equal(got, []string{from}) {
		t.Fatalf("swap ran in %q, want %q", got, from)
	}
	// As the previous container's user, not the failed release's (whose
	// container runs as user-b), and pullable by the previous digest.
	if got := rp.boundOf("swap")[0]; got.User != "user-a" || got.Ref.Digest() != digest('a') {
		t.Fatalf("swap bound to %+v, want user-a and %s", got, digest('a'))
	}
}

// A running version whose image cannot snapshot its database (a relay
// before the database commands) is not updated across the rollback floor:
// the release is reported, nothing stops, and no back-off is set.
func TestUnsafeRollbackPointUnsupported(t *testing.T) {
	e := newEnv(t)
	rp := e.withDB()
	rp.unsupported = map[string]bool{imageID('a'): true}
	e.publishUnsafe("v1.2.0", 'b', floor110)
	before := e.dbs()
	res := e.run()
	e.expect(res, OutcomeOK, protocol.UpdateStateAvailable, codeRollbackPointUnsupported)
	if n := e.rt.count("backup") + e.rt.count("pull") + e.rt.count("switch") + e.rt.count("stop"); n != 0 {
		t.Fatalf("calls %v", e.rt.calls)
	}
	e.expectRunning('a')
	e.expectDBs(before)
	if st := e.state(); st.UnsafeBackoff != nil {
		t.Fatalf("back-off %+v", st.UnsafeBackoff)
	}
	if res.Status.AvailableVersion != "v1.2.0" {
		t.Fatalf("status %+v", res.Status)
	}
	// A plain release still installs.
	e.publish("v1.3.0", 'c')
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateUpToDate, "")
	e.expectRunning('c')
}

func TestUnsafeUnconfigured(t *testing.T) {
	e := newEnv(t)
	e.publishUnsafe("v1.2.0", 'b', floor110)
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateAvailable, codeRollbackUnsafeUnconfigured)
	if n := e.rt.count("backup") + e.rt.count("pull") + e.rt.count("switch") + e.rt.count("stop"); n != 0 {
		t.Fatalf("calls %v", e.rt.calls)
	}
}

// standbyEnv is a standby on v1.0.0 (digest a) with the database section,
// offered v1.2.0 (digest b, rollback floor v1.1.0), whose cloud runs no
// migrations there.
func standbyEnv(t *testing.T) *env {
	e := newEnv(t)
	e.cfg.ReadinessStatus = "standby"
	e.rt.images[digest('a')].ready = "standby"
	e.withDB()
	e.publishUnsafe("v1.2.0", 'b', floor110)
	e.rt.images[digest('b')].ready = "standby"
	e.rt.images[digest('b')].migrates = false
	return e
}

// The standby installs a rollback-unsafe release the normal way (its
// database is a replica and its cloud runs no migrations), but only once
// the replicated names show the primary crossed the rollback floor.
func TestUnsafeStandbyFollowsThePrimary(t *testing.T) {
	for _, tc := range []struct {
		name string
		dbs  map[DBName]string // replicated next to the live database
		// installs: the standby installs v1.2.0; else it waits with code.
		installs bool
		code     string
		state    protocol.UpdateState
	}{
		{"primary not there yet", nil, false, codeStandbyWaits, protocol.UpdateStateAvailable},
		{"primary installs the release", map[DBName]string{snap120: "v1.0.0"}, true, "", protocol.UpdateStateUpToDate},
		{"primary crossed with a later one", map[DBName]string{snap140: "v1.2.0"}, true, "", protocol.UpdateStateUpToDate},
		{"primary crossed at the floor", map[DBName]string{"zeroaggro_pre_v1_1_0": "v1.0.0"}, true, "", protocol.UpdateStateUpToDate},
		{"snapshot below the floor", map[DBName]string{"zeroaggro_pre_v1_0_5": "v1.0.0"}, false, codeStandbyWaits, protocol.UpdateStateAvailable},
		{"crossing version failed", map[DBName]string{"zeroaggro_pre_v1_1_0": "v1.0.0", "zeroaggro_failed_v1_1_0": "v1.1.0"}, false, codeStandbyWaits, protocol.UpdateStateAvailable},
		{"cut name", map[DBName]string{SnapshotName(liveDB, "v1.2.0-edge.1.g"+strings.Repeat("a", 60)): "v1.0.0"}, false, codeStandbyWaits, protocol.UpdateStateAvailable},
		{"release failed on the primary", map[DBName]string{fail120: "v1.2.0"}, false, codeVersionFailed, protocol.UpdateStateRolledBack},
		// The primary swapped back without a result: not blamed, the
		// standby waits until the operator drops the kept database.
		{"release unverified on the primary", map[DBName]string{unver120: "v1.2.0"}, false, codeStandbyWaits, protocol.UpdateStateAvailable},
		{"release crossed, then unverified", map[DBName]string{snap120: "v1.0.0", unver120: "v1.2.0"}, false, codeStandbyWaits, protocol.UpdateStateAvailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := standbyEnv(t)
			maps.Copy(e.rt.db.dbs, tc.dbs)
			before := e.dbs()
			res := e.run()
			e.expect(res, OutcomeOK, tc.state, tc.code)
			if res.Installed != tc.installs || e.rt.count("stop") != 0 || e.rt.count("db snapshot")+e.rt.count("db swap")+e.rt.count("db drop") != 0 {
				t.Fatalf("installed %v, want %v; calls %v", res.Installed, tc.installs, e.rt.calls)
			}
			e.expectDBs(before)
			if tc.installs {
				e.expectRunning('b')
			} else {
				e.expectRunning('a')
			}
			if blamed := slices.Contains(e.state().FailedVersions, "v1.2.0"); blamed != (tc.code == codeVersionFailed) {
				t.Fatalf("blamed %v", blamed)
			}
			// A replicated blame is reported, as the primary's rollback.
			want := (*Rollback)(nil)
			if tc.code == codeVersionFailed {
				want = &Rollback{From: "v1.2.0", To: "v1.0.0", Reason: reasonPrimaryRolledBack, At: e.now.UTC()}
			}
			if !reflect.DeepEqual(res.LastRollback, want) {
				t.Fatalf("last rollback %+v, want %+v", res.LastRollback, want)
			}
			// The standby reports no failed database: the primary does.
			if len(res.FailedDatabases) != 0 {
				t.Fatalf("failed databases %v", res.FailedDatabases)
			}
		})
	}
}

func TestUnsafeStandbyNeedsTheDatabase(t *testing.T) {
	e := standbyEnv(t)
	e.cfg.Database, e.rp = nil, nil
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateAvailable, codeRollbackUnsafeUnconfigured)
	e.expectRunning('a')

	e = standbyEnv(t)
	e.rp.failDerived = errors.New("psql: connection refused")
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateAvailable, codeStandbyWaits)
	e.expectRunning('a')
}

// A standby that already runs a release the primary then rolled back
// switches back to the release it replaced, outside the window too; in
// notify mode, or without the previous release, it reports it.
func TestUnsafeStandbyRunsFailedVersion(t *testing.T) {
	installed := func(t *testing.T) *env {
		e := standbyEnv(t)
		e.rt.db.dbs[snap120] = "v1.0.0"
		e.expect(e.run(), OutcomeOK, protocol.UpdateStateUpToDate, "")
		e.expectRunning('b')
		if p := e.state().Previous; p == nil || p.Version != "v1.0.0" || p.Digest != digest('a') {
			t.Fatalf("previous %+v", p)
		}
		// The primary's v1.2.0 failed: it swapped back.
		e.rt.db.dbs[fail120] = e.rt.db.dbs[liveDB]
		delete(e.rt.db.dbs, snap120)
		w, _ := updatepolicy.ParseWindow("Sat 02:00-03:00 UTC")
		e.cfg.Window = w
		return e
	}

	e := installed(t)
	res := e.run()
	e.expect(res, OutcomeRolledBack, protocol.UpdateStateRolledBack, codeVersionFailed)
	e.expectRunning('a')
	if res.Status.CurrentVersion != "v1.0.0" || res.Status.RolledBackFrom != "v1.2.0" {
		t.Fatalf("status %+v", res.Status)
	}
	if st := e.state(); !slices.Equal(st.FailedVersions, []string{"v1.2.0"}) || st.Installed.Version != "v1.0.0" {
		t.Fatalf("state %+v", st)
	}
	if r := res.LastRollback; r == nil || r.From != "v1.2.0" || r.To != "v1.0.0" || r.Reason != reasonPrimaryRolledBack {
		t.Fatalf("last rollback %+v", r)
	}
	// It stays there: v1.2.0 is blamed.
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateRolledBack, codeVersionFailed)
	e.expectRunning('a')

	e = installed(t)
	e.cfg.Mode = protocol.UpdateModeNotify
	res = e.run()
	e.expect(res, OutcomeFailed, protocol.UpdateStateError, codeStandbyRunsFailed)
	e.expectRunning('b')
	if !slices.Equal(e.state().FailedVersions, []string{"v1.2.0"}) {
		t.Fatal("not blamed")
	}

	e = installed(t)
	st := e.state()
	st.Previous = nil
	if err := saveState(e.cfg.StateDir, st); err != nil {
		t.Fatal(err)
	}
	e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeStandbyRunsFailed)
	e.expectRunning('b')

	// The release it replaced failed too: switching to it would switch
	// away again next run, so the standby stays and reports it.
	for name, prevFailed := range map[string]func(e *env){
		"blamed here": func(e *env) {
			st := e.state()
			st.FailedVersions = append(st.FailedVersions, "v1.0.0")
			if err := saveState(e.cfg.StateDir, st); err != nil {
				t.Fatal(err)
			}
		},
		"failed on the primary": func(e *env) { e.rt.db.dbs[FailedName(liveDB, "v1.0.0")] = "v1.0.0" },
	} {
		e = installed(t)
		prevFailed(e)
		e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeStandbyRunsFailed)
		e.expectRunning('b')
		if n := e.rt.count("switch"); n != 1 {
			t.Fatalf("%s: switched to a failed release: %v", name, e.rt.calls)
		}
	}
}

// A standby that runs a release the primary swapped back from without a
// result (restored_unverified) switches back too, without blaming it,
// and waits for the primary.
func TestUnsafeStandbyRunsUnverifiedVersion(t *testing.T) {
	e := standbyEnv(t)
	e.rt.db.dbs[snap120] = "v1.0.0"
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateUpToDate, "")
	e.expectRunning('b')
	e.rt.db.dbs[unver120] = e.rt.db.dbs[liveDB]
	delete(e.rt.db.dbs, snap120)

	res := e.run()
	e.expect(res, OutcomeRolledBack, protocol.UpdateStateAvailable, codeStandbyWaits)
	e.expectRunning('a')
	if res.Status.CurrentVersion != "v1.0.0" || res.Status.AvailableVersion != "v1.2.0" {
		t.Fatalf("status %+v", res.Status)
	}
	if st := e.state(); len(st.FailedVersions) != 0 || st.LastRollback != nil {
		t.Fatalf("blamed: %+v", st)
	}
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateAvailable, codeStandbyWaits)
	e.expectRunning('a')
	// The operator drops the kept database; the primary installs again.
	delete(e.rt.db.dbs, unver120)
	e.rt.db.dbs[snap120] = "v1.0.0"
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateUpToDate, "")
	e.expectRunning('b')
}

// A run that cannot load state.json never writes it: the refused file
// stays as it was for the operator.
func TestUnsafeCorruptStateNotOverwritten(t *testing.T) {
	e := newEnv(t)
	e.withDB()
	e.rt.db.dbs[fail120] = "v1.2.0" // a kept database the run would record
	if err := updatestate.EnsureDir(e.cfg.StateDir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(e.cfg.StateDir, stateName)
	refused := []byte(`{"schema_version": 99, "component": "cloud", "failed_databases": []}` + "\n")
	if err := os.WriteFile(path, refused, 0o600); err != nil {
		t.Fatal(err)
	}
	e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeStateCorrupt)
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, refused) {
		t.Fatalf("state.json is now %q (%v)", got, err)
	}
	if n := e.rt.count("db derived"); n != 0 {
		t.Fatalf("listed the databases: %v", e.rt.dbCalls())
	}
}

func TestUnsafeSettleNeedsTheDatabaseSection(t *testing.T) {
	e := newEnv(t)
	e.withDB()
	e.publishUnsafe("v1.2.0", 'b', floor110)
	e.rt.crashAt = "switch"
	e.runCrash()

	saved, savedRP := e.cfg.Database, e.rp
	e.cfg.Database, e.rp = nil, nil
	e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeRollbackUnsafeUnconfigured)
	other := *saved
	other.Name = "other"
	e.cfg.Database, e.rp = &other, savedRP
	e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeStateCorrupt)
	if e.rt.count("switch") != 1 {
		t.Fatalf("settled without the right database: %v", e.rt.calls)
	}
	e.cfg.Database = saved
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateIdle, "")
	e.expectRunning('a')
	e.expectDBs(map[DBName]string{liveDB: "v1.0.0"})
}

// A run that dies at any step is settled by the next one, and the version
// that runs then always runs on the schema it knows; the migrated database
// is never lost.
func TestUnsafeCrashAtEachStepSettles(t *testing.T) {
	type want struct {
		outcome Outcome
		code    string
		running byte
		dbs     map[DBName]string
		blamed  bool
	}
	untouched := map[DBName]string{liveDB: "v1.0.0"}
	committed := map[DBName]string{liveDB: "v1.2.0", snap120: "v1.0.0"}
	swapped := map[DBName]string{liveDB: "v1.0.0", fail120: "v1.2.0"}
	for _, tc := range []struct {
		step    string
		healthy bool
		want    want
	}{
		// Before the new version runs: undone, nothing blamed, the snapshot
		// dropped; the next run installs again.
		{"stop", true, want{OutcomeOK, "", 'a', untouched, false}},
		{"stopped", true, want{OutcomeOK, "", 'a', untouched, false}},
		{"backup", true, want{OutcomeOK, "", 'a', untouched, false}},
		{"snapshot", true, want{OutcomeOK, "", 'a', untouched, false}},
		{"snapshotted", true, want{OutcomeOK, "", 'a', untouched, false}},
		{"switch", true, want{OutcomeOK, "", 'a', untouched, false}},
		// Switched: checked and committed...
		{"switched", true, want{OutcomeOK, "", 'b', committed, false}},
		{"ready", true, want{OutcomeOK, "", 'b', committed, false}},
		// ...or, when unhealthy, swapped back and blamed, wherever the run
		// died on the way.
		{"switched", false, want{OutcomeRolledBack, codeRolledBackRestored, 'a', swapped, true}},
		{"ready", false, want{OutcomeRolledBack, codeRolledBackRestored, 'a', swapped, true}},
		{"swapstop", false, want{OutcomeRolledBack, codeRolledBackRestored, 'a', swapped, true}},
		{"swap", false, want{OutcomeRolledBack, codeRolledBackRestored, 'a', swapped, true}},
		{"swapped", false, want{OutcomeRolledBack, codeRolledBackRestored, 'a', swapped, true}},
		{"restore", false, want{OutcomeRolledBack, codeRolledBackRestored, 'a', swapped, true}},
	} {
		// pruned: "docker image prune -a" between the crash and the settle
		// removed the previous version's image (nothing ran it after the
		// switch); the database commands get it back by digest.
		for _, pruned := range []bool{false, true} {
			name := tc.step
			if !tc.healthy {
				name += "/unhealthy"
			}
			if pruned {
				name += "/pruned"
			}
			t.Run(name, func(t *testing.T) {
				e := newEnv(t)
				rp := e.withDB()
				e.publishUnsafe("v1.2.0", 'b', floor110)
				if !tc.healthy {
					e.rt.images[digest('b')].ready = ""
				}
				e.rt.crashAt = tc.step
				e.runCrash()
				if pruned {
					e.rt.images[digest('a')].pulled = false
				}
				calls := []string{"swap", "drop", "stopcopy", "exists"}
				before := map[string]int{}
				for _, call := range calls {
					before[call] = len(rp.boundOf(call))
				}

				res := e.run()
				if res.Outcome != tc.want.outcome || res.Status.LastError != tc.want.code {
					t.Fatalf("settling run: %s %+v, want %s %q (calls %v)", res.Outcome, res.Status, tc.want.outcome, tc.want.code, e.rt.calls)
				}
				e.expectRunning(tc.want.running)
				e.expectDBs(tc.want.dbs)
				if e.pending() != nil {
					t.Fatal("pending.json left after settling")
				}
				if blamed := slices.Contains(e.state().FailedVersions, "v1.2.0"); blamed != tc.want.blamed {
					t.Fatalf("blamed %v, want %v", blamed, tc.want.blamed)
				}
				// Whatever the settle ran in the previous image ran as its
				// container's user and could pull it again.
				ranInPrevious := false
				for _, call := range calls {
					for _, img := range rp.boundOf(call)[before[call]:] {
						if img.ID != imageID('a') {
							continue
						}
						ranInPrevious = true
						if img.User != "user-a" || img.Ref.Digest() != digest('a') {
							t.Fatalf("%s ran in the previous image as %+v, want user-a and its digest", call, img)
						}
					}
				}
				if pruned && ranInPrevious && e.rt.count("db repull") == 0 {
					t.Fatalf("the settle ran database commands without the previous image: %v", e.rt.calls)
				}
				if tc.want.running == 'a' && !tc.want.blamed {
					// Not blamed, but the attempt died: the next attempt waits
					// (backoffRunDied)...
					if b := e.state().UnsafeBackoff; b == nil || b.Version != "v1.2.0" || b.Code != backoffRunDied {
						t.Fatalf("back-off %+v, want v1.2.0 %s", b, backoffRunDied)
					}
					e.expect(e.run(), OutcomeOK, protocol.UpdateStateDeferred, codeUnsafeBackoff)
					e.expectRunning('a')
					// ...then installs it, with nothing left in its way.
					e.now = e.now.Add(unsafeBackoffPeriod + time.Minute)
					e.expect(e.run(), OutcomeOK, protocol.UpdateStateUpToDate, "")
					e.expectRunning('b')
					e.expectDBs(committed)
				}
			})
		}
	}
}

// A run killed during the copy (phase stop) may leave the server copying:
// the settle ends that copy before it drops the snapshot, so the drop does
// not fail on it and no late copy is left in the way.
func TestUnsafeSettleStopEndsTheCopy(t *testing.T) {
	e := newEnv(t)
	e.withDB()
	e.publishUnsafe("v1.2.0", 'b', floor110)
	e.rt.crashAt = "snapshot"
	e.runCrash()
	e.rt.calls = nil
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateIdle, "")
	calls := e.rt.dbCalls()
	stop := slices.Index(calls, "db stopcopy")
	drop := slices.Index(calls, "db drop "+string(snap120))
	if stop < 0 || drop < 0 || stop > drop {
		t.Fatalf("db calls %v, want stopcopy before the drop", calls)
	}
}

// A run that died after the new version may have run, followed by an
// operator who removed the container (or started the previous image
// again), never gets the previous version on the migrated database and
// never loses the snapshot: the settle swaps back without blaming the
// version, and keeps the other database for the operator to check.
func TestUnsafeSettleWithoutEvidenceSwapsBack(t *testing.T) {
	unverified := map[DBName]string{liveDB: "v1.0.0", unver120: "v1.2.0"}
	for _, tc := range []struct {
		name  string
		crash string
		// after changes the service after the crash, before the settle.
		after   func(e *env)
		outcome Outcome
		code    string
		dbs     map[DBName]string
		running bool
	}{
		{"health check, container removed", "ready", func(e *env) { e.rt.container = nil },
			OutcomeFailed, codeRestoredUnverified, unverified, true},
		{"health check, previous image started", "ready", func(e *env) { e.rt.start(digest('a')) },
			OutcomeFailed, codeRestoredUnverified, unverified, true},
		{"switched, container removed", "switched", func(e *env) { e.rt.container = nil },
			OutcomeFailed, codeRestoredUnverified, unverified, true},
		// The snapshot is gone too: no previous version on the migrated
		// database, the service stays stopped.
		{"health check, container and snapshot removed", "ready", func(e *env) { e.rt.container = nil; delete(e.rt.db.dbs, snap120) },
			OutcomeFailed, codeSwapFailed, map[DBName]string{liveDB: "v1.2.0"}, false},
		// Phase stop, but the new image runs: something else started it.
		{"snapshot copied, new image started", "snapshotted", func(e *env) { e.rt.start(digest('b')) },
			OutcomeFailed, codeRestoredUnverified, unverified, true},
		{"backup, new image started", "backup", func(e *env) { e.rt.start(digest('b')) },
			OutcomeFailed, codeSwapFailed, map[DBName]string{liveDB: "v1.2.0"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.withDB()
			e.publishUnsafe("v1.2.0", 'b', floor110)
			e.rt.crashAt = tc.crash
			e.runCrash()
			tc.after(e)

			res := e.run()
			e.expect(res, tc.outcome, protocol.UpdateStateError, tc.code)
			e.expectDBs(tc.dbs)
			if slices.Contains(e.state().FailedVersions, "v1.2.0") {
				t.Fatal("blamed without evidence")
			}
			if e.rt.count("db drop") != 0 {
				t.Fatalf("dropped a database: %v", e.rt.dbCalls())
			}
			if !tc.running {
				if c := e.rt.container; c != nil && c.Running {
					t.Fatalf("the service runs %s on the migrated database", c.ImageID)
				}
				if p := e.pending(); p == nil || p.Unsafe.Phase != phaseSwap || !p.Unsafe.Unverified {
					t.Fatalf("pending %+v", p)
				}
				return
			}
			e.expectRunning('a')
			if res.Status.CurrentVersion != "v1.0.0" || res.Status.RolledBackFrom != "v1.2.0" {
				t.Fatalf("status %+v", res.Status)
			}
			if !slices.Equal(res.FailedDatabases, []DBName{unver120}) {
				t.Fatalf("failed databases %v", res.FailedDatabases)
			}
			if e.pending() != nil {
				t.Fatal("pending.json left")
			}
			// Not blamed, but the kept database is in the way until the
			// operator checks and drops it.
			e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeSnapshotExists)
			e.expectRunning('a')
			delete(e.rt.db.dbs, unver120)
			e.expect(e.run(), OutcomeOK, protocol.UpdateStateUpToDate, "")
			e.expectRunning('b')
			e.expectDBs(map[DBName]string{liveDB: "v1.2.0", snap120: "v1.0.0"})
		})
	}
}

// An unverified swap back that dies on the way is finished by the next
// run, still without blame.
func TestUnsafeUnverifiedSwapCrashSettles(t *testing.T) {
	for _, step := range []string{"swapstop", "swap", "swapped", "restore"} {
		t.Run(step, func(t *testing.T) {
			e := newEnv(t)
			e.withDB()
			e.publishUnsafe("v1.2.0", 'b', floor110)
			e.rt.crashAt = "ready"
			e.runCrash()
			e.rt.container = nil
			e.rt.crashAt = step
			e.runCrash()
			e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeRestoredUnverified)
			e.expectRunning('a')
			e.expectDBs(map[DBName]string{liveDB: "v1.0.0", unver120: "v1.2.0"})
			if st := e.state(); len(st.FailedVersions) != 0 || st.LastRollback != nil {
				t.Fatalf("blamed: %+v", st)
			}
		})
	}
}

// An undo whose restore recreates the container with the previous image
// and then fails keeps its evidence that the new version never ran (phase
// stop): the next run undoes again, and never swaps back a database the
// new version never touched, whether the snapshot was dropped or not.
func TestUnsafeUndoRestoreFailureKeepsEvidence(t *testing.T) {
	for _, tc := range []struct {
		name string
		// noEffect: the install's switch has no effect (switch_no_effect);
		// otherwise the run dies before it (settled as never ran).
		noEffect  bool
		dropFails bool
	}{
		{"settle, drop ok", false, false},
		{"settle, drop fails", false, true},
		{"switch no effect, drop ok", true, false},
		{"switch no effect, drop fails", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			rp := e.withDB()
			e.publishUnsafe("v1.2.0", 'b', floor110)
			// The restore's switch recreates the container (Compose, the
			// image now named by digest), which then does not start.
			restoreFails := func() {
				e.rt.mu.Lock()
				defer e.rt.mu.Unlock()
				e.rt.start(digest('a'))
				e.rt.container.Running = false
				e.rt.failSwitch = errors.New("compose up: container failed to start")
			}
			if tc.dropFails {
				rp.failDrop = errors.New("drop: connection reset")
			}
			if tc.noEffect {
				e.rt.noEffect = true
				e.rt.onSwitch = func() {
					if e.rt.switches == 1 {
						restoreFails()
					}
				}
				e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeRollbackFailed)
				e.rt.noEffect = false
			} else {
				e.rt.crashAt = "switch"
				e.runCrash()
				e.rt.onSwitch = restoreFails
				e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeRollbackFailed)
			}
			if p := e.pending(); p == nil || p.Unsafe.Phase != phaseStop {
				t.Fatalf("pending after the failed restore: %+v", p)
			}
			e.rt.onSwitch, rp.failDrop = nil, nil

			e.run()
			if n := e.rt.count("db swap"); n != 0 {
				t.Fatalf("swapped a database the new version never touched: %v", e.rt.dbCalls())
			}
			e.expectRunning('a')
			e.expectDBs(map[DBName]string{liveDB: "v1.0.0"})
			if e.pending() != nil {
				t.Fatal("pending.json left")
			}
			if st := e.state(); len(st.FailedVersions) != 0 || len(st.FailedDatabases) != 0 {
				t.Fatalf("blamed or kept: %+v", st)
			}
		})
	}
}

// Settling a swap twice never renames twice: the names decide.
func TestUnsafeSwapIdempotent(t *testing.T) {
	e := newEnv(t)
	e.withDB()
	e.publishUnsafe("v1.2.0", 'b', floor110)
	e.rt.images[digest('b')].ready = ""
	e.rt.crashAt = "swapped"
	e.runCrash()
	if p := e.pending(); p == nil || p.Unsafe.Phase != phaseSwap {
		t.Fatalf("pending %+v", p)
	}
	e.expect(e.run(), OutcomeRolledBack, protocol.UpdateStateRolledBack, codeRolledBackRestored)
	if n := e.rt.count("db swap"); n != 1 {
		t.Fatalf("%d swaps: %v", n, e.rt.dbCalls())
	}
	e.expectDBs(map[DBName]string{liveDB: "v1.0.0", fail120: "v1.2.0"})
}

func TestPendingUnsafeValidation(t *testing.T) {
	e := newEnv(t)
	base := pendingFile{
		Repository: testRepo, FromVersion: "v1.0.0", FromDigest: digest('a'), FromImageID: imageID('a'),
		ToVersion: "v1.2.0", ToDigest: digest('b'), ToImageID: imageID('b'),
		ExpectStatus: "ok", StartedAt: time.Unix(1, 0).UTC(),
	}
	rec := unsafeRecord{Phase: phaseSnapshotted, Database: liveDB, Snapshot: snap120, Failed: fail120}
	if err := updatestate.EnsureDir(e.cfg.StateDir); err != nil {
		t.Fatal(err)
	}
	p := base
	p.Unsafe = &rec
	if err := savePending(e.cfg.StateDir, p); err != nil {
		t.Fatal(err)
	}
	got := e.pending()
	if got.SchemaVersion != pendingSchemaUnsafe || *got.Unsafe != rec {
		t.Fatalf("pending %+v", got)
	}
	for name, mod := range map[string]func(p *pendingFile){
		"schema 1 with unsafe":      func(p *pendingFile) { p.SchemaVersion = schemaVersion },
		"schema 2 without unsafe":   func(p *pendingFile) { p.Unsafe = nil },
		"phase":                     func(p *pendingFile) { p.Unsafe.Phase = "done" },
		"snapshot name":             func(p *pendingFile) { p.Unsafe.Snapshot = "zeroaggro_pre_v9_9_9" },
		"failed name":               func(p *pendingFile) { p.Unsafe.Failed = liveDB },
		"unverified, failed name":   func(p *pendingFile) { p.Unsafe.Unverified = true },
		"verified, unverified name": func(p *pendingFile) { p.Unsafe.Failed = unver120 },
		"invalid name":              func(p *pendingFile) { p.Unsafe.Database = `zeroaggro"; DROP` },
	} {
		q := base
		r := rec
		q.SchemaVersion, q.Unsafe = pendingSchemaUnsafe, &r
		mod(&q)
		if err := q.validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	unv := rec
	unv.Unverified, unv.Failed = true, unver120
	q := base
	q.SchemaVersion, q.Unsafe = pendingSchemaUnsafe, &unv
	if err := q.validate(); err != nil {
		t.Fatalf("unverified record refused: %v", err)
	}
	// A plain pending record is still schema 1.
	if err := savePending(e.cfg.StateDir, base); err != nil {
		t.Fatal(err)
	}
	if got := e.pending(); got.SchemaVersion != schemaVersion || got.Unsafe != nil {
		t.Fatalf("pending %+v", got)
	}
}

func TestDatabaseNames(t *testing.T) {
	if got := SnapshotName(liveDB, "v1.2.0"); got != snap120 {
		t.Fatalf("SnapshotName %s", got)
	}
	if got := FailedName(liveDB, "v1.2.0-rc.1"); got != "zeroaggro_failed_v1_2_0_rc_1" {
		t.Fatalf("FailedName %s", got)
	}
	long := DBName(strings.Repeat("z", maxLiveDBName))
	a, b := SnapshotName(long, "v1.2.0-rc.1+"+strings.Repeat("x", 40)), SnapshotName(long, "v1.2.0-rc.1+"+strings.Repeat("x", 39)+"y")
	if !a.Valid() || !b.Valid() || a == b || len(a) != maxDBName {
		t.Fatalf("long names %q %q", a, b)
	}
	if !IsSnapshotOf(a, long) || IsSnapshotOf(FailedName(long, "v1.2.0"), long) || IsSnapshotOf(long, long) || IsSnapshotOf("other_pre_v1", liveDB) {
		t.Fatal("IsSnapshotOf")
	}
	for _, n := range []DBName{"", "Zeroaggro", "1db", "zero-aggro", `a"b`, DBName(strings.Repeat("a", 64))} {
		if n.Valid() {
			t.Errorf("%q valid", n)
		}
	}
	if err := checkNames(liveDB, liveDB); err == nil {
		t.Fatal("duplicate names accepted")
	}
}

func TestVersionOf(t *testing.T) {
	edge := "v1.2.0-edge.15.gabc1234"
	for _, tc := range []struct {
		name    DBName
		infix   string
		version string // "" when it must not read back
	}{
		{snap120, snapshotInfix, "v1.2.0"},
		{fail120, failedInfix, "v1.2.0"},
		{SnapshotName(liveDB, edge), snapshotInfix, edge},
		{FailedName(liveDB, edge), failedInfix, edge},
		{SnapshotName(liveDB, "v10.20.300"), snapshotInfix, "v10.20.300"},
		{fail120, snapshotInfix, ""},
		{"zeroaggro_pre_", snapshotInfix, ""},
		{"zeroaggro_pre_v1_2", snapshotInfix, ""},
		{"zeroaggro_pre_v01_2_0", snapshotInfix, ""}, // leading zero: no release derives it
		{"zeroaggro_pre_1_2_0", snapshotInfix, ""},
		{"zeroaggro_pre_v1_2_0_", snapshotInfix, ""},
		{"zeroaggro_pre_v1_2_0_edge__1", snapshotInfix, ""},
		{"other_pre_v1_2_0", snapshotInfix, ""},
		{SnapshotName(DBName(strings.Repeat("z", maxLiveDBName)), "v1.2.0-edge.1.g"+strings.Repeat("a", 40)), snapshotInfix, ""},
	} {
		live := liveDB
		if strings.HasPrefix(string(tc.name), "zzz") {
			live = DBName(strings.Repeat("z", maxLiveDBName))
		}
		_, got, ok := versionOf(tc.name, live, tc.infix)
		if ok != (tc.version != "") || got != tc.version {
			t.Errorf("versionOf(%s, %q) = %q %v, want %q", tc.name, tc.infix, got, ok, tc.version)
		}
	}
}

// An attempt that failed with the service stopped is not repeated for a
// day (or until -clear-backoff), so a failing snapshot does not cost an
// outage on every run.
func TestUnsafeBackoff(t *testing.T) {
	e := newEnv(t)
	rp := e.withDB()
	e.publishUnsafe("v1.2.0", 'b', floor110)
	rp.failSnapshot = errors.New("No space left on device")
	e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeSnapshotFailed)
	if b := e.state().UnsafeBackoff; b == nil || b.Version != "v1.2.0" || b.Code != codeSnapshotFailed || !b.At.Equal(e.now.UTC()) {
		t.Fatalf("backoff %+v", b)
	}
	stops := e.rt.count("stop")
	rp.failSnapshot = nil

	// Within the day: no stop, no snapshot.
	e.now = e.now.Add(unsafeBackoffPeriod - time.Minute)
	res := e.run()
	e.expect(res, OutcomeOK, protocol.UpdateStateDeferred, codeUnsafeBackoff)
	if e.rt.count("stop") != stops || res.Status.AvailableVersion != "v1.2.0" {
		t.Fatalf("tried within the day: %v", e.rt.calls)
	}
	// -clear-backoff: the next run tries again, and a healthy install
	// leaves no wait.
	if v, err := ClearBackoff(e.cfg); err != nil || v != "v1.2.0" {
		t.Fatalf("ClearBackoff = %q, %v", v, err)
	}
	if v, err := ClearBackoff(e.cfg); err != nil || v != "" {
		t.Fatalf("second ClearBackoff = %q, %v", v, err)
	}
	// It waits for a run that holds the lock ("-clear-backoff &&
	// systemctl start"), for a while.
	lock := filepath.Join(e.cfg.StateDir, lockName)
	held, release := make(chan struct{}), make(chan struct{})
	go func() {
		_ = updatestate.WithLock(lock, 0, func() error { close(held); <-release; return nil })
	}()
	<-held
	if _, err := clearBackoff(e.cfg, 0); !errors.Is(err, updatestate.ErrLocked) {
		t.Fatalf("clearBackoff without a wait under a held lock: %v", err)
	}
	time.AfterFunc(300*time.Millisecond, func() { close(release) })
	if _, err := clearBackoff(e.cfg, 10*time.Second); err != nil {
		t.Fatalf("clearBackoff did not wait for the lock: %v", err)
	}
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateUpToDate, "")
	e.expectRunning('b')
	if e.state().UnsafeBackoff != nil {
		t.Fatal("backoff left after a healthy install")
	}
}

func TestUnsafeBackoffExpires(t *testing.T) {
	e := newEnv(t)
	rp := e.withDB()
	e.publishUnsafe("v1.2.0", 'b', floor110)
	e.rt.failBackup = errors.New("pg_dump failed")
	e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeBackupFailed)
	e.rt.failBackup = nil
	// Another release is not held back by this one's wait.
	e.publishUnsafe("v1.4.0", 'c', "v1.3.0")
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateUpToDate, "")
	e.expectRunning('c')
	_ = rp

	// The day is over: the same release is tried again.
	e = newEnv(t)
	rp = e.withDB()
	e.publishUnsafe("v1.2.0", 'b', floor110)
	rp.otherSession = true
	e.expect(e.run(), OutcomeFailed, protocol.UpdateStateError, codeSnapshotFailed)
	rp.otherSession = false
	e.now = e.now.Add(unsafeBackoffPeriod)
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateUpToDate, "")
	e.expectRunning('b')
}

// No wait when nothing was stopped, the run was stopped, or the version is
// blamed anyway.
func TestUnsafeNoBackoff(t *testing.T) {
	for name, set := range map[string]func(e *env, rp *fakeRollbackPoint){
		"no disk space": func(_ *env, rp *fakeRollbackPoint) { rp.free = rp.size },
		"pull fails":    func(e *env, _ *fakeRollbackPoint) { e.rt.failPull = errors.New("registry down") },
		"unhealthy":     func(e *env, _ *fakeRollbackPoint) { e.rt.images[digest('b')].ready = "" },
		"swap failed": func(e *env, rp *fakeRollbackPoint) {
			e.rt.images[digest('b')].ready = ""
			rp.failSwap = errors.New("psql down")
		},
		"stopped (SIGTERM)": nil,
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			rp := e.withDB()
			e.publishUnsafe("v1.2.0", 'b', floor110)
			if set != nil {
				set(e, rp)
			} else {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				e.ctx = ctx
				e.rt.onBackup = cancel
			}
			e.run()
			if b := e.state().UnsafeBackoff; b != nil {
				t.Fatalf("backoff %+v", b)
			}
		})
	}
}

// Failed databases are found by name each run: one whose record was lost,
// or that came with a database from another host, is reported; the
// standby reports none.
func TestUnsafeFailedDatabasesFoundByName(t *testing.T) {
	e := newEnv(t)
	rp := e.withDB()
	e.publish("v1.0.1", 'b')
	other := FailedName(liveDB, "v0.9.0")
	e.rt.db.dbs[other] = "v0.9.0"
	e.rt.db.dbs["zeroaggro_failedx"] = "x" // not a failed-database name
	res := e.run()
	if !slices.Equal(res.FailedDatabases, []DBName{other}) || !slices.Equal(e.state().FailedDatabases, []DBName{other}) {
		t.Fatalf("failed databases %v, state %v", res.FailedDatabases, e.state().FailedDatabases)
	}
	// Cannot list: the recorded ones are still reported.
	rp.failDerived = errors.New("psql: timeout")
	if res := e.run(); !slices.Equal(res.FailedDatabases, []DBName{other}) {
		t.Fatalf("failed databases %v while unchecked", res.FailedDatabases)
	}
	rp.failDerived = nil
	delete(e.rt.db.dbs, other)
	if res := e.run(); len(res.FailedDatabases) != 0 {
		t.Fatalf("a dropped failed database is still reported: %v", res.FailedDatabases)
	}

	// The record of a swap is lost (state.json not writable then): found
	// all the same.
	e = newEnv(t)
	e.withDB()
	e.publishUnsafe("v1.2.0", 'b', floor110)
	e.rt.images[digest('b')].ready = ""
	e.run()
	st := e.state()
	st.FailedDatabases = nil
	if err := saveState(e.cfg.StateDir, st); err != nil {
		t.Fatal(err)
	}
	if res := e.run(); !slices.Equal(res.FailedDatabases, []DBName{fail120}) {
		t.Fatalf("failed databases %v", res.FailedDatabases)
	}

	e = standbyEnv(t)
	e.rt.db.dbs[other] = "v0.9.0"
	if res := e.run(); len(res.FailedDatabases) != 0 {
		t.Fatalf("the standby reports %v", res.FailedDatabases)
	}

	// A host rebuilt as the standby forgets the ones it recorded as the
	// primary: the primary reports them now.
	e = standbyEnv(t)
	e.rt.db.dbs[other] = "v0.9.0"
	if err := updatestate.EnsureDir(e.cfg.StateDir); err != nil {
		t.Fatal(err)
	}
	if err := saveState(e.cfg.StateDir, stateFile{Component: e.cfg.Component, FailedDatabases: []DBName{other}}); err != nil {
		t.Fatal(err)
	}
	if res := e.run(); len(res.FailedDatabases) != 0 || len(e.state().FailedDatabases) != 0 {
		t.Fatalf("the standby reports %v, records %v", res.FailedDatabases, e.state().FailedDatabases)
	}
}
