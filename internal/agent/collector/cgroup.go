package collector

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"strconv"
	"strings"
	"time"
)

// Container limits. Inside a container (Docker, Podman, Kubernetes) the
// host's /proc shows the host's CPUs and RAM, so the agent reads its cgroup
// limits instead. Only the cgroup mounted at /sys/fs/cgroup is read, never
// the path from /proc/self/cgroup: with a private cgroup namespace (the
// cgroup v2 default) or Docker on cgroup v1 that mount is the container's
// own cgroup; on a host it is the root cgroup, which has no limits, so a
// systemd MemoryMax on the agent's own service never turns host metrics into
// service metrics.
//
// Known limit: a cgroup v2 container run with --cgroupns=host sees the host
// root at /sys/fs/cgroup and reports host values.
//
// The functions here are pure (they read an fs.FS rooted at "/") so tests run
// on every OS; cgroup_linux.go wires them to the real filesystem.

// cgroupRoot is the cgroup mount, relative to the filesystem root.
const cgroupRoot = "sys/fs/cgroup"

// cgroupVersion is the cgroup hierarchy mounted at /sys/fs/cgroup.
type cgroupVersion int

const (
	cgroupNone cgroupVersion = iota // no readable cgroup
	cgroupV1                        // one directory per controller
	cgroupV2                        // unified hierarchy
)

// cgroupLayout locates the controller directories of the mounted cgroup.
// A directory is "" when its controller is not mounted. On v2 all three are
// cgroupRoot.
type cgroupLayout struct {
	version    cgroupVersion
	memDir     string
	cpuDir     string // cpu.max (v2) or cpu.cfs_quota_us (v1)
	cpuacctDir string // cpu.stat (v2) or cpuacct.usage (v1)
}

// findCgroupLayout detects the cgroup version mounted at /sys/fs/cgroup.
func findCgroupLayout(fsys fs.FS) cgroupLayout {
	if fileExists(fsys, cgroupRoot+"/cgroup.controllers") {
		return cgroupLayout{version: cgroupV2, memDir: cgroupRoot, cpuDir: cgroupRoot, cpuacctDir: cgroupRoot}
	}
	l := cgroupLayout{version: cgroupV1}
	if fileExists(fsys, cgroupRoot+"/memory/memory.limit_in_bytes") {
		l.memDir = cgroupRoot + "/memory"
	}
	for _, d := range []string{"cpu,cpuacct", "cpu"} {
		if fileExists(fsys, cgroupRoot+"/"+d+"/cpu.cfs_quota_us") {
			l.cpuDir = cgroupRoot + "/" + d
			break
		}
	}
	for _, d := range []string{"cpu,cpuacct", "cpuacct"} {
		if fileExists(fsys, cgroupRoot+"/"+d+"/cpuacct.usage") {
			l.cpuacctDir = cgroupRoot + "/" + d
			break
		}
	}
	if l.memDir == "" && l.cpuDir == "" && l.cpuacctDir == "" {
		return cgroupLayout{}
	}
	return l
}

// cgroupProbe reads CPU and memory from the agent's cgroup. Its limits are
// read once, at construction: they rarely change at runtime, and switching
// the CPU source mid-run would mix counters. The zero value (and a nil
// fsys) means host values for both.
type cgroupProbe struct {
	fsys   fs.FS
	layout cgroupLayout
	// memLimit is the memory limit in bytes; 0 means host memory.
	memLimit uint64
	// cpus is how many CPUs' worth of time the cgroup may use (quota and
	// allowed CPUs); 0 means host CPU.
	cpus float64
}

// newCgroupProbe reads the limits of the cgroup mounted in fsys. hostMem is
// the host's total RAM, allowedCPUs the CPUs this process may run on
// (runtime.NumCPU, which honours affinity and cpusets). Any limit that is
// absent, unreadable or not below the host's capacity is left at host
// values, as is a limit whose usage counter cannot be read.
func newCgroupProbe(fsys fs.FS, hostMem uint64, allowedCPUs int) cgroupProbe {
	c := cgroupProbe{fsys: fsys, layout: findCgroupLayout(fsys)}
	if c.layout.version == cgroupNone {
		return cgroupProbe{}
	}
	if lim, ok, err := c.readMemLimit(); err == nil && ok && hostMem > 0 && lim < hostMem {
		c.memLimit = lim
		if _, err := c.memUsed(); err != nil {
			c.memLimit = 0
		}
	}
	quota, _, err := c.readCPUQuota()
	if err != nil {
		quota = 0
	}
	if cpus, ok := cgroupCPUs(quota, c.cpusetCount(), allowedCPUs, countHostCPUs(fsys)); ok {
		c.cpus = cpus
		if _, err := c.cpuUsage(); err != nil {
			c.cpus = 0
		}
	}
	return c
}

