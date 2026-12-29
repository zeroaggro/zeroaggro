// Package atomicfile replaces small files atomically: readers see either
// the old or the new content, never a partial write, also across a power
// loss.
package atomicfile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Write replaces path with data: it writes a temp file in the same
// directory (named "."+base+".*"), sets perm, fsyncs it, renames it over
// path and fsyncs the directory (best effort; not every platform supports
// it). On error path is unchanged and the temp file is removed.
func Write(path string, data []byte, perm os.FileMode) error {
	dir, base := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	f, err := os.CreateTemp(dir, "."+base+".*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	tmp := f.Name()
	defer os.Remove(tmp) // no-op after the rename
	if err := f.Chmod(perm); err != nil && !errors.Is(err, errors.ErrUnsupported) {
		f.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	_, werr := f.Write(data)
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return fmt.Errorf("write %s: %w", path, werr)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	SyncDir(dir)
	return nil
}

// SyncDir fsyncs a directory so a rename in it survives a power loss (best
// effort; a no-op where directories cannot be synced, e.g. Windows).
func SyncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}

// IsTemp reports whether name (a base name) is a temp file Write leaves
// behind for target base when interrupted by a crash, so callers can sweep
// them at startup.
func IsTemp(name, base string) bool {
	p := "." + base + "."
	return len(name) > len(p) && name[:len(p)] == p
}
