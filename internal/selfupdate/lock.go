package selfupdate

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/updatestate"
)

// lockTimeout bounds the wait for the state lock. Only the Linux
// -update-guard and a second instance on the same state directory contend.
const lockTimeout = 30 * time.Second

// withLock runs fn while holding the exclusive lock file in dir, so the
// program, its -update-guard and a second instance never interleave swaps,
// rollbacks or state writes. The lock is released when fn returns or the
// process dies.
func withLock(dir string, fn func() error) error {
	locked := false
	err := updatestate.WithLock(filepath.Join(dir, lockName), lockTimeout, func() error {
		locked = true
		return fn()
	})
	if err != nil && !locked {
		return fmt.Errorf("selfupdate: lock: %w", err)
	}
	return err
}
