//go:build windows

package selfupdate

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/zeroaggro/zeroaggro/internal/binswap"
)

// TestWindowsSwapAndRestoreWhileRunning renames a running .exe: a real
// child process runs from the live path while the swap installs the new
// binary and the rollback restores the old one.
func TestWindowsSwapAndRestoreWhileRunning(t *testing.T) {
	dir := t.TempDir()
	live := filepath.Join(dir, "zeroaggro-agent.exe")
	p := binswap.For(live)
	if p.Prev != filepath.Join(dir, "zeroaggro-agent.prev.exe") || p.Staged != filepath.Join(dir, "zeroaggro-agent.new.exe") {
		t.Fatalf("paths = %+v", p)
	}
	oldBin, newBin := agentBinary(t, "v1.0.0"), agentBinary(t, "v1.1.0")
	if err := os.WriteFile(live, oldBin, 0o755); err != nil {
		t.Fatal(err)
	}
	// A stale prev and bad from an earlier update must not block the swap.
	for _, f := range []string{p.Prev, p.Bad} {
		if err := os.WriteFile(f, []byte("stale"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(live, "-sleep")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })

	// The running live binary cannot be replaced in place.
	if err := os.WriteFile(live, newBin, 0o755); err == nil {
		t.Fatal("overwrote a running exe; the test does not exercise the rename path")
	}
	if err := os.WriteFile(p.Staged, newBin, 0o755); err != nil {
		t.Fatal(err)
	}
	pendingWritten := false
	if err := binswap.Swap(p, func() error { pendingWritten = true; return nil }); err != nil {
		t.Fatalf("swap with the live exe running: %v", err)
	}
	if !pendingWritten {
		t.Error("pending was not written")
	}
	assertFile(t, live, newBin)
	assertFile(t, p.Prev, oldBin)
	if _, err := os.Stat(p.Staged); !os.IsNotExist(err) {
		t.Errorf("staged still there: %v", err)
	}

	// Roll back while the (now prev) old process still runs, and run the
	// new live binary too so both renames hit running files.
	cmd2 := exec.Command(live, "-sleep")
	if err := cmd2.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd2.Process.Kill(); cmd2.Wait() })
	if err := binswap.Restore(p); err != nil {
		t.Fatalf("restore with both binaries running: %v", err)
	}
	assertFile(t, live, oldBin)
	assertFile(t, p.Bad, newBin)
}

func TestWindowsSwapRenamesBackOnFailure(t *testing.T) {
	dir := t.TempDir()
	live := filepath.Join(dir, "zeroaggro-agent.exe")
	p := binswap.For(live)
	oldBin := agentBinary(t, "v1.0.0")
	if err := os.WriteFile(live, oldBin, 0o755); err != nil {
		t.Fatal(err)
	}
	// No staged file: CheckRegular refuses before anything moves.
	if err := binswap.Swap(p, func() error { return nil }); err == nil {
		t.Fatal("swap without a staged binary succeeded")
	}
	assertFile(t, live, oldBin)
	// The staged rename fails (staged vanishes after the check): live comes back.
	if err := os.WriteFile(p.Staged, []byte("new"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := binswap.Swap(p, func() error { return os.Remove(p.Staged) })
	if err == nil {
		t.Fatal("swap succeeded without a staged binary")
	}
	assertFile(t, live, oldBin)
}

func assertFile(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s has other bytes (%d, want %d)", path, len(got), len(want))
	}
}
