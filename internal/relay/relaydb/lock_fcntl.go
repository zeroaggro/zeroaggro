//go:build linux || darwin || freebsd

package relaydb

import (
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// SQLite's lock bytes on a database file (its unix VFS): the pending byte
// at 1 GiB, the reserved byte after it and 510 shared bytes. Every
// connection holds a shared lock there while it reads, and in WAL mode for
// as long as it has the database open, idle or not.
const (
	sqlitePendingByte = 0x40000000
	sqliteLockBytes   = 512
)

// checkNotOpen fails while another process holds one of SQLite's locks on
// the database file p, i.e. has the database open. It only looks
// (F_GETLK) and holds nothing. Connections of this process are not seen
// (POSIX locks are per process); the db commands open nothing else.
func checkNotOpen(p string) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	lk := unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart, Start: sqlitePendingByte, Len: sqliteLockBytes}
	if err := unix.FcntlFlock(f.Fd(), unix.F_GETLK, &lk); err != nil {
		return fmt.Errorf("check the locks on %s: %w", p, err)
	}
	if lk.Type != unix.F_UNLCK {
		return fmt.Errorf("the live database is open in another process (pid %d holds a lock on it): stop the relay first", lk.Pid)
	}
	return nil
}
