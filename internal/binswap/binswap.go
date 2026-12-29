// Package binswap replaces a service's binary with a verified new one and
// puts the previous one back: the file mechanics shared by the agent's
// self-update (internal/selfupdate) and the host updater's
// (internal/hostupdate). Callers own the policy, the pending record and the
// decision to restore; this package only moves files, and never follows a
// symlink.
package binswap

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Paths are the files next to the live binary that an update uses. On
// Windows the ".exe" stays last so every one of them stays runnable:
// zeroaggro-agent.exe, zeroaggro-agent.prev.exe, ....
type Paths struct {
	Dir    string
	Live   string // the binary the service starts
	Prev   string // the previous version, kept for rollback (and the start guard)
	Bad    string // Windows: the failed version, moved aside on rollback
	Staged string // the verified download, before the swap
	Tmp    string // unix: temp link that becomes Prev or Live atomically
}

// For returns the paths of the binary at live.
func For(live string) Paths {
	ext := ""
	if runtime.GOOS == "windows" && strings.EqualFold(filepath.Ext(live), ".exe") {
		ext = filepath.Ext(live)
	}
	base := strings.TrimSuffix(live, ext)
	return Paths{
		Dir:    filepath.Dir(live),
		Live:   live,
		Prev:   base + ".prev" + ext,
		Bad:    base + ".bad" + ext,
		Staged: base + ".new" + ext,
		Tmp:    base + ".tmp" + ext,
	}
}

// LiveFromPrev returns the live binary path for a start guard, which runs
// from <live>.prev (Windows: <name>.prev.exe).
func LiveFromPrev(prev string) (string, error) {
	ext := ""
	if runtime.GOOS == "windows" && strings.EqualFold(filepath.Ext(prev), ".exe") {
		ext = filepath.Ext(prev)
	}
	base, ok := strings.CutSuffix(strings.TrimSuffix(prev, ext), ".prev")
	if !ok || filepath.Base(base) == "" {
		return "", fmt.Errorf("binswap: the guard must run from <binary>.prev, not %s", prev)
	}
	return base + ext, nil
}

// SameFile reports whether a and b exist and are the same file (on unix
// the same inode: a swap that kept Prev as a hard link of Live and never
// renamed Staged over Live).
func SameFile(a, b string) bool {
	fa, err := os.Lstat(a)
	if err != nil {
		return false
	}
	fb, err := os.Lstat(b)
	return err == nil && os.SameFile(fa, fb)
}

// CheckRegular refuses a path that is a symlink or not a regular file: a
// swap must replace the file the service starts, never follow a link into
// a place it does not own.
func CheckRegular(path string) (fs.FileInfo, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("binswap: %s is a symlink; point the service at the real binary", path)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("binswap: %s is not a regular file", path)
	}
	return fi, nil
}

// Swap installs p.Staged as p.Live and keeps the old binary as p.Prev.
// writePending runs after everything that can be prepared without touching
// the live binary and before the first step that changes it, so a power
// loss leaves either the old binary without a usable pending record
// (pending.from == running version: dropped) or the new binary with one. On
// error the live binary is the old one, and the caller removes pending.
func Swap(p Paths, writePending func() error) error {
	if _, err := CheckRegular(p.Live); err != nil {
		return err
	}
	if _, err := CheckRegular(p.Staged); err != nil {
		return err
	}
	return platformSwap(p, writePending)
}

// Restore puts p.Prev back as p.Live (the failed version goes to p.Bad on
// Windows; on unix it is simply replaced). The live path never disappears
// on unix; on Windows it is missing only between two renames.
func Restore(p Paths) error {
	if _, err := CheckRegular(p.Prev); err != nil {
		return fmt.Errorf("binswap: no previous binary to restore: %w", err)
	}
	if fi, err := os.Lstat(p.Live); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("binswap: %s is a symlink; not restoring over it", p.Live)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return platformRestore(p)
}

// PrepareStaged gives the staged binary the live binary's permissions so it
// can run (smoke test) and replace live as is.
func PrepareStaged(p Paths) error {
	fi, err := CheckRegular(p.Live)
	if err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return nil
	}
	return os.Chmod(p.Staged, fi.Mode().Perm())
}

// RemoveIfExists removes path; a missing file is fine.
func RemoveIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
