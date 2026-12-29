//go:build unix

package updatestate

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// TryLock takes an exclusive flock on f without blocking; busy reports
// that another process holds it.
func TryLock(f *os.File) (busy bool, err error) {
	err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return true, err
	}
	return false, err
}

// TryLockShared takes a shared flock on f without blocking: any number of
// processes may hold it together, but not while one holds it exclusively
// (TryLock). busy reports an exclusive holder. On a file that holds the
// lock already, it converts it (not atomically: see flock(2)).
func TryLockShared(f *os.File) (busy bool, err error) {
	err = unix.Flock(int(f.Fd()), unix.LOCK_SH|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return true, err
	}
	return false, err
}

func Unlock(f *os.File) error { return unix.Flock(int(f.Fd()), unix.LOCK_UN) }
