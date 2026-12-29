//go:build linux || darwin || freebsd

package relaydb

import "golang.org/x/sys/unix"

// freeBytes is the space free for unprivileged use on the filesystem of
// dir.
func freeBytes(dir string) (int64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return clampInt64(uint64(st.Bavail) * uint64(st.Bsize)), nil
}
