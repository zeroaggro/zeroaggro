package relaydb

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// newLive creates a WAL database at dir/relay.db with rows rows in t and
// closes it (checkpointed, no -wal left).
func newLive(t *testing.T, dir string, rows int) DB {
	t.Helper()
	d, err := New(filepath.Join(dir, "relay.db"))
	if err != nil {
		t.Fatal(err)
	}
	db := openWAL(t, d.Path)
	if _, err := db.Exec("CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT)"); err != nil {
		t.Fatal(err)
	}
	insert(t, db, rows)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(d.Path, 0o640); err != nil {
		t.Fatal(err)
	}
	return d
}

func openWAL(t *testing.T, p string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", p+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(1000)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	return db
}

func insert(t *testing.T, db *sql.DB, rows int) {
	t.Helper()
	for range rows {
		if _, err := db.Exec("INSERT INTO t (v) VALUES ('x')"); err != nil {
			t.Fatal(err)
		}
	}
}

// count opens p (replaying its own -wal, if any) and counts the rows of t.
func count(t *testing.T, p string) int {
	t.Helper()
	db, err := sql.Open("sqlite", p+"?_pragma=busy_timeout(1000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM t").Scan(&n); err != nil {
		t.Fatalf("count %s: %v", p, err)
	}
	return n
}

