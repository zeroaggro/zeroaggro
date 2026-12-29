package collector

import "testing"

func TestQuotaUsage(t *testing.T) {
	fs := Usage{UsedBytes: 400 * gib, TotalBytes: 1000 * gib, UsedPercent: 40}
	const avail = 600 * gib
	for name, tc := range map[string]struct {
		fsAvail uint64
		q       blockQuota
		want    Usage
	}{
		"no limit":            {avail, blockQuota{Used: 5 * gib}, fs},
		"limit above fs size": {avail, blockQuota{HardLimit: 2000 * gib, Used: 5 * gib}, fs},
		"limit equals fs":     {avail, blockQuota{HardLimit: 1000 * gib, Used: 5 * gib}, fs},
		"hard limit":          {avail, blockQuota{HardLimit: 100 * gib, SoftLimit: 80 * gib, Used: 25 * gib}, Usage{UsedBytes: 25 * gib, TotalBytes: 100 * gib, UsedPercent: 25}},
		"soft limit only":     {avail, blockQuota{SoftLimit: 50 * gib, Used: 25 * gib}, Usage{UsedBytes: 25 * gib, TotalBytes: 50 * gib, UsedPercent: 50}},
		"quota full":          {avail, blockQuota{HardLimit: 100 * gib, Used: 100 * gib}, Usage{UsedBytes: 100 * gib, TotalBytes: 100 * gib, UsedPercent: 100}},
		"over soft limit":     {avail, blockQuota{SoftLimit: 50 * gib, Used: 60 * gib}, Usage{UsedBytes: 60 * gib, TotalBytes: 50 * gib, UsedPercent: 100}},
		// The filesystem fills before the quota: only 10 GiB can still be
		// written, as GetDiskFreeSpaceEx would report.
		"filesystem nearly full": {10 * gib, blockQuota{HardLimit: 100 * gib, Used: 25 * gib}, Usage{UsedBytes: 90 * gib, TotalBytes: 100 * gib, UsedPercent: 90}},
		"filesystem full":        {0, blockQuota{HardLimit: 100 * gib, Used: 25 * gib}, Usage{UsedBytes: 100 * gib, TotalBytes: 100 * gib, UsedPercent: 100}},
	} {
		if got := quotaUsage(fs, tc.fsAvail, tc.q); got != tc.want {
			t.Errorf("%s: got %+v, want %+v", name, got, tc.want)
		}
	}
}
