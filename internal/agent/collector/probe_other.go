//go:build !windows

package collector

import (
	"context"
	"errors"
	"fmt"

	"github.com/shirou/gopsutil/v4/disk"
)

// Only this file may import gopsutil's disk package: on Windows its init
// writes to HKLM (see probe_windows.go and cmd/agent's dependency test).

func (p *systemProbe) Mounts(ctx context.Context) ([]Mount, error) {
	parts, err := disk.PartitionsWithContext(ctx, true)
	if err != nil {
		return nil, fmt.Errorf("list mounts: %w", err)
	}
	out := make([]Mount, 0, len(parts))
	for _, pt := range parts {
		// Class stays MountLocal: outside Windows, network filesystems are
		// recognised by their type (see networkFSTypes).
		out = append(out, Mount{Path: pt.Mountpoint, FSType: pt.Fstype, Device: pt.Device})
	}
	return out, nil
}

func (p *systemProbe) DiskUsage(ctx context.Context, path string) (Usage, error) {
	u, err := disk.UsageWithContext(ctx, path)
	if err != nil {
		return Usage{}, fmt.Errorf("disk usage of %s: %w", path, err)
	}
	if u == nil {
		return Usage{}, errors.New("disk usage of " + path + ": no data")
	}
	fs := Usage{UsedBytes: u.Used, TotalBytes: u.Total, UsedPercent: u.UsedPercent}
	if q, ok := userBlockQuota(path); ok {
		return quotaUsage(fs, u.Free, q), nil
	}
	return fs, nil
}
