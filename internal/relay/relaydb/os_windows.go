package relaydb

import (
	"os"

	"golang.org/x/sys/windows"
)

// syncDir is a no-op: Windows cannot fsync a directory, and NTFS journals
// renames.
func syncDir(string) error { return nil }

// copyOwner is a no-op: a file created in a directory inherits its ACL.
func copyOwner(string, os.FileInfo) error { return nil }

// freeBytes is the space free for this user on the volume of dir.
func freeBytes(dir string) (int64, error) {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, err
	}
	var free, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(p, &free, &total, &totalFree); err != nil {
		return 0, err
	}
	return clampInt64(free), nil
}
