//go:build !linux && !windows

package collector

// userBlockQuota reports no quota: per-user quotas are only read on Linux
// (see quota_linux.go). Windows applies them in GetDiskFreeSpaceEx.
func userBlockQuota(string) (blockQuota, bool) { return blockQuota{}, false }
