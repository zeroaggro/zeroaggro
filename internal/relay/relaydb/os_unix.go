//go:build unix

package relaydb

import (
	"fmt"
	"os"
	"syscall"
)

// syncDir fsyncs the directory dir, so the renames in it survive a power
// loss.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		d.Close()
		return fmt.Errorf("fsync %s: %w", dir, err)
	}
	return d.Close()
}

// copyOwner gives p the owner and group of like, when they differ (only
// root may change them; anyone else gets an error rather than a file the
// relay may not be able to open).
func copyOwner(p string, like os.FileInfo) error {
	want, ok := like.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	fi, err := os.Lstat(p)
	if err != nil {
		return err
	}
	have, ok := fi.Sys().(*syscall.Stat_t)
	if ok && have.Uid == want.Uid && have.Gid == want.Gid {
		return nil
	}
	if err := os.Lchown(p, int(want.Uid), int(want.Gid)); err != nil {
		return fmt.Errorf("give %s the live database's owner %d:%d: %w", p, want.Uid, want.Gid, err)
	}
	return nil
}
