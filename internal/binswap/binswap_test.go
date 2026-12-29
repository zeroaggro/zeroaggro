package binswap_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/zeroaggro/zeroaggro/internal/binswap"
)

func TestPaths(t *testing.T) {
	live := filepath.Join("dir", "zeroaggro-updater")
	p := binswap.For(live)
	want := binswap.Paths{
		Dir: "dir", Live: live,
		Prev: live + ".prev", Bad: live + ".bad", Staged: live + ".new", Tmp: live + ".tmp",
	}
	if p != want {
		t.Fatalf("For = %+v, want %+v", p, want)
	}
	got, err := binswap.LiveFromPrev(p.Prev)
	if err != nil || got != live {
		t.Fatalf("LiveFromPrev = %q, %v", got, err)
	}
	if _, err := binswap.LiveFromPrev(live); err == nil {
		t.Fatal("LiveFromPrev accepted a binary not named .prev")
	}
}

// TestSwapRestore: the swap keeps the old bytes as Prev, writes pending
// before Live changes, and Restore brings the old bytes back; SameFile
// tells "never swapped in" (Prev is a link of Live) from "swapped".
func TestSwapRestore(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Windows swap renames; internal/selfupdate tests it with a running binary")
	}
	dir := t.TempDir()
	p := binswap.For(filepath.Join(dir, "zeroaggro-updater"))
	write(t, p.Live, "old", 0o755)
	write(t, p.Staged, "new", 0o600)
	if err := binswap.PrepareStaged(p); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(p.Staged); fi.Mode().Perm() != 0o755 {
		t.Fatalf("staged mode %v, want the live mode", fi.Mode().Perm())
	}
	sawPending := false
	err := binswap.Swap(p, func() error {
		sawPending = true
		if read(t, p.Live) != "old" || read(t, p.Prev) != "old" {
			t.Fatal("pending is written after live changed or before prev is kept")
		}
		if !binswap.SameFile(p.Live, p.Prev) {
			t.Fatal("prev is not a link of live before the rename")
		}
		return nil
	})
	if err != nil || !sawPending {
		t.Fatalf("Swap: %v (pending written: %v)", err, sawPending)
	}
	if read(t, p.Live) != "new" || read(t, p.Prev) != "old" || binswap.SameFile(p.Live, p.Prev) {
		t.Fatal("after the swap live is not new or prev not old")
	}
	for _, f := range []string{p.Staged, p.Tmp} {
		if _, err := os.Lstat(f); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s left behind: %v", f, err)
		}
	}
	if err := binswap.Restore(p); err != nil {
		t.Fatal(err)
	}
	if read(t, p.Live) != "old" || read(t, p.Prev) != "old" {
		t.Fatal("restore did not bring back the old binary")
	}
	if _, err := os.Lstat(p.Tmp); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("restore left the temp link (rename between hard links of one file)")
	}
}

// TestSwapPendingError: when the pending record cannot be written, live is
// untouched.
func TestSwapPendingError(t *testing.T) {
	dir := t.TempDir()
	p := binswap.For(filepath.Join(dir, "zeroaggro-updater"))
	write(t, p.Live, "old", 0o755)
	write(t, p.Staged, "new", 0o755)
	boom := errors.New("disk full")
	if err := binswap.Swap(p, func() error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("Swap = %v, want the pending error", err)
	}
	if read(t, p.Live) != "old" {
		t.Fatal("live changed although pending failed")
	}
}

func TestRefusesSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	write(t, real, "old", 0o755)
	p := binswap.For(filepath.Join(dir, "zeroaggro-updater"))
	if err := os.Symlink(real, p.Live); err != nil {
		t.Fatal(err)
	}
	write(t, p.Staged, "new", 0o755)
	if err := binswap.Swap(p, func() error { return nil }); err == nil {
		t.Fatal("Swap followed a symlinked live binary")
	}
	write(t, p.Prev, "prev", 0o755)
	if err := binswap.Restore(p); err == nil {
		t.Fatal("Restore wrote through a symlinked live binary")
	}
	if read(t, real) != "old" {
		t.Fatal("the symlink target changed")
	}
}

func write(t *testing.T, name, data string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(name, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(name, mode); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(bytes.TrimSpace(b))
}
