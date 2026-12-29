//go:build unix

package release

import (
	"context"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// lockPoll is how often a waiting run retries the lock.
const lockPoll = 500 * time.Millisecond

// lockFile takes an exclusive flock on path (created 0600), waiting for a
// concurrent run to finish until ctx ends. The lock ends with the returned
// func or the process.
func lockFile(ctx context.Context, path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("release: lock: %w", err)
	}
	for {
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			break
		}
		if err != unix.EINTR && err != unix.EWOULDBLOCK {
			f.Close()
			return nil, fmt.Errorf("release: lock %s: %w", path, err)
		}
		if err == unix.EWOULDBLOCK {
			select {
			case <-ctx.Done():
				f.Close()
				return nil, fmt.Errorf("release: another signer run still holds %s: %w", path, context.Cause(ctx))
			case <-time.After(lockPoll):
			}
		}
	}
	return func() {
		unix.Flock(int(f.Fd()), unix.LOCK_UN)
		f.Close()
	}, nil
}
