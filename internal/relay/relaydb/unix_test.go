//go:build linux || darwin || freebsd

package relaydb

import (
	"bufio"
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// holdOpenEnv makes the test binary a helper process (TestMain): it opens
// the database the variable names, reads it once, prints "open" and keeps
// the connection open, idle, until its stdin closes.
const holdOpenEnv = "RELAYDB_TEST_HOLD_OPEN"

func TestMain(m *testing.M) {
	if p := os.Getenv(holdOpenEnv); p != "" {
		os.Exit(holdOpen(p))
	}
	os.Exit(m.Run())
}

func holdOpen(p string) int {
	db, err := sql.Open("sqlite", p+"?_pragma=busy_timeout(1000)")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer db.Close()
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM t").Scan(&n); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println("open")
	_, _ = io.Copy(io.Discard, os.Stdin)
	return 0
}

// An idle connection of another process (a relay that was not stopped)
// keeps the swap from renaming the files under it and the snapshot from
// copying the database, neither of which a checkpoint notices.
func TestSwapAndSnapshotRefuseADatabaseOpenInAnotherProcess(t *testing.T) {
	ctx := context.Background()
	d := newLive(t, t.TempDir(), 2)
	if err := d.Snapshot(ctx, pre); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), holdOpenEnv+"="+d.Path)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := func() {
		in.Close()
		_ = cmd.Wait()
	}
	defer stop()
	if line, err := bufio.NewReader(out).ReadString('\n'); line != "open\n" {
		t.Fatalf("the helper said %q, %v", line, err)
	}

	if err := d.Swap(ctx, failed, pre); err == nil || !strings.Contains(err.Error(), "open in another process") {
		t.Fatalf("swap with the database open elsewhere: %v", err)
	}
	mustExist(t, false, d.journal(), d.File(failed))
	if err := d.Snapshot(ctx, "pre_v9_0_0"); err == nil {
		t.Fatal("snapshot with the database open elsewhere succeeded")
	}
	mustExist(t, false, d.File("pre_v9_0_0"), d.partial("pre_v9_0_0"))
	// Nor does finishing a swap a crash cut off rename the files under it.
	writeJournal(t, d)
	if _, err := d.Recover(); err == nil || !strings.Contains(err.Error(), "open in another process") {
		t.Fatalf("recover with the database open elsewhere: %v", err)
	}
	mustExist(t, true, d.Path, d.File(pre), d.journal())
	mustExist(t, false, d.File(failed))

	stop()
	if ok, err := d.Recover(); !ok || err != nil {
		t.Fatalf("recover after the other process closed it: %v, %v", ok, err)
	}
	mustExist(t, true, d.Path, d.File(failed))
	mustExist(t, false, d.File(pre), d.journal())
}

// The copy is 0600 from its creation, not only once it is complete:
// VACUUM INTO alone creates its file 0644 less the umask.
func TestVacuumIntoWritesAPrivateFile(t *testing.T) {
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	d := newLive(t, t.TempDir(), 2)
	src, err := open(d.Path, false, 0) // VACUUM INTO refuses query_only
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst := filepath.Join(t.TempDir(), "copy.db")
	if err := vacuumInto(context.Background(), src, dst); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(dst); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("copy %v, %v; want mode 0600", fi.Mode(), err)
	}
	// It never writes over a file that is there.
	if err := vacuumInto(context.Background(), src, dst); err == nil {
		t.Fatal("vacuumInto replaced an existing file")
	}
	if n := count(t, dst); n != 2 {
		t.Fatalf("the copy has %d rows after the refused second copy", n)
	}
}
