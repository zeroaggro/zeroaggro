//go:build windows

package binswap

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// Windows cannot replace or delete a running .exe, but it can rename it.
// So the swap renames the running live binary to prev and the staged one
// to live; a rollback renames the running (failed) live binary to bad and
// prev back to live. Between the two renames the live path is missing; a
// power loss exactly there needs a manual rename (documented residual).

// platformSwap removes stale prev/bad files, writes pending, then renames
// live -> prev and staged -> live, renaming back if the second step fails.
func platformSwap(p Paths, writePending func() error) error {
	for _, f := range []string{p.Prev, p.Bad} {
		if err := RemoveIfExists(f); err != nil {
			return fmt.Errorf("binswap: remove stale %s: %w", f, err)
		}
	}
	if err := writePending(); err != nil {
		return err
	}
	if err := renameRetry(p.Live, p.Prev); err != nil {
		return fmt.Errorf("binswap: move the running binary aside: %w", err)
	}
	if err := renameRetry(p.Staged, p.Live); err != nil {
		if berr := renameRetry(p.Prev, p.Live); berr != nil {
			return fmt.Errorf("binswap: install: %w; AND moving the old binary back failed: %v (rename %s to %s by hand)", err, berr, p.Prev, p.Live)
		}
		return fmt.Errorf("binswap: install: %w", err)
	}
	return nil
}

// platformRestore moves the failed live binary (possibly running) to bad
// and prev to live, moving bad back if that fails.
func platformRestore(p Paths) error {
	if err := RemoveIfExists(p.Bad); err != nil {
		return fmt.Errorf("binswap: remove stale %s: %w", p.Bad, err)
	}
	moved := true
	if err := renameRetry(p.Live, p.Bad); errors.Is(err, fs.ErrNotExist) {
		moved = false // a power loss between the swap's renames
	} else if err != nil {
		return fmt.Errorf("binswap: move the failed binary aside: %w", err)
	}
	if err := renameRetry(p.Prev, p.Live); err != nil {
		if moved {
			if berr := renameRetry(p.Bad, p.Live); berr != nil {
				return fmt.Errorf("binswap: restore: %w; AND moving the failed binary back failed: %v", err, berr)
			}
		}
		return fmt.Errorf("binswap: restore: %w", err)
	}
	return nil
}

// renameRetry retries a rename for up to 3 s while another process
// (antivirus, indexer, a just-exited process) briefly holds the file.
func renameRetry(from, to string) error {
	deadline := time.Now().Add(3 * time.Second)
	for {
		err := os.Rename(from, to)
		if err == nil || !transientShareError(err) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func transientShareError(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION) ||
		errors.Is(err, windows.ERROR_ACCESS_DENIED)
}
