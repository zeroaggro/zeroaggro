package collector

import (
	"context"
	"slices"
	"testing"
	"testing/fstest"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
)

const (
	hostMem     = 16 * gib
	procStat8   = "cpu  1 2 3 4 5 6 7 0 0 0\ncpu0 1 2 3 4\ncpu1 1\ncpu2 1\ncpu3 1\ncpu4 1\ncpu5 1\ncpu6 1\ncpu7 1\nintr 1 2\nctxt 3\n"
	v1Unlimited = "9223372036854771712"
)

func file(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }

// v2FS is a cgroup v2 mount; extra files override or add to the defaults.
func v2FS(extra map[string]string) fstest.MapFS {
	m := fstest.MapFS{
		"proc/stat":                        file(procStat8),
		"sys/fs/cgroup/cgroup.controllers": file("cpuset cpu io memory pids\n"),
		"sys/fs/cgroup/cgroup.type":        file("domain\n"),
		"sys/fs/cgroup/memory.max":         file("268435456\n"),
		"sys/fs/cgroup/memory.current":     file("104857600\n"),
		"sys/fs/cgroup/memory.stat":        file("anon 50000000\nfile 54857600\ninactive_file 20971520\nactive_file 1000\n"),
		"sys/fs/cgroup/cpu.max":            file("50000 100000\n"),
		"sys/fs/cgroup/cpu.stat":           file("usage_usec 123456\nuser_usec 100000\nsystem_usec 23456\n"),
	}
	for k, v := range extra {
		if v == "" {
			delete(m, k)
			continue
		}
		m[k] = file(v)
	}
	return m
}

// v1FS is a Docker-style cgroup v1 mount with a combined cpu,cpuacct dir.
func v1FS(extra map[string]string) fstest.MapFS {
	m := fstest.MapFS{
		"proc/stat": file(procStat8),
		"sys/fs/cgroup/memory/memory.limit_in_bytes":  file("536870912\n"),
		"sys/fs/cgroup/memory/memory.usage_in_bytes":  file("209715200\n"),
		"sys/fs/cgroup/memory/memory.stat":            file("cache 100\ninactive_file 5\ntotal_inactive_file 104857600\n"),
		"sys/fs/cgroup/cpu,cpuacct/cpu.cfs_quota_us":  file("150000\n"),
		"sys/fs/cgroup/cpu,cpuacct/cpu.cfs_period_us": file("100000\n"),
		"sys/fs/cgroup/cpu,cpuacct/cpuacct.usage":     file("5000000000\n"),
	}
	for k, v := range extra {
		if v == "" {
			delete(m, k)
			continue
		}
		m[k] = file(v)
	}
	return m
}

