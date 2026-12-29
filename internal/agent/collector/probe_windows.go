package collector

import (
	"context"
	"fmt"

	"golang.org/x/sys/windows"
)

// Mounts and DiskUsage use Win32 directly instead of gopsutil's disk
// package. That package's init sets
// HKLM\SYSTEM\CurrentControlSet\Services\PartMgr\EnableCounterForIoctl
// whenever the process is elevated, and a read-only agent must never change
// system state. Its Partitions also drops drives it cannot read without an
// error, which would resolve their issues exactly when they break.
//
// Only drive letters are listed; volumes mounted into a folder are not
// auto-discovered (list them under disk.mounts).

func (p *systemProbe) Mounts(ctx context.Context) ([]Mount, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	roots, err := logicalDrives()
	if err != nil {
		return nil, fmt.Errorf("list mounts: %w", err)
	}
	out := make([]Mount, 0, len(roots))
	for _, root := range roots {
		r, err := windows.UTF16PtrFromString(root)
		if err != nil {
			continue
		}
		if m, ok := driveMount(root, windows.GetDriveType(r), func() string { return volumeFSType(r) }); ok {
			out = append(out, m)
		}
	}
	return out, nil
}

// driveMount is the Mount for the drive root of the given GetDriveType
// type; ok is false when the drive is not a mounted volume. fsType is only
// asked for local drives. A local drive whose volume cannot be read
// (BitLocker-locked, RAW, failing; fsType returns "") is still listed: its
// DiskUsage then fails and the snapshot is omitted instead of the drive
// silently disappearing and resolving its issue.
func driveMount(root string, driveType uint32, fsType func() string) (Mount, bool) {
	class, ok := driveClass(driveType)
	if !ok {
		return Mount{}, false
	}
	m := Mount{Path: root, Class: class}
	if class == MountLocal {
		m.FSType = fsType()
	}
	return m, true
}

// driveClass maps a GetDriveType result to a MountClass. Mapped SMB drives
// report a local filesystem name (e.g. NTFS), so the drive type is the only
// reliable way to tell them apart. ok is false for drive types that are not
// a mounted volume.
func driveClass(driveType uint32) (class MountClass, ok bool) {
	switch driveType {
	case windows.DRIVE_FIXED, windows.DRIVE_RAMDISK:
		return MountLocal, true
	case windows.DRIVE_REMOTE:
		return MountNetwork, true
	case windows.DRIVE_REMOVABLE:
		return MountRemovable, true
	case windows.DRIVE_CDROM:
		return MountOptical, true
	}
	return 0, false // DRIVE_UNKNOWN, DRIVE_NO_ROOT_DIR
}

// logicalDrives lists the drive roots (`C:\`, `D:\`, ...).
func logicalDrives() ([]string, error) {
	buf := make([]uint16, 256)
	for {
		n, err := windows.GetLogicalDriveStrings(uint32(len(buf)), &buf[0])
		if err != nil {
			return nil, err
		}
		if int(n) <= len(buf) {
			return splitMultiSZ(buf[:n]), nil
		}
		buf = make([]uint16, n)
	}
}

// splitMultiSZ splits a list of NUL-terminated UTF-16 strings.
func splitMultiSZ(buf []uint16) []string {
	var out []string
	start := 0
	for i, c := range buf {
		if c != 0 {
			continue
		}
		if i > start {
			out = append(out, windows.UTF16ToString(buf[start:i]))
		}
		start = i + 1
	}
	if start < len(buf) {
		out = append(out, windows.UTF16ToString(buf[start:]))
	}
	return out
}

// volumeFSType is the filesystem name of the volume at root ("NTFS"), or ""
// when it cannot be read.
func volumeFSType(root *uint16) string {
	var fs [windows.MAX_PATH + 1]uint16
	if err := windows.GetVolumeInformation(root, nil, 0, nil, nil, nil, &fs[0], uint32(len(fs))); err != nil {
		return ""
	}
	return windows.UTF16ToString(fs[:])
}

// DiskUsage ignores ctx: GetDiskFreeSpaceEx cannot be cancelled.
func (p *systemProbe) DiskUsage(_ context.Context, path string) (Usage, error) {
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return Usage{}, fmt.Errorf("disk usage of %s: %w", path, err)
	}
	var callerFree, total, free uint64
	if err := windows.GetDiskFreeSpaceEx(ptr, &callerFree, &total, &free); err != nil {
		return Usage{}, fmt.Errorf("disk usage of %s: %w", path, err)
	}
	// total and callerFree both honour per-user disk quotas; the volume-wide
	// free count would make a quota-limited volume look empty.
	return usageOf(total, callerFree), nil
}

// usageOf is the usage of a volume with total bytes, free of them free.
func usageOf(total, free uint64) Usage {
	u := Usage{TotalBytes: total}
	if free < total {
		u.UsedBytes = total - free
	}
	if total > 0 {
		u.UsedPercent = float64(u.UsedBytes) / float64(total) * 100
	}
	return u
}
