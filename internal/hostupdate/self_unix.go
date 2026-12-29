//go:build unix

package hostupdate

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// chownLike gives f the owner and group of live when the process is root
// (otherwise f is the process's own, as live must be).
func chownLike(f *os.File, live fs.FileInfo) error {
	st, ok := live.Sys().(*syscall.Stat_t)
	if !ok || os.Geteuid() != 0 {
		return nil
	}
	return f.Chown(int(st.Uid), int(st.Gid))
}

// checkRootGroup refuses a file whose group is not root's when the process
// is root: the installed updater is root:root.
func checkRootGroup(fi fs.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%s: no owner information", fi.Name())
	}
	if os.Geteuid() == 0 && st.Gid != 0 {
		return fmt.Errorf("%s has group %d, want root (0)", fi.Name(), st.Gid)
	}
	return nil
}
