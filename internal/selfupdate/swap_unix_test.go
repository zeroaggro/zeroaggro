//go:build unix

package selfupdate

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/zeroaggro/zeroaggro/internal/binswap"
)

func TestUnixSwapKeepsModeAndInode(t *testing.T) {
	dir := t.TempDir()
	live := filepath.Join(dir, "zeroaggro-agent")
	p := binswap.For(live)
	oldBin, newBin := agentBinary(t, "v1.0.0"), agentBinary(t, "v1.1.0")
	if err := os.WriteFile(live, oldBin, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(live, 0o750); err != nil {
		t.Fatal(err)
	}
	var oldIno uint64
	if fi, err := os.Stat(live); err == nil {
		oldIno = fi.Sys().(*syscall.Stat_t).Ino
	}
	// A running process from the live path, as in production.
	cmd := exec.Command(live, "-sleep")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })

	if err := os.WriteFile(p.Staged, newBin, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := binswap.PrepareStaged(p); err != nil {
		t.Fatal(err)
	}
	if err := binswap.Swap(p, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertFileUnix(t, live, newBin)
	assertFileUnix(t, p.Prev, oldBin)
	fi, _ := os.Stat(live)
	if fi.Mode().Perm() != 0o750 {
		t.Errorf("live mode = %v, want 0750", fi.Mode().Perm())
	}
	if pi, _ := os.Stat(p.Prev); pi.Sys().(*syscall.Stat_t).Ino != oldIno {
		t.Error("prev is not a hard link of the old binary")
	}
	if _, err := os.Lstat(p.Tmp); !os.IsNotExist(err) {
		t.Errorf("temp link left behind: %v", err)
	}

	if err := binswap.Restore(p); err != nil {
		t.Fatal(err)
	}
	assertFileUnix(t, live, oldBin)
	assertFileUnix(t, p.Prev, oldBin) // kept for the next guard run
	// A second swap after a restore (live and prev are the same inode).
	if err := os.WriteFile(p.Staged, newBin, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := binswap.Swap(p, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertFileUnix(t, live, newBin)
	assertFileUnix(t, p.Prev, oldBin)
	if _, err := os.Lstat(p.Tmp); !os.IsNotExist(err) {
		t.Errorf("temp link left behind after a same-inode rename: %v", err)
	}
}

func TestUnixSwapRefusesSymlinks(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real-agent")
	live := filepath.Join(dir, "zeroaggro-agent")
	if err := os.WriteFile(real, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, live); err != nil {
		t.Fatal(err)
	}
	p := binswap.For(live)
	if err := os.WriteFile(p.Staged, []byte("new"), 0o755); err != nil {
		t.Fatal(err)
	}
	called := false
	if err := binswap.Swap(p, func() error { called = true; return nil }); err == nil {
		t.Fatal("swapped a symlink")
	}
	if called {
		t.Error("pending written before the refusal")
	}
	assertFileUnix(t, real, []byte("old"))
	if fi, _ := os.Lstat(live); fi.Mode()&os.ModeSymlink == 0 {
		t.Error("the symlink was replaced")
	}
	// A directory is not a binary either.
	dirLive := filepath.Join(dir, "agentdir")
	os.Mkdir(dirLive, 0o755)
	if err := binswap.Swap(binswap.For(dirLive), func() error { return nil }); err == nil {
		t.Fatal("swapped a directory")
	}
}

func assertFileUnix(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s has other bytes", path)
	}
}
