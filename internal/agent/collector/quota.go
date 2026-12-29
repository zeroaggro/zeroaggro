package collector

// blockQuota is a user's block quota on one filesystem, in bytes. A zero
// limit means none is set.
type blockQuota struct {
	HardLimit uint64
	SoftLimit uint64
	Used      uint64
}

// quotaUsage is the usage the agent's user sees on a filesystem with usage
// fs, fsAvail bytes available to unprivileged users, and the user's block
// quota q, following Windows' GetDiskFreeSpaceEx for a quota-limited
// caller: when a limit is set (the hard limit, else the soft one) and is
// below the filesystem's size, the total is the limit and the free space is
// what is left of the quota, or of the filesystem if that is less. Without
// a limit below the filesystem size it is fs unchanged.
//
// So used is the quota's use while the filesystem has room, and the usage
// still reaches 100% when the filesystem fills up before the quota does.
// The percentage stays in [0, 100] even when a soft limit is exceeded.
func quotaUsage(fs Usage, fsAvail uint64, q blockQuota) Usage {
	limit := q.HardLimit
	if limit == 0 {
		limit = q.SoftLimit
	}
	if limit == 0 || limit >= fs.TotalBytes {
		return fs
	}
	free := limit - min(q.Used, limit)
	free = min(free, fsAvail)
	used := limit - free
	if q.Used > limit {
		used = q.Used // over a soft limit: report the real use
	}
	return Usage{UsedBytes: used, TotalBytes: limit, UsedPercent: min(100, float64(used)/float64(limit)*100)}
}