func TestCgroupProbeLimits(t *testing.T) {
	for _, tc := range []struct {
		name     string
		fsys     fstest.MapFS
		allowed  int
		memLimit uint64
		cpus     float64
		version  cgroupVersion
	}{
		{"v2 limits", v2FS(nil), 8, 256 << 20, 0.5, cgroupV2},
		{"v2 quota above allowed cpus", v2FS(map[string]string{"sys/fs/cgroup/cpu.max": "400000 100000"}), 2, 256 << 20, 2, cgroupV2},
		{"v2 host root: no limit files", v2FS(map[string]string{"sys/fs/cgroup/cgroup.type": "", "sys/fs/cgroup/memory.max": "", "sys/fs/cgroup/cpu.max": ""}), 8, 0, 0, cgroupV2},
		{"v2 max", v2FS(map[string]string{"sys/fs/cgroup/memory.max": "max", "sys/fs/cgroup/cpu.max": "max 100000"}), 8, 0, 0, cgroupV2},
		{"v2 limit at host ram", v2FS(map[string]string{"sys/fs/cgroup/memory.max": "17179869184"}), 8, 0, 0.5, cgroupV2},
		{"v2 cpuset only", v2FS(map[string]string{"sys/fs/cgroup/cpu.max": "max 100000", "sys/fs/cgroup/cpuset.cpus.effective": "0-1"}), 2, 256 << 20, 2, cgroupV2},
		{"v2 cpuset only, host cpus unknown", v2FS(map[string]string{"sys/fs/cgroup/cpu.max": "max 100000", "sys/fs/cgroup/cpuset.cpus.effective": "0-1", "proc/stat": ""}), 2, 256 << 20, 0, cgroupV2},
		{"v2 cpuset narrower than affinity", v2FS(map[string]string{"sys/fs/cgroup/cpu.max": "max 100000", "sys/fs/cgroup/cpuset.cpus.effective": "2,5-6"}), 8, 256 << 20, 3, cgroupV2},
		{"v2 quota capped by cpuset", v2FS(map[string]string{"sys/fs/cgroup/cpu.max": "400000 100000", "sys/fs/cgroup/cpuset.cpus.effective": "0-2"}), 8, 256 << 20, 3, cgroupV2},
		// A pinned agent on a host (taskset, CPUAffinity=, isolcpus): the
		// mounted cgroup is the root, its counter is the whole machine's, so
		// a narrow affinity alone must keep host CPU.
		{"v2 host root with narrow affinity", v2FS(map[string]string{"sys/fs/cgroup/cgroup.type": "", "sys/fs/cgroup/memory.max": "", "sys/fs/cgroup/cpu.max": "", "sys/fs/cgroup/cpuset.cpus.effective": "0-7"}), 2, 0, 0, cgroupV2},
		// A cpuset partition or isolcpus can shrink the root's effective set
		// below the host's CPUs; the root's counter is still the machine's.
		{"v2 host root with a narrow effective cpuset", v2FS(map[string]string{"sys/fs/cgroup/cgroup.type": "", "sys/fs/cgroup/memory.max": "", "sys/fs/cgroup/cpu.max": "", "sys/fs/cgroup/cpuset.cpus.effective": "0-3"}), 8, 0, 0, cgroupV2},
		// The agent pinned to one CPU inside a 4-CPU container measures the
		// container against its cpuset, not against its own affinity.
		{"v2 pinned agent in a cpuset container", v2FS(map[string]string{"sys/fs/cgroup/cpu.max": "max 100000", "sys/fs/cgroup/cpuset.cpus.effective": "0-3"}), 1, 256 << 20, 4, cgroupV2},
		{"v2 host root without cpuset file, narrow affinity", v2FS(map[string]string{"sys/fs/cgroup/cgroup.type": "", "sys/fs/cgroup/memory.max": "", "sys/fs/cgroup/cpu.max": ""}), 2, 0, 0, cgroupV2},
		{"v2 malformed cpuset", v2FS(map[string]string{"sys/fs/cgroup/cpu.max": "max 100000", "sys/fs/cgroup/cpuset.cpus.effective": "0-x"}), 2, 256 << 20, 0, cgroupV2},
		{"v2 malformed", v2FS(map[string]string{"sys/fs/cgroup/memory.max": "lots", "sys/fs/cgroup/cpu.max": "50000"}), 8, 0, 0, cgroupV2},
		{"v2 zero quota", v2FS(map[string]string{"sys/fs/cgroup/cpu.max": "0 100000"}), 8, 256 << 20, 0, cgroupV2},
		{"v2 unreadable usage", v2FS(map[string]string{"sys/fs/cgroup/memory.current": "", "sys/fs/cgroup/cpu.stat": "user_usec 1\n"}), 8, 0, 0, cgroupV2},
		{"v1 limits", v1FS(nil), 8, 512 << 20, 1.5, cgroupV1},
		{"v1 unlimited", v1FS(map[string]string{"sys/fs/cgroup/memory/memory.limit_in_bytes": v1Unlimited, "sys/fs/cgroup/cpu,cpuacct/cpu.cfs_quota_us": "-1"}), 8, 0, 0, cgroupV1},
		{"v1 separate cpu and cpuacct dirs", fstest.MapFS{
			"proc/stat":                           file(procStat8),
			"sys/fs/cgroup/cpu/cpu.cfs_quota_us":  file("200000"),
			"sys/fs/cgroup/cpu/cpu.cfs_period_us": file("100000"),
			"sys/fs/cgroup/cpuacct/cpuacct.usage": file("42"),
		}, 8, 0, 2, cgroupV1},
		{"v1 cpuset only", v1FS(map[string]string{"sys/fs/cgroup/cpu,cpuacct/cpu.cfs_quota_us": "-1", "sys/fs/cgroup/cpuset/cpuset.effective_cpus": "0-3"}), 4, 512 << 20, 4, cgroupV1},
		{"v1 host root with narrow affinity", v1FS(map[string]string{"sys/fs/cgroup/memory/memory.limit_in_bytes": v1Unlimited, "sys/fs/cgroup/cpu,cpuacct/cpu.cfs_quota_us": "-1", "sys/fs/cgroup/cpuset/cpuset.effective_cpus": "0-7"}), 2, 0, 0, cgroupV1},
		{"v1 malformed", v1FS(map[string]string{"sys/fs/cgroup/memory/memory.limit_in_bytes": "-", "sys/fs/cgroup/cpu,cpuacct/cpu.cfs_period_us": "0"}), 8, 0, 0, cgroupV1},
		{"no cgroup", fstest.MapFS{"proc/stat": file(procStat8)}, 2, 0, 0, cgroupNone},
	} {
		c := newCgroupProbe(tc.fsys, hostMem, tc.allowed)
		if c.memLimit != tc.memLimit || c.cpus != tc.cpus || c.layout.version != tc.version {
			t.Errorf("%s: memLimit=%d cpus=%v version=%d, want %d %v %d",
				tc.name, c.memLimit, c.cpus, c.layout.version, tc.memLimit, tc.cpus, tc.version)
		}
	}
}