// cgroupCPUs is the CPU capacity to measure against, and whether the
// cgroup's own usage counter applies: a quota is set (quota > 0, in CPUs),
// or the cgroup's own cpuset (cpusetCPUs, 0 when unknown) holds fewer CPUs
// than the host has. The process affinity (allowedCPUs) only narrows the
// capacity, it never selects the cgroup counter: on a host the mounted
// cgroup is the root, whose usage counter is the whole machine's, so an
// agent pinned with taskset, CPUAffinity= or isolcpus must keep host values.
// The capacity is the smaller of the quota and the cpuset; the allowed CPUs
// stand in for the cpuset only when it is unknown (an agent pinned inside a
// container must not shrink the whole container's capacity). hostCPUs <= 0
// means unknown.
func cgroupCPUs(quota float64, cpusetCPUs, allowedCPUs, hostCPUs int) (float64, bool) {
	limited := quota > 0 || cpusetCPUs > 0 && hostCPUs > 0 && cpusetCPUs < hostCPUs
	if !limited {
		return 0, false
	}
	cpus := math.Inf(1)
	if quota > 0 {
		cpus = quota
	}
	if n := cpusetCPUs; n > 0 || allowedCPUs > 0 {
		if n <= 0 {
			n = allowedCPUs
		}
		cpus = min(cpus, float64(n))
	}
	if math.IsInf(cpus, 1) {
		return 0, false
	}
	return cpus, true
}

// cpusetCount is the number of CPUs in the cgroup's own cpuset (v2
// cpuset.cpus.effective, v1 cpuset/cpuset.effective_cpus), 0 when unknown.
// On v2 the root cgroup (a host, or a container with --cgroupns=host) is
// skipped: cpuset partitions and isolcpus can leave its effective set
// smaller than the host's CPUs although its counter is the whole machine's.
// Only non-root v2 cgroups have cgroup.type. On v1 the root cpuset holds
// every CPU.
func (c cgroupProbe) cpusetCount() int {
	name := cgroupRoot + "/cpuset.cpus.effective"
	if c.layout.version == cgroupV1 {
		name = cgroupRoot + "/cpuset/cpuset.effective_cpus"
	} else if !fileExists(c.fsys, cgroupRoot+"/cgroup.type") {
		return 0
	}
	s, err := readTrimmed(c.fsys, name)
	if err != nil {
		return 0
	}
	n, err := parseCPUList(s)
	if err != nil {
		return 0
	}
	return n
}

// parseCPUList counts the CPUs in a kernel CPU list such as "0-3,8,10-11".
func parseCPUList(s string) (int, error) {
	if s == "" {
		return 0, nil
	}
	n := 0
	for _, part := range strings.Split(s, ",") {
		lo, hi, isRange := strings.Cut(part, "-")
		a, err := strconv.Atoi(lo)
		if err != nil || a < 0 {
			return 0, fmt.Errorf("cpu list %q: bad entry %q", s, part)
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(hi); err != nil || b < a {
				return 0, fmt.Errorf("cpu list %q: bad range %q", s, part)
			}
		}
		n += b - a + 1
	}
	return n, nil
}

// readMemLimit is the memory limit; ok is false when there is none (v2
// "max" or no memory.max, as in the root cgroup). A v1 limit at or above the
// host's RAM (the unlimited default is close to 2^63) is dropped by the
// host-memory comparison in newCgroupProbe.
func (c cgroupProbe) readMemLimit() (limit uint64, ok bool, err error) {
	switch {
	case c.layout.version == cgroupV2:
		s, err := readTrimmed(c.fsys, c.layout.memDir+"/memory.max")
		if errors.Is(err, fs.ErrNotExist) {
			return 0, false, nil
		}
		if err != nil {
			return 0, false, err
		}
		return parseCgroupMax(s)
	case c.layout.memDir != "":
		v, err := readUint(c.fsys, c.layout.memDir+"/memory.limit_in_bytes")
		if err != nil {
			return 0, false, err
		}
		return v, true, nil
	}
	return 0, false, nil
}

// parseCgroupMax parses a v2 limit: a number, or "max" for none.
func parseCgroupMax(s string) (uint64, bool, error) {
	if s == "max" {
		return 0, false, nil
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("cgroup limit %q: %w", s, err)
	}
	return v, true, nil
}

// readCPUQuota is the CPU quota in CPUs (quota/period); ok is false when
// there is none (v2 "max", v1 -1, or no cpu controller).
func (c cgroupProbe) readCPUQuota() (cpus float64, ok bool, err error) {
	switch {
	case c.layout.version == cgroupV2:
		s, err := readTrimmed(c.fsys, c.layout.cpuDir+"/cpu.max")
		if errors.Is(err, fs.ErrNotExist) {
			return 0, false, nil
		}
		if err != nil {
			return 0, false, err
		}
		return parseCPUMax(s)
	case c.layout.cpuDir != "":
		qs, err := readTrimmed(c.fsys, c.layout.cpuDir+"/cpu.cfs_quota_us")
		if err != nil {
			return 0, false, err
		}
		quota, err := strconv.ParseInt(qs, 10, 64)
		if err != nil {
			return 0, false, fmt.Errorf("cpu.cfs_quota_us %q: %w", qs, err)
		}
		if quota < 0 {
			return 0, false, nil
		}
		period, err := readUint(c.fsys, c.layout.cpuDir+"/cpu.cfs_period_us")
		if err != nil {
			return 0, false, err
		}
		return cpuQuota(uint64(quota), period)
	}
	return 0, false, nil
}

