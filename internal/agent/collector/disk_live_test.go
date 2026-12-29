//go:build linux

package collector

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
)

// Live checks against the real system probe; they run only when their
// environment variables are set (see the #24 slice 2 PR for the Docker
// commands).

// TestLiveDiskDiscovery (ZEROAGGRO_LIVE_DISK=1) discovers the real mounts.
// In a Docker container, / is overlay and /etc/hosts, /etc/hostname and
// /etc/resolv.conf are files bind-mounted from the host disk: none of them
// may be monitored.
func TestLiveDiskDiscovery(t *testing.T) {
	if os.Getenv("ZEROAGGRO_LIVE_DISK") == "" {
		t.Skip("set ZEROAGGRO_LIVE_DISK=1 to read the real mounts")
	}
	probe := NewSystemProbe()
	mounts, err := probe.Mounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range mounts {
		if strings.HasPrefix(m.Path, "/etc/") {
			t.Logf("mount table: %s (%s, %s)", m.Path, m.FSType, m.Device)
		}
	}
	res, err := NewDisk(diskCfg(), probe, discardLog).Collect(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	checkResult(t, res, "host/disk")
	for _, m := range res.Metrics {
		if strings.HasSuffix(m.MetricName, "_usage_percent") {
			t.Logf("monitored: %s = %.1f", m.MetricName, m.Value)
		}
		for _, f := range []string{"etc_hosts", "etc_hostname", "etc_resolv"} {
			if strings.Contains(m.MetricName, f) {
				t.Errorf("file mount monitored: %s", m.MetricName)
			}
		}
	}
}

// TestLiveDiskQuota (ZEROAGGRO_LIVE_QUOTA_PATH, ZEROAGGRO_LIVE_QUOTA_LIMIT
// in bytes) reads the usage of a path on a filesystem where the running
// user has that block hard limit, and expects it as the total.
func TestLiveDiskQuota(t *testing.T) {
	path := os.Getenv("ZEROAGGRO_LIVE_QUOTA_PATH")
	if path == "" {
		t.Skip("set ZEROAGGRO_LIVE_QUOTA_PATH and ZEROAGGRO_LIVE_QUOTA_LIMIT")
	}
	limit, err := strconv.ParseUint(os.Getenv("ZEROAGGRO_LIVE_QUOTA_LIMIT"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	q, ok := userBlockQuota(path)
	t.Logf("euid %d quota %+v ok=%v", os.Geteuid(), q, ok)
	u, err := NewSystemProbe().DiskUsage(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("usage %+v", u)
	if u.TotalBytes != limit {
		t.Errorf("total = %d, want the quota limit %d", u.TotalBytes, limit)
	}
}