func mustExist(t *testing.T, want bool, paths ...string) {
	t.Helper()
	for _, p := range paths {
		ok, err := exists(p)
		if err != nil {
			t.Fatal(err)
		}
		if ok != want {
			t.Errorf("%s exists: %v, want %v", filepath.Base(p), ok, want)
		}
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	in, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(to)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

const (
	pre    = Name("pre_v1_2_0")
	failed = Name("failed_v1_2_0")
)

// hotSwapDir sets up a directory as a crash leaves it: relay.db with 10
// checkpointed rows, its snapshot pre_v1_2_0 of those, and 5 more rows only
// in relay.db-wal (with its -shm), never checkpointed.
func hotSwapDir(t *testing.T) DB {
	t.Helper()
	src := newLive(t, t.TempDir(), 10)
	if err := src.Snapshot(context.Background(), pre); err != nil {
		t.Fatal(err)
	}
	db := openWAL(t, src.Path)
	if _, err := db.Exec("PRAGMA wal_autocheckpoint=0"); err != nil {
		t.Fatal(err)
	}
	insert(t, db, 5)
	dir := t.TempDir()
	for _, f := range []string{"relay.db", "relay.db-wal", "relay.db-shm", "relay.db." + string(pre)} {
		copyFile(t, filepath.Join(src.dir(), f), filepath.Join(dir, f))
	}
	db.Close()
	d, _ := New(filepath.Join(dir, "relay.db"))
	// Not opened here: the last connection to close would checkpoint the
	// log into relay.db and remove it.
	mustExist(t, true, d.Path+"-wal", d.Path+"-shm")
	return d
}

func TestParseName(t *testing.T) {
	for _, s := range []string{"live", "pre_v1_2_0", "failed_v1_2_0_edge_3_gabc1234", "unverified_v2_0_0"} {
		if _, err := ParseName(s); err != nil {
			t.Errorf("ParseName(%q): %v", s, err)
		}
	}
	for _, s := range []string{"", "relay", "pre_", "pre_V1", "pre_v1.2", "../pre_v1", "pre_v1/x", "swap", "pre_v1-wal",
		"pre_" + string(make([]byte, 58))} {
		if _, err := ParseName(s); err == nil {
			t.Errorf("ParseName(%q) accepted", s)
		}
	}
}

func TestNewRefusesRelativeAndDSNPaths(t *testing.T) {
	for _, p := range []string{"relay.db", "/var/lib/x/../relay.db", "/var/lib/relay.db?mode=ro", "/var/lib/relay#.db"} {
		if runtime.GOOS == "windows" && p[0] == '/' {
			continue
		}
		if _, err := New(p); err == nil {
			t.Errorf("New(%q) accepted", p)
		}
	}
}

func TestSnapshotCopiesCheckedWithModeAndRefusesExisting(t *testing.T) {
	d := newLive(t, t.TempDir(), 10)
	ctx := context.Background()
	if err := d.Snapshot(ctx, pre); err != nil {
		t.Fatal(err)
	}
	if n := count(t, d.File(pre)); n != 10 {
		t.Errorf("snapshot has %d rows, want 10", n)
	}
	mustExist(t, false, d.partial(pre), d.File(pre)+"-wal", d.File(pre)+"-journal")
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(d.File(pre))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o640 {
			t.Errorf("snapshot mode %v, want the live file's 0640", fi.Mode().Perm())
		}
	}
	if err := d.Snapshot(ctx, pre); !errors.Is(err, ErrExists) {
		t.Errorf("second snapshot: %v, want ErrExists", err)
	}
	if err := d.Snapshot(ctx, failed); err == nil {
		t.Error("a snapshot under a failed_ name was accepted")
	}
}

func TestSnapshotRemovesAnEarlierPartialFile(t *testing.T) {
	d := newLive(t, t.TempDir(), 3)
	if err := os.WriteFile(d.partial(pre), []byte("half a copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.Snapshot(context.Background(), pre); err != nil {
		t.Fatal(err)
	}
	if n := count(t, d.File(pre)); n != 3 {
		t.Errorf("snapshot has %d rows, want 3", n)
	}
}

func TestSnapshotRefusesADatabaseInUse(t *testing.T) {
	d := newLive(t, t.TempDir(), 3)
	db := openWAL(t, d.Path)
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRow("SELECT COUNT(*) FROM t").Scan(&n); err != nil {
		t.Fatal(err)
	}
	// A reader pins the WAL, so the checkpoint is busy only with frames in
	// it: write some from a second connection.
	w := openWAL(t, d.Path)
	defer w.Close()
	if _, err := w.Exec("PRAGMA wal_autocheckpoint=0"); err != nil {
		t.Fatal(err)
	}
	insert(t, w, 1)
	if err := d.Snapshot(context.Background(), pre); err == nil {
		t.Fatal("a snapshot of a database with an open reader succeeded")
	}
	mustExist(t, false, d.File(pre), d.partial(pre))
}

// An idle connection (open, nothing in flight) is no busy checkpoint, but
// it could write right after the copy: the snapshot's exclusive lock
// refuses it.
func TestSnapshotRefusesAnIdleConnection(t *testing.T) {
	d := newLive(t, t.TempDir(), 3)
	db := openWAL(t, d.Path)
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM t").Scan(&n); err != nil {
		t.Fatal(err)
	}
	err := d.Snapshot(context.Background(), pre)
	if err == nil || !strings.Contains(err.Error(), "lock the live database") {
		t.Fatalf("snapshot with an idle connection open: %v", err)
	}
	mustExist(t, false, d.File(pre), d.partial(pre))
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := d.Snapshot(context.Background(), pre); err != nil {
		t.Fatal(err)
	}
	if n := count(t, d.File(pre)); n != 3 {
		t.Fatalf("snapshot has %d rows", n)
	}
}

func TestSwapMovesTheHotWALWithTheFailedDatabase(t *testing.T) {
	d := hotSwapDir(t)
	if err := d.Swap(context.Background(), failed, pre); err != nil {
		t.Fatal(err)
	}
	checkSwapped(t, d)
}

// checkSwapped checks the end state of the hot swap: the snapshot's 10
// rows live, without any side file the failed database's log could have
// left; the failed database with its -wal and 15 rows.
func checkSwapped(t *testing.T, d DB) {
	t.Helper()
	mustExist(t, false, d.File(pre), d.journal(), d.Path+"-wal", d.Path+"-shm", d.Path+"-journal")
	mustExist(t, true, d.Path, d.File(failed), d.File(failed)+"-wal")
	if n := count(t, d.Path); n != 10 {
		t.Errorf("the live database has %d rows, want the snapshot's 10", n)
	}
	if n := count(t, d.File(failed)); n != 15 {
		t.Errorf("the failed database has %d rows, want 15 (its -wal replayed)", n)
	}
	ex, err := d.Exists(false, Live, pre, failed)
	if err != nil {
		t.Fatal(err)
	}
	if !ex[Live] || ex[pre] || !ex[failed] {
		t.Errorf("Exists after the swap: %v", ex)
	}
}

// TestRecoverFinishesASwapCutOffAfterEachStep crashes the swap after every
// step: Exists with recover finishes it, and the logs end up with their
// own databases.
func TestRecoverFinishesASwapCutOffAfterEachStep(t *testing.T) {
	steps := []func(d DB){
		func(DB) {}, // only the journal
		func(d DB) { os.Remove(d.Path + "-shm") },
		func(d DB) { os.Rename(d.Path+"-wal", d.File(failed)+"-wal") },
		func(d DB) { os.Rename(d.Path, d.File(failed)) },
		func(d DB) { os.Rename(d.File(pre), d.Path) },
	}
	for k := range steps {
		t.Run(string(rune('0'+k)), func(t *testing.T) {
			d := hotSwapDir(t)
			writeJournal(t, d)
			for _, s := range steps[:k+1] {
				s(d)
			}
			if _, err := d.Exists(false, Live); !errors.Is(err, ErrSwapPending) {
				t.Errorf("Exists without recover: %v, want ErrSwapPending", err)
			}
			if _, err := d.List(); !errors.Is(err, ErrSwapPending) {
				t.Errorf("List: %v, want ErrSwapPending", err)
			}
			if err := d.Snapshot(context.Background(), "pre_v9_0_0"); !errors.Is(err, ErrSwapPending) {
				t.Errorf("Snapshot: %v, want ErrSwapPending", err)
			}
			ex, err := d.Exists(true, Live, pre, failed)
			if err != nil {
				t.Fatal(err)
			}
			if !ex[Live] || ex[pre] || !ex[failed] {
				t.Errorf("Exists after recover: %v", ex)
			}
			checkSwapped(t, d)
		})
	}
}

func writeJournal(t *testing.T, d DB) {
	t.Helper()
	if err := os.WriteFile(d.journal(), []byte(`{"failed":"failed_v1_2_0","snapshot":"pre_v1_2_0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestRecoverRefusesAStaleLogAtTheLiveName: after step 3 (no live file)
// something left a -wal or -shm with the live name, or created a new live
// database (a relay started meanwhile). Putting the snapshot in place would
// replay that log into it, or drop the new file: recover refuses and
// renames nothing.
func TestRecoverRefusesAStaleLogAtTheLiveName(t *testing.T) {
	for _, stale := range []string{"-wal", "-shm", "-journal", ""} {
		t.Run("live"+stale, func(t *testing.T) {
			d := hotSwapDir(t)
			writeJournal(t, d)
			os.Remove(d.Path + "-shm")
			os.Rename(d.Path+"-wal", d.File(failed)+"-wal")
			os.Rename(d.Path, d.File(failed))
			if err := os.WriteFile(d.Path+stale, []byte("stale"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := d.Recover(); err == nil {
				t.Fatal("recover put the snapshot in place next to a stale file")
			}
			mustExist(t, true, d.File(pre), d.File(failed), d.journal())
		})
	}
}

func TestRecoverRefusesTwoLogs(t *testing.T) {
	d := hotSwapDir(t)
	writeJournal(t, d)
	copyFile(t, d.Path+"-wal", d.File(failed)+"-wal")
	if _, err := d.Recover(); err == nil {
		t.Fatal("recover with both -wal files succeeded")
	}
	mustExist(t, true, d.Path, d.Path+"-wal", d.File(pre))
	mustExist(t, false, d.File(failed))
}

func TestSwapRefusesBeforeTheJournal(t *testing.T) {
	ctx := context.Background()
	cases := map[string]func(d DB){
		"failed exists":     func(d DB) { copyFile(t, d.Path, d.File(failed)) },
		"failed wal exists": func(d DB) { os.WriteFile(d.File(failed)+"-wal", nil, 0o600) },
		"snapshot opened":   func(d DB) { os.WriteFile(d.File(pre)+"-wal", nil, 0o600) },
		"no snapshot":       func(d DB) { os.Remove(d.File(pre)) },
		"bad snapshot":      func(d DB) { os.WriteFile(d.File(pre), []byte("not sqlite"), 0o600) },
		"no live":           func(d DB) { os.Rename(d.Path, d.Path+".gone") },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			d := newLive(t, t.TempDir(), 2)
			if err := d.Snapshot(ctx, pre); err != nil {
				t.Fatal(err)
			}
			setup(d)
			if err := d.Swap(ctx, failed, pre); err == nil {
				t.Fatal("swap succeeded")
			}
			mustExist(t, false, d.journal())
		})
	}
	d := newLive(t, t.TempDir(), 2)
	if err := d.Swap(ctx, pre, pre); err == nil {
		t.Error("swap with a pre_ name as the failed one succeeded")
	}
}

func TestListAndDrop(t *testing.T) {
	d := newLive(t, t.TempDir(), 1)
	for _, f := range []string{"relay.db.pre_v1_0_0", "relay.db.failed_v1_1_0", "relay.db.unverified_v1_2_0",
		"relay.db.pre_v1_0_0-wal", "relay.db.pre_v2_0_0.partial", "relay.db.swapx", "other.db.pre_v1_0_0", "relay-20260101T000000Z.db"} {
		if err := os.WriteFile(filepath.Join(d.dir(), f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := d.List()
	if err != nil {
		t.Fatal(err)
	}
	if want := []Name{"failed_v1_1_0", "pre_v1_0_0", "unverified_v1_2_0"}; !slices.Equal(got, want) {
		t.Errorf("List = %v, want %v", got, want)
	}
	for _, n := range []Name{Live, "failed_v1_1_0", "unverified_v1_2_0"} {
		if err := d.Drop(n); err == nil {
			t.Errorf("Drop(%s) accepted", n)
		}
	}
	if err := d.Drop("pre_v1_0_0"); err != nil {
		t.Fatal(err)
	}
	mustExist(t, false, d.File("pre_v1_0_0"), d.File("pre_v1_0_0")+"-wal")
	mustExist(t, true, d.Path, d.File("failed_v1_1_0"))
	if err := d.Drop("pre_v1_0_0"); err != nil {
		t.Errorf("dropping a missing snapshot: %v", err)
	}
}

func TestSpace(t *testing.T) {
	d := newLive(t, t.TempDir(), 1)
	sp, err := d.Space()
	if err != nil {
		t.Fatal(err)
	}
	if sp.Database <= 0 || sp.Free <= 0 {
		t.Errorf("Space = %+v", sp)
	}
}

func TestBackupWhileTheRelayWrites(t *testing.T) {
	d := newLive(t, t.TempDir(), 10)
	db := openWAL(t, d.Path)
	defer db.Close()
	insert(t, db, 2) // in the -wal, the relay still running
	to := filepath.Join(t.TempDir(), "b.db")
	res, err := d.Backup(context.Background(), BackupOptions{To: to})
	if err != nil {
		t.Fatal(err)
	}
	if res.Path != to || res.Bytes <= 0 {
		t.Errorf("result %+v", res)
	}
	if n := count(t, to); n != 12 {
		t.Errorf("backup has %d rows, want 12", n)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(to); fi.Mode().Perm() != 0o600 {
			t.Errorf("backup mode %v, want 0600", fi.Mode().Perm())
		}
	}
	if _, err := d.Backup(context.Background(), BackupOptions{To: to}); !errors.Is(err, ErrExists) {
		t.Errorf("backup over an existing file: %v, want ErrExists", err)
	}
	entries, _ := os.ReadDir(filepath.Dir(to))
	if len(entries) != 1 {
		t.Errorf("the backup directory holds %d files, want only the backup", len(entries))
	}
}

// A backup reads the live name, which a half-done swap leaves missing or
// on the wrong file.
func TestBackupRefusesAPendingSwap(t *testing.T) {
	d := newLive(t, t.TempDir(), 1)
	writeJournal(t, d)
	dir := filepath.Join(t.TempDir(), "backups")
	if _, err := d.Backup(context.Background(), BackupOptions{Dir: dir}); !errors.Is(err, ErrSwapPending) {
		t.Fatalf("backup with a swap journal: %v, want ErrSwapPending", err)
	}
	mustExist(t, false, dir)
}

// CheckStart refuses the relay's start while a swap journal exists.
func TestCheckStart(t *testing.T) {
	d := newLive(t, t.TempDir(), 1)
	if err := CheckStart(d.Path); err != nil {
		t.Fatal(err)
	}
	writeJournal(t, d)
	if err := CheckStart(d.Path); err == nil || !strings.Contains(err.Error(), "relay.db.swap exists") {
		t.Fatalf("CheckStart with a journal: %v", err)
	}
}

func TestBackupDirKeepsTheNewest(t *testing.T) {
	d := newLive(t, t.TempDir(), 1)
	dir := filepath.Join(t.TempDir(), "backups")
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	var all []string
	for i := range 4 {
		res, err := d.Backup(context.Background(), BackupOptions{Dir: dir, Keep: 2, Now: at.Add(time.Duration(i) * time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, filepath.Base(res.Path))
	}
	if err := os.WriteFile(filepath.Join(dir, "relay-manual.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Backup(context.Background(), BackupOptions{Dir: dir, Keep: 2, Now: at.Add(5 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	want := []string{all[3], BackupName(at.Add(5 * time.Hour)), "relay-manual.db"}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("backup dir = %v, want %v", got, want)
	}
	for _, o := range []BackupOptions{{}, {To: "/a", Dir: "/b"}, {To: "rel.db"}, {Dir: dir, Keep: -1}, {To: filepath.Join(dir, "x.db"), Keep: 1}} {
		if _, err := d.Backup(context.Background(), o); err == nil {
			t.Errorf("Backup(%+v) accepted", o)
		}
	}
}