// parseCPUMax parses v2 cpu.max: "<quota|max> <period>".
func parseCPUMax(s string) (float64, bool, error) {
	f := strings.Fields(s)
	if len(f) != 2 {
		return 0, false, fmt.Errorf("cpu.max %q: want quota and period", s)
	}
	if f[0] == "max" {
		return 0, false, nil
	}
	quota, err := strconv.ParseUint(f[0], 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("cpu.max %q: %w", s, err)
	}
	period, err := strconv.ParseUint(f[1], 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("cpu.max %q: %w", s, err)
	}
	return cpuQuota(quota, period)
}

func cpuQuota(quota, period uint64) (float64, bool, error) {
	if quota == 0 || period == 0 {
		return 0, false, fmt.Errorf("cpu quota %d/%d: must be positive", quota, period)
	}
	return float64(quota) / float64(period), true, nil
}

// memUsed is the cgroup's memory in use: usage minus inactive page cache
// (like docker stats), clamped at 0.
func (c cgroupProbe) memUsed() (uint64, error) {
	usageFile, statKey := "/memory.current", "inactive_file"
	if c.layout.version == cgroupV1 {
		usageFile, statKey = "/memory.usage_in_bytes", "total_inactive_file"
	}
	usage, err := readUint(c.fsys, c.layout.memDir+usageFile)
	if err != nil {
		return 0, err
	}
	stat, err := fs.ReadFile(c.fsys, c.layout.memDir+"/memory.stat")
	if err != nil {
		return 0, err
	}
	inactive, err := statValue(stat, statKey)
	if err != nil {
		return 0, fmt.Errorf("memory.stat: %w", err)
	}
	if inactive >= usage {
		return 0, nil
	}
	return usage - inactive, nil
}

// cgroupMemoryUsage is the Usage of used bytes against limit (> 0).
func cgroupMemoryUsage(used, limit uint64) Usage {
	return Usage{
		UsedBytes:   used,
		TotalBytes:  limit,
		UsedPercent: min(100, float64(used)/float64(limit)*100),
	}
}

// cpuUsage is the cgroup's cumulative CPU time.
func (c cgroupProbe) cpuUsage() (time.Duration, error) {
	if c.layout.version == cgroupV1 {
		ns, err := readUint(c.fsys, c.layout.cpuacctDir+"/cpuacct.usage")
		if err != nil {
			return 0, err
		}
		return durationOf(ns, time.Nanosecond), nil
	}
	stat, err := fs.ReadFile(c.fsys, c.layout.cpuacctDir+"/cpu.stat")
	if err != nil {
		return 0, err
	}
	us, err := statValue(stat, "usage_usec")
	if err != nil {
		return 0, fmt.Errorf("cpu.stat: %w", err)
	}
	return durationOf(us, time.Microsecond), nil
}

func durationOf(n uint64, unit time.Duration) time.Duration {
	if n > uint64(math.MaxInt64/int64(unit)) {
		return math.MaxInt64
	}
	return time.Duration(n) * unit
}

// cgroupBusyPercent is the share of cpus CPUs the cgroup used between two
// usage samples wall apart, in [0, 100].
func cgroupBusyPercent(u1, u2, wall time.Duration, cpus float64) float64 {
	if u2 <= u1 || wall <= 0 || cpus <= 0 {
		return 0
	}
	return min(100, float64(u2-u1)/(float64(wall)*cpus)*100)
}

// countHostCPUs counts the host's CPUs (the cpuN lines of /proc/stat, which
// a container sees unchanged); 0 when unknown.
func countHostCPUs(fsys fs.FS) int {
	data, err := fs.ReadFile(fsys, "proc/stat")
	if err != nil {
		return 0
	}
	n := 0
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		name, _, _ := strings.Cut(sc.Text(), " ")
		if rest, ok := strings.CutPrefix(name, "cpu"); ok && rest != "" {
			if _, err := strconv.Atoi(rest); err == nil {
				n++
			}
		}
	}
	return n
}

// statValue is the value of key in a "key value" per line file
// (memory.stat, cpu.stat).
func statValue(data []byte, key string) (uint64, error) {
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), " ")
		if !ok || k != key {
			continue
		}
		n, err := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("%s %q: %w", key, v, err)
		}
		return n, nil
	}
	return 0, fmt.Errorf("%s: not found", key)
}

func readTrimmed(fsys fs.FS, name string) (string, error) {
	data, err := fs.ReadFile(fsys, name)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

func readUint(fsys fs.FS, name string) (uint64, error) {
	s, err := readTrimmed(fsys, name)
	if err != nil {
		return 0, err
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", name, err)
	}
	return v, nil
}

func fileExists(fsys fs.FS, name string) bool {
	_, err := fs.Stat(fsys, name)
	return err == nil
}