func TestCgroupProbeUsage(t *testing.T) {
	v2 := newCgroupProbe(v2FS(nil), hostMem, 8)
	if used, err := v2.memUsed(); err != nil || used != 100<<20-20<<20 {
		t.Errorf("v2 memUsed = %d, %v, want %d", used, err, 80<<20)
	}
	if u, err := v2.cpuUsage(); err != nil || u != 123456*time.Microsecond {
		t.Errorf("v2 cpuUsage = %v, %v", u, err)
	}
	v1 := newCgroupProbe(v1FS(nil), hostMem, 8)
	if used, err := v1.memUsed(); err != nil || used != 100<<20 {
		t.Errorf("v1 memUsed = %d, %v, want %d", used, err, 100<<20)
	}
	if u, err := v1.cpuUsage(); err != nil || u != 5*time.Second {
		t.Errorf("v1 cpuUsage = %v, %v", u, err)
	}
	// Inactive cache larger than usage (counters read at different moments)
	// clamps at 0.
	c := newCgroupProbe(v2FS(map[string]string{"sys/fs/cgroup/memory.stat": "inactive_file 999999999\n"}), hostMem, 8)
	if used, err := c.memUsed(); err != nil || used != 0 {
		t.Errorf("clamped memUsed = %d, %v", used, err)
	}
}

func TestCgroupMemoryUsage(t *testing.T) {
	if got, want := cgroupMemoryUsage(64, 256), (Usage{UsedBytes: 64, TotalBytes: 256, UsedPercent: 25}); got != want {
		t.Errorf("cgroupMemoryUsage = %+v, want %+v", got, want)
	}
	if got := cgroupMemoryUsage(300, 256); got.UsedPercent != 100 {
		t.Errorf("over limit percent = %v, want 100", got.UsedPercent)
	}
}

