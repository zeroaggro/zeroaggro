package updatestate

import (
	"errors"
	"fmt"
	"os"
	"time"
)

// ErrLocked is returned (wrapped) by WithLock when another process still
// holds the lock after the timeout.
var ErrLocked = errors.New("lock is held by another process")

// lockPoll is how often WithLock retries a busy lock.
const lockPoll = 100 * time.Millisecond

// WithLock runs fn while holding an exclusive lock on the file at path
// (created 0600 if missing), so two processes never interleave swaps,
// rollbacks or state writes. It waits up to timeout for a busy lock; a
// timeout <= 0 tries once. A lock still busy then yields an error matching
// ErrLocked. The lock is released when fn returns or the process dies.
func WithLock(path string, timeout time.Duration, fn func() error) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	deadline := time.Now().Add(timeout)
	for {
		busy, err := TryLock(f)
		if err == nil {
			break
		}
		if !busy {
			return fmt.Errorf("%s: %w", path, err)
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("%s: %w (%v)", path, ErrLocked, err)
		}
		time.Sleep(lockPoll)
	}
	defer Unlock(f)
	return fn()
}
