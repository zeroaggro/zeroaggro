package collector

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/zeroaggro/zeroaggro/internal/agent/config"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

const gib = 1 << 30

func usage(pct float64) Usage {
	return Usage{UsedBytes: uint64(pct * 100 * gib / 100), TotalBytes: 100 * gib, UsedPercent: pct}
}

func diskCfg() config.DiskCollector {
	return config.DiskCollector{Enabled: true, SourceID: "host/disk", Warn: 80, Critical: 95}
}

func TestDiskAutoDiscovery(t *testing.T) {
	probe := &fakeProbe{
		mounts: []Mount{
			{Path: "/", FSType: "ext4"},
			{Path: "/data", FSType: "xfs"},
			{Path: "/data", FSType: "xfs"}, // repeated mount point
			{Path: "/proc", FSType: "proc"},
			{Path: "/sys/fs/cgroup", FSType: "cgroup2"},
			{Path: "/run", FSType: "tmpfs"},
			{Path: "/dev/shm", FSType: "TMPFS"},
			{Path: "/snap/core/1", FSType: "squashfs"},
			{Path: "/", FSType: "overlay"},
			{Path: "/empty", FSType: "ext4"}, // zero size
			{Path: "/ram", FSType: "ramfs"},  // pseudo, but included below
		},
		usage: map[string]Usage{
			"/":      usage(50),
			"/data":  usage(91),
			"/empty": {},
			"/ram":   usage(96),
		},
	}
	cfg := diskCfg()
	cfg.IncludeFSTypes = []string{"RamFS"}
	res, err := NewDisk(cfg, probe, discardLog).Collect(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	issues := checkResult(t, res, "host/disk")
	m := metricValues(res)
	want := map[string]float64{
		"disk_root_usage_percent": 50, "disk_root_used_bytes": 50 * gib, "disk_root_total_bytes": 100 * gib,
		"disk_data_usage_percent": 91, "disk_data_used_bytes": float64(usage(91).UsedBytes), "disk_data_total_bytes": 100 * gib,
		"disk_ram_usage_percent": 96, "disk_ram_used_bytes": float64(usage(96).UsedBytes), "disk_ram_total_bytes": 100 * gib,
	}
	if !reflect.DeepEqual(m, want) {
		t.Errorf("metrics = %v\nwant %v", m, want)
	}
	if len(issues) != 2 {
		t.Fatalf("issues = %+v", issues)
	}
	if o := issues["disk:/data"]; o.Severity != protocol.SeverityWarn || o.Title != "Disk /data at 91% (warn ≥ 80%)" || o.Detail != "91.0 GiB of 100.0 GiB used" {
		t.Errorf("disk:/data = %+v", o)
	}
	if o := issues["disk:/ram"]; o.Severity != protocol.SeverityCritical {
		t.Errorf("disk:/ram = %+v", o)
	}
	// Pseudo filesystems are never read; repeated mounts are read once.
	if want := []string{"/", "/data", "/empty", "/ram"}; !reflect.DeepEqual(probe.usageCalls(), want) {
		t.Errorf("DiskUsage calls = %v, want %v", probe.usageCalls(), want)
	}
}

func TestDiskNoMountsIsAllClear(t *testing.T) {
	res, err := NewDisk(diskCfg(), &fakeProbe{mounts: []Mount{{Path: "/proc", FSType: "proc"}}}, discardLog).Collect(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	if issues := checkResult(t, res, "host/disk"); len(issues) != 0 || len(res.Metrics) != 0 {
		t.Errorf("res = %+v", res)
	}
}

func TestDiskExplicitMountsUsePerMountThresholds(t *testing.T) {
	cfg := diskCfg()
	cfg.Mounts = []config.DiskMount{
		{Path: "/", Slug: "root", Warn: 80, Critical: 95},
		{Path: "/data", Slug: "data", Warn: 70, Critical: 90},
	}
	probe := &fakeProbe{
		// Mounts is not consulted for explicit mounts.
		mountsErr: errors.New("must not be called"),
		usage:     map[string]Usage{"/": usage(75), "/data": usage(75), "/other": usage(99)},
	}
	res, err := NewDisk(cfg, probe, discardLog).Collect(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	issues := checkResult(t, res, "host/disk")
	if len(issues) != 1 || issues["disk:/data"].Severity != protocol.SeverityWarn || issues["disk:/data"].Title != "Disk /data at 75% (warn ≥ 70%)" {
		t.Errorf("issues = %+v", issues)
	}
	if m := metricValues(res); len(m) != 6 || m["disk_root_usage_percent"] != 75 || m["disk_data_usage_percent"] != 75 {
		t.Errorf("metrics = %v", m)
	}
}

func TestDiskIsAllOrNothing(t *testing.T) {
	explicit := diskCfg()
	explicit.Mounts = []config.DiskMount{{Path: "/", Slug: "root", Warn: 80, Critical: 95}, {Path: "/missing", Slug: "missing", Warn: 80, Critical: 95}}
	zero := diskCfg()
	zero.Mounts = []config.DiskMount{{Path: "/", Slug: "root", Warn: 80, Critical: 95}}
	for name, tc := range map[string]struct {
		cfg   config.DiskCollector
		probe *fakeProbe
	}{
		"listing fails": {diskCfg(), &fakeProbe{mountsErr: errors.New("mountinfo unreadable")}},
		"one mount fails": {diskCfg(), &fakeProbe{
			mounts:   []Mount{{Path: "/", FSType: "ext4"}, {Path: "/data", FSType: "xfs"}},
			usage:    map[string]Usage{"/": usage(10)},
			usageErr: map[string]error{"/data": errors.New("input/output error")},
		}},
		"explicit mount missing": {explicit, &fakeProbe{usage: map[string]Usage{"/": usage(10)}}},
		"explicit mount empty":   {zero, &fakeProbe{usage: map[string]Usage{"/": {}}}},
		"bad usage value (bug)": {diskCfg(), &fakeProbe{
			mounts: []Mount{{Path: "/", FSType: "ext4"}},
			usage:  map[string]Usage{"/": {UsedBytes: 1, TotalBytes: 2, UsedPercent: nan()}},
		}},
	} {
		res, err := NewDisk(tc.cfg, tc.probe, discardLog).Collect(context.Background(), now)
		if err == nil || res.Snapshot != nil || res.Metrics != nil {
			t.Errorf("%s: res=%+v err=%v, want error and no output", name, res, err)
		}
	}
}

func TestDiskDiscoverySkipsNetworkRemovableAndBindMounts(t *testing.T) {
	probe := &fakeProbe{
		mounts: []Mount{
			{Path: "/", FSType: "ext4", Device: "/dev/sda1"},
			{Path: "/etc/hosts", FSType: "ext4", Device: "/dev/sda1"},        // Docker bind mount
			{Path: "/etc/hostname", FSType: "ext4", Device: "/dev/sda1"},     // Docker bind mount
			{Path: "/data", FSType: "xfs", Device: "/dev/sdb1"},              // other device: kept
			{Path: "/srv/media", FSType: "ext4", Device: "/dev/sdb1"},        // bind of /data: dropped
			{Path: "/mnt/nas", FSType: "nfs4", Device: "nas:/export"},        // network type: skipped
			{Path: "/mnt/smb", FSType: "CIFS", Device: "//nas/share"},        // network type: skipped
			{Path: "/mnt/sshfs", FSType: "fuse.sshfs", Device: "u@h:/"},      // included below
			{Path: `P:\`, FSType: "NTFS", Device: `P:`, Class: MountNetwork}, // mapped SMB drive
			{Path: `E:\`, FSType: "FAT32", Device: `E:`, Class: MountRemovable},
			{Path: `F:\`, FSType: "CDFS", Device: `F:`, Class: MountOptical},
		},
		usage: map[string]Usage{"/": usage(10), "/data": usage(20), "/mnt/sshfs": usage(30)},
		usageErr: map[string]error{
			"/mnt/nas": errors.New("must not be read"), "/mnt/smb": errors.New("must not be read"),
			`P:\`: errors.New("must not be read"), `E:\`: errors.New("must not be read"), `F:\`: errors.New("must not be read"),
		},
	}
	cfg := diskCfg()
	cfg.IncludeFSTypes = []string{"fuse.sshfs"}
	res, err := NewDisk(cfg, probe, discardLog).Collect(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	checkResult(t, res, "host/disk")
	if want := []string{"/", "/data", "/mnt/sshfs"}; !reflect.DeepEqual(probe.usageCalls(), want) {
		t.Errorf("DiskUsage calls = %v, want %v", probe.usageCalls(), want)
	}
	if m := metricValues(res); len(m) != 9 || m["disk_root_usage_percent"] != 10 || m["disk_mnt_sshfs_usage_percent"] != 30 {
		t.Errorf("metrics = %v", m)
	}
}

func TestDiskDiscoveryKeepsDistinctFilesystemsWithAGenericDevice(t *testing.T) {
	// tmpfs, overlay and similar report their type as the device, so the
	// shared string does not mean they are bind mounts of one filesystem.
	probe := &fakeProbe{
		mounts: []Mount{
			{Path: "/", FSType: "ext4", Device: "/dev/sda1"},
			{Path: "/run", FSType: "tmpfs", Device: "tmpfs"},
			{Path: "/dev/shm", FSType: "tmpfs", Device: "tmpfs"},
			{Path: "/tmp", FSType: "tmpfs", Device: "tmpfs"},
		},
		usage: map[string]Usage{"/": usage(10), "/run": usage(1), "/dev/shm": usage(97), "/tmp": usage(20)},
	}
	cfg := diskCfg()
	cfg.IncludeFSTypes = []string{"tmpfs"}
	res, err := NewDisk(cfg, probe, discardLog).Collect(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	issues := checkResult(t, res, "host/disk")
	if want := []string{"/", "/dev/shm", "/run", "/tmp"}; !reflect.DeepEqual(probe.usageCalls(), want) {
		t.Errorf("DiskUsage calls = %v, want %v", probe.usageCalls(), want)
	}
	if o := issues["disk:/dev/shm"]; o.Severity != protocol.SeverityCritical {
		t.Errorf("issues = %+v, want /dev/shm critical", issues)
	}
	if m := metricValues(res); len(m) != 12 {
		t.Errorf("metrics = %v, want 4 mounts", m)
	}
}

func TestDiskWindowsMountpoints(t *testing.T) {
	probe := &fakeProbe{
		mounts: []Mount{{Path: `D:\`, FSType: "NTFS"}, {Path: `C:\`, FSType: "NTFS"}},
		usage:  map[string]Usage{`C:\`: usage(96), `D:\`: usage(10)},
	}
	res, err := NewDisk(diskCfg(), probe, discardLog).Collect(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	issues := checkResult(t, res, "host/disk")
	if o, ok := issues[`disk:C:\`]; !ok || o.Severity != protocol.SeverityCritical || o.Title != `Disk C:\ at 96% (critical ≥ 95%)` {
		t.Errorf("issues = %+v", issues)
	}
	if m := metricValues(res); m["disk_c_usage_percent"] != 96 || m["disk_d_usage_percent"] != 10 {
		t.Errorf("metrics = %v", m)
	}
}

// TestDiskSlugsDoNotDependOnOtherMounts: a mount keeps its metric names when
// a mount whose plain slug would collide with it appears or goes away.
func TestDiskSlugsDoNotDependOnOtherMounts(t *testing.T) {
	long := "/" + strings.Repeat("deep/", 60)
	for _, tc := range []struct{ path, other string }{
		{"/data-1", "/data/1"},
		{"/data/1", "/data-1"},
		{"/", "/root"},
		{"/root", "/"},
		{"/mnt/a", "/mnt_a"},
		{long + "a", long + "b"},
	} {
		alone := discoveredMetrics(t, tc.path)
		both := discoveredMetrics(t, tc.path, tc.other)
		name := "disk_" + config.DiskSlug(tc.path) + "_usage_percent"
		if alone[name] != 1 || both[name] != 1 {
			t.Errorf("%q: %s alone=%v with %q=%v", tc.path, name, alone, tc.other, both)
		}
		if len(both) != 6 {
			t.Errorf("%q and %q: metrics = %v, want 6 distinct", tc.path, tc.other, both)
		}
	}
}

// discoveredMetrics discovers the given mounts; the first reads 1% used,
// the others 2%.
func discoveredMetrics(t *testing.T, paths ...string) map[string]float64 {
	t.Helper()
	probe := &fakeProbe{usage: map[string]Usage{}}
	for i, p := range paths {
		probe.mounts = append(probe.mounts, Mount{Path: p, FSType: "ext4"})
		probe.usage[p] = usage(float64(min(i+1, 2)))
	}
	res, err := NewDisk(diskCfg(), probe, discardLog).Collect(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	checkResult(t, res, "host/disk") // validates every metric name
	return metricValues(res)
}

func TestDiskExplicitAndDiscoveredSlugsAgree(t *testing.T) {
	cfg, err := config.Parse([]byte("primary_url: https://cloud.example.com/\nprimary_token: t\nhostname: host\n" +
		"disk: {mounts: [{path: /}, {path: /root}, {path: /mnt/backup-1}]}\n"))
	if err != nil {
		t.Fatal(err)
	}
	probe := &fakeProbe{usage: map[string]Usage{"/": usage(1), "/root": usage(1), "/mnt/backup-1": usage(1)}}
	explicit, err := NewDisk(cfg.Disk, probe, discardLog).Collect(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	discovered := discoveredMetrics(t, "/", "/root", "/mnt/backup-1")
	for name := range metricValues(explicit) {
		if _, ok := discovered[name]; !ok {
			t.Errorf("explicit metric %q not produced by discovery %v", name, discovered)
		}
	}
	if len(discovered) != 9 {
		t.Errorf("discovered = %v", discovered)
	}
}

func TestDiskUnreadableWindowsDriveOmitsSnapshot(t *testing.T) {
	// A BitLocker-locked or RAW fixed drive is listed with an empty FSType
	// (driveMount); it must stay a candidate so its failing usage read omits
	// the snapshot instead of resolving its issue.
	probe := &fakeProbe{
		mounts:   []Mount{{Path: `C:\`, FSType: "NTFS"}, {Path: `D:\`}},
		usage:    map[string]Usage{`C:\`: usage(10)},
		usageErr: map[string]error{`D:\`: errors.New("The device is not ready.")},
	}
	res, err := NewDisk(diskCfg(), probe, discardLog).Collect(context.Background(), now)
	if err == nil || res.Snapshot != nil || res.Metrics != nil {
		t.Errorf("res=%+v err=%v, want error and no output", res, err)
	}
	if !reflect.DeepEqual(probe.usageCalls(), []string{`C:\`, `D:\`}) {
		t.Errorf("DiskUsage calls = %v, want C:\\ and D:\\", probe.usageCalls())
	}
}