func TestCgroupBusyPercent(t *testing.T) {
	s := time.Second
	for _, tc := range []struct {
		name         string
		u1, u2, wall time.Duration
		cpus         float64
		want         float64
	}{
		{"half of half a cpu", 0, s / 4, s, 0.5, 50},
		{"two busy cores on 0.5 quota", 0, s / 2, s, 0.5, 100},
		{"throttling overshoot clamps", 0, 2 * s, s, 0.5, 100},
		{"two of four cpus", 0, 2 * s, s, 4, 50},
		{"counter went back", s, 0, s, 1, 0},
		{"no wall time", 0, s, 0, 1, 0},
		{"no cpus", 0, s, s, 0, 0},
	} {
		if got := cgroupBusyPercent(tc.u1, tc.u2, tc.wall, tc.cpus); got != tc.want {
			t.Errorf("%s: cgroupBusyPercent = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestCountHostCPUs(t *testing.T) {
	if n := countHostCPUs(fstest.MapFS{"proc/stat": file(procStat8)}); n != 8 {
		t.Errorf("countHostCPUs = %d, want 8", n)
	}
	if n := countHostCPUs(fstest.MapFS{}); n != 0 {
		t.Errorf("countHostCPUs(no /proc/stat) = %d, want 0", n)
	}
}

func TestSystemProbeUsesCgroup(t *testing.T) {
	// With cgroup limits the probe answers from the cgroup, not the host.
	p := &systemProbe{cg: newCgroupProbe(v2FS(nil), hostMem, 8)}
	m, err := p.Memory(t.Context())
	if err != nil || m.TotalBytes != 256<<20 || m.UsedBytes != 80<<20 {
		t.Fatalf("Memory = %+v, %v", m, err)
	}
	s, err := p.sampleCPU(t.Context(), true)
	if err != nil || s.cgroup != 123456*time.Microsecond || len(s.cores) != 0 {
		t.Fatalf("sampleCPU = %+v, %v", s, err)
	}
}

func TestParseCPUList(t *testing.T) {
	for in, want := range map[string]int{"": 0, "0": 1, "0-3": 4, "0-3,8,10-11": 7, "5-5": 1} {
		if n, err := parseCPUList(in); err != nil || n != want {
			t.Errorf("parseCPUList(%q) = %d, %v, want %d", in, n, err, want)
		}
	}
	for _, in := range []string{"x", "3-1", "0-", "-1", "0,,1"} {
		if _, err := parseCPUList(in); err == nil {
			t.Errorf("parseCPUList(%q) succeeded, want an error", in)
		}
	}
}

func TestSystemProbeCPUFromCgroup(t *testing.T) {
	// The cgroup branch of CPU averages the cgroup's own counter over the wall
	// time between calls, against the quota (0.5 CPUs here), and never reads
	// or reports per-core host counters.
	fsys := v2FS(nil)
	coreReads := 0
	p := &systemProbe{
		cg: newCgroupProbe(fsys, hostMem, 8),
		readCPUPerCore: func(context.Context) ([]cpu.TimesStat, error) {
			coreReads++
			return nil, nil
		},
	}
	if u, err := p.CPU(t.Context(), true); err != nil || u.Percent != 0 || len(u.Cores) != 0 {
		t.Fatalf("idle CPU = %+v, %v, want 0 and no cores", u, err)
	}
	// Far more CPU time than 0.5 CPUs can use in the window: clamps at 100.
	fsys["sys/fs/cgroup/cpu.stat"] = file("usage_usec 999999999999\n")
	if u, err := p.CPU(t.Context(), true); err != nil || u.Percent != 100 || len(u.Cores) != 0 {
		t.Fatalf("busy CPU = %+v, %v, want 100 and no cores", u, err)
	}
	if coreReads != 0 {
		t.Errorf("per-core reader called %d times under container CPU limit, want 0", coreReads)
	}
	// A counter that disappears is an error, never a silent host reading.
	delete(fsys, "sys/fs/cgroup/cpu.stat")
	if _, err := p.CPU(t.Context(), true); err == nil {
		t.Fatal("CPU without cpu.stat succeeded, want an error")
	}
}

func TestSystemProbeContainerMemoryOnlyStillReportsCores(t *testing.T) {
	// A container with only a memory limit (no CPU quota or narrower cpuset)
	// uses host CPU counters and still reports per-core shares.
	fsys := v2FS(map[string]string{"sys/fs/cgroup/cpu.max": "max 100000"})
	cg := newCgroupProbe(fsys, hostMem, 8)
	if cg.memLimit == 0 || cg.cpus != 0 {
		t.Fatalf("cgroup = memLimit:%d cpus:%v, want memory limit only", cg.memLimit, cg.cpus)
	}
	totals := []cpu.TimesStat{cpuStat("cpu-total", 0, 100), cpuStat("cpu-total", 50, 150)}
	cores := [][]cpu.TimesStat{
		{cpuStat("cpu0", 0, 100), cpuStat("cpu1", 0, 100)},
		{cpuStat("cpu0", 25, 175), cpuStat("cpu1", 75, 125)},
	}
	ti, ci := 0, 0
	p := newSystemProbe(
		cg,
		func(context.Context) (cpu.TimesStat, error) {
			v := totals[ti]
			ti++
			return v, nil
		},
		func(context.Context) ([]cpu.TimesStat, error) {
			v := cores[ci]
			ci++
			return v, nil
		},
	)
	p.goos = "linux"
	p.noWait = true
	u, err := p.CPU(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	if u.Percent != 50 || !slices.Equal(u.Cores, []CoreUsage{{Index: 0, Percent: 25}, {Index: 1, Percent: 75}}) {
		t.Errorf("CPU = %+v, want 50%% and cores 0=25%%, 1=75%%", u)
	}
}

func TestSystemProbeMemoryErrorKeepsLimit(t *testing.T) {
	// A cgroup memory read that fails after construction is an error, not a
	// one-round switch to host RAM (which would resolve a standing issue).
	fsys := v2FS(nil)
	p := &systemProbe{cg: newCgroupProbe(fsys, hostMem, 8)}
	delete(fsys, "sys/fs/cgroup/memory.current")
	if u, err := p.Memory(t.Context()); err == nil {
		t.Fatalf("Memory = %+v, want an error", u)
	}
}
