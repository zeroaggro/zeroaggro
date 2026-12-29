package collector

import (
	"unsafe"

	"golang.org/x/sys/unix"
)

// Per-user quota (Linux). statfs reports the whole filesystem, while
// Windows' GetDiskFreeSpaceEx reports the caller's quota; to match it,
// DiskUsage asks the kernel for the agent user's block quota with
// quotactl_fd (Linux 5.14+) and applies it with quotaUsage. Any failure
// (older kernel: ENOSYS; quotas off: ESRCH; a filesystem without quota
// support or NFS: ENOTTY, EINVAL, ENOENT, ...; EPERM) or no limit leaves the
// statfs figures unchanged. root usually has no limit.
//
// XFS and ext4 project quotas need nothing here: for a directory with the
// project-inherit flag, statfs already reports the project's limit.

// Not in golang.org/x/sys/unix (it has only SYS_QUOTACTL_FD); values
// from <linux/quota.h>.
const (
	qGetQuota   = 0x800007 // Q_GETQUOTA
	usrQuota    = 0        // USRQUOTA
	subCmdShift = 8        // SUBCMDSHIFT: QCMD(cmd, type) = cmd<<8 | type
	qifBLimits  = 1        // QIF_BLIMITS: dqb_bhardlimit, dqb_bsoftlimit valid
	qifSpace    = 2        // QIF_SPACE: dqb_curspace valid
	quotaBlock  = 1024     // dqb_b*limit unit (QIF_DQBLKSIZE)
)

// ifDqblk is struct if_dqblk from <linux/quota.h>.
type ifDqblk struct {
	BHardLimit uint64 // in 1 KiB blocks
	BSoftLimit uint64 // in 1 KiB blocks
	CurSpace   uint64 // in bytes
	IHardLimit uint64
	ISoftLimit uint64
	CurInodes  uint64
	BTime      uint64
	ITime      uint64
	Valid      uint32
}

// userBlockQuota is the effective user's block quota on the filesystem that
// holds path; ok is false when there is none or it cannot be read.
func userBlockQuota(path string) (q blockQuota, ok bool) {
	// O_PATH: no read permission needed, and opening never blocks (e.g. a
	// FIFO); quotactl_fd accepts such descriptors.
	fd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		return blockQuota{}, false
	}
	defer unix.Close(fd)
	var d ifDqblk
	_, _, errno := unix.Syscall6(unix.SYS_QUOTACTL_FD, uintptr(fd), qGetQuota<<subCmdShift|usrQuota,
		uintptr(unix.Geteuid()), uintptr(unsafe.Pointer(&d)), 0, 0)
	if errno != 0 || d.Valid&(qifBLimits|qifSpace) != qifBLimits|qifSpace {
		return blockQuota{}, false
	}
	return blockQuota{HardLimit: d.BHardLimit * quotaBlock, SoftLimit: d.BSoftLimit * quotaBlock, Used: d.CurSpace}, true
}
