//go:build unix

package binswap

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/zeroaggro/zeroaggro/internal/atomicfile"
)

// platformSwap: hard-link live to prev atomically (temp link + rename),
// write pending, rename staged over live (atomic: the service always finds
// a complete binary at the live path), fsync the directory.
func platformSwap(p Paths, writePending func() error) error {
	if err := replaceWithCopy(p.Live, p.Tmp, p.Prev); err != nil {
		return fmt.Errorf("binswap: keep the previous binary: %w", err)
	}
	if err := writePending(); err != nil {
		return err
	}
	if err := os.Rename(p.Staged, p.Live); err != nil {
		return fmt.Errorf("binswap: install: %w", err)
	}
	atomicfile.SyncDir(p.Dir)
	return nil
}

// platformRestore makes live a copy of prev atomically, so the live path
// never disappears; prev stays for the next start guard run.
func platformRestore(p Paths) error {
	if err := replaceWithCopy(p.Prev, p.Tmp, p.Live); err != nil {
		return fmt.Errorf("binswap: restore: %w", err)
	}
	return nil
}

// replaceWithCopy makes dst the same bytes as src via tmp: a hard link
// where the filesystem allows it, otherwise a synced copy with src's mode,
// then an atomic rename over dst.
func replaceWithCopy(src, tmp, dst string) error {
	if err := RemoveIfExists(tmp); err != nil {
		return err
	}
	if err := os.Link(src, tmp); err != nil {
		if err := copyFile(src, tmp); err != nil {
			os.Remove(tmp)
			return err
		}
	}
	// Renaming one hard link over another of the same file is a no-op that
	// keeps both (POSIX), so remove tmp afterwards in any case.
	err := os.Rename(tmp, dst)
	os.Remove(tmp)
	if err != nil {
		return err
	}
	atomicfile.SyncDir(filepath.Dir(dst))
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fi.Mode().Perm())
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Chmod(fi.Mode().Perm())
	}
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}
