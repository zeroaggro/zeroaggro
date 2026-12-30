package collector

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/mem"
)

// SysProbe reads host-level counters. It is the seam between the collectors
// and the operating system: production uses NewSystemProbe, tests use fakes.
type SysProbe interface {
	// CPU is the busy share of all cores, in [0, 100], averaged since the
	// previous call. Inside a container with a CPU limit it is the share of
	// the CPUs the container may use and Cores is empty. When perCore is true
	// and no container CPU limit applies, Cores carries the per-core busy
	// shares of the same sampling window (ascending by Index, Index < 64);
	// when perCore is false, per-core counters are not read.
	CPU(ctx context.Context, perCore bool) (CPUUsage, error)
	// Memory is the physical memory in use. Inside a container with a memory
	// limit it is the container's memory against that limit.
	Memory(ctx context.Context) (Usage, error)
	// Mounts lists the mounted filesystems: on Linux and other Unix systems
	// every mount, pseudo filesystems included; on Windows the drive letters.
	Mounts(ctx context.Context) ([]Mount, error)
	// DiskUsage is the usage of the filesystem that holds path. On Linux it
	// honours the agent user's block quota (see quotaUsage).
	DiskUsage(ctx context.Context, path string) (Usage, error)
	// IsDir reports whether path is a directory (following symlinks). Disk
	// discovery uses it to skip files bind-mounted into a container.
	IsDir(ctx context.Context, path string) (bool, error)
}

// CPUUsage is the CPU busy share over one sampling window.
type CPUUsage struct {
	// Percent is the aggregate busy share of all cores, in [0, 100]. Inside a
	// container with a CPU limit it is the share of the CPUs the container may
	// use.
	Percent float64
	// Cores holds the busy share of each core, ascending by Index, for cores
	// with Index < maxPerCoreCPU. Empty when perCore was false, when measuring
	// against a container CPU limit, or when no core had a usable delta.
	Cores []CoreUsage
}

// CoreUsage is the busy share of one logical OS CPU core over a sampling
// window.
type CoreUsage struct {
	// Index is the decimal OS core number (e.g. 3 for "cpu3"), in
	// [0, maxPerCoreCPU).
	Index int
	// Percent is in [0, 100].
	Percent float64
}

// Usage is how much of a capacity (memory or a filesystem) is in use.
type Usage struct {
	UsedBytes  uint64
	TotalBytes uint64
	// UsedPercent is in [0, 100]. For filesystems it follows df: blocks
	// reserved for root count as unavailable, so it can exceed
	// UsedBytes/TotalBytes.
	UsedPercent float64
}

// Mount is one mounted filesystem.
type Mount struct {
	// Path is the mount point, e.g. "/data" or `C:\`.
	Path   string
	FSType string
	// Device is the backing device or source ("/dev/sda1", "server:/export",
	// "tmpfs"); bind mounts of one block device share it. May be empty, and
	// is empty on Windows, where drive letters are already unique.
	Device string
	// Class is what the operating system says about the drive. Only Windows
	// reports it (GetDriveType); elsewhere it is MountLocal and network
	// filesystems are recognised by FSType.
	Class MountClass
}

// MountClass is the operating system's kind of drive.
type MountClass int

// Mount classes. Auto-discovery monitors only MountLocal.
const (
	MountLocal     MountClass = iota // fixed disk (or unknown)
	MountNetwork                     // mapped network share
	MountRemovable                   // USB stick, card reader
	MountOptical                     // CD/DVD: always reads 100% full
)

// minCPUWindow is the shortest interval CPU averages over. A shorter window
// (e.g. the first round right after startup with -once) gives a noisy 0% or
// 100%, so CPU waits until the window has passed.
const minCPUWindow = 500 * time.Millisecond

// maxPerCoreCPU caps per-core CPU reporting to OS core indices 0..63. The
// aggregate still covers all cores.
const maxPerCoreCPU = 64

// systemProbe is the production SysProbe. CPU and memory come from
// gopsutil's cpu (times) and mem packages; cpu.Info is never called because
// it uses WMI on Windows. On Linux inside a container with CPU or memory
// limits they come from the cgroup instead (see cgroup.go). Mounts and
// DiskUsage are per OS: gopsutil's disk package outside Windows
// (probe_other.go), native Win32 calls on Windows (probe_windows.go),
// because gopsutil's Windows disk package writes to the registry in its init
// and silently drops unreadable drives.
type systemProbe struct {
	// cg holds the container limits, read once at construction; its zero
	// value means host values.
	cg cgroupProbe
	// Unexported test seams; nil/empty/false uses production defaults.
	readCPUTotal   func(context.Context) (cpu.TimesStat, error)
	readCPUPerCore func(context.Context) ([]cpu.TimesStat, error)
	goos           string
	noWait         bool

	mu      sync.Mutex
	lastCPU *cpuSample
	lastAt  time.Time
}

// cpuSample is a cumulative CPU counter: host CPU times (aggregate and, when
// read, per-core indexed by OS core number < maxPerCoreCPU), or the cgroup's
// CPU time when the probe measures against a cgroup limit.
type cpuSample struct {
	host   cpu.TimesStat
	cores  map[int]cpu.TimesStat
	cgroup time.Duration
}

// NewSystemProbe returns the production SysProbe. It reads the container
// limits (Linux only) and takes the first CPU sample (aggregate and per-core,
// unless a container CPU limit applies) right away, so the first CPU call
// averages from here.
func NewSystemProbe() SysProbe {
	return newSystemProbe(platformCgroup(), nil, nil)
}

func newSystemProbe(
	cg cgroupProbe,
	readTotal func(context.Context) (cpu.TimesStat, error),
	readPerCore func(context.Context) ([]cpu.TimesStat, error),
) *systemProbe {
	p := &systemProbe{
		cg:             cg,
		readCPUTotal:   readTotal,
		readCPUPerCore: readPerCore,
	}
	if s, err := p.sampleCPU(context.Background(), true); err == nil {
		p.lastCPU, p.lastAt = &s, time.Now()
	}
	return p
}

// hostMemTotal is the host's total RAM, 0 when unknown.
func hostMemTotal() uint64 {
	v, err := mem.VirtualMemory()
	if err != nil {
		return 0
	}
	return v.Total
}

// sampleCPU reads the cumulative CPU counters CPU averages over. A cgroup
// counter that fails after it worked at construction is an error, not a
// silent switch to host times: the two counters cannot be mixed. Under a
// container CPU limit per-core counters are never read; on a host, a per-core
// read failure leaves cores nil so the aggregate is unaffected.
func (p *systemProbe) sampleCPU(ctx context.Context, perCore bool) (cpuSample, error) {
	if p.cg.cpus > 0 {
		u, err := p.cg.cpuUsage()
		if err != nil {
			return cpuSample{}, fmt.Errorf("cgroup cpu usage: %w", err)
		}
		return cpuSample{cgroup: u}, nil
	}
	readTotal := p.readCPUTotal
	if readTotal == nil {
		readTotal = cpuTimes
	}
	t, err := readTotal(ctx)
	if err != nil {
		return cpuSample{}, err
	}
	s := cpuSample{host: t}
	if perCore {
		readCores := p.readCPUPerCore
		if readCores == nil {
			readCores = cpuPerCoreTimes
		}
		if cts, err := readCores(ctx); err == nil {
			s.cores = indexCoreTimes(cts)
		}
	}
	return s, nil
}

func cpuTimes(ctx context.Context) (cpu.TimesStat, error) {
	ts, err := cpu.TimesWithContext(ctx, false)
	if err != nil {
		return cpu.TimesStat{}, fmt.Errorf("cpu times: %w", err)
	}
	if len(ts) != 1 {
		return cpu.TimesStat{}, fmt.Errorf("cpu times: got %d aggregate samples, want 1", len(ts))
	}
	return ts[0], nil
}

func cpuPerCoreTimes(ctx context.Context) ([]cpu.TimesStat, error) {
	ts, err := cpu.TimesWithContext(ctx, true)
	if err != nil {
		return nil, fmt.Errorf("per-core cpu times: %w", err)
	}
	return ts, nil
}

// parseCoreIndex parses the decimal OS core number from a gopsutil
// TimesStat.CPU name (e.g. "cpu3" -> 3). Non-core names such as "cpu-total"
// return false.
func parseCoreIndex(name string) (int, bool) {
	rest, ok := strings.CutPrefix(name, "cpu")
	if !ok || rest == "" || (len(rest) > 1 && rest[0] == '0') {
		return 0, false
	}
	for i := 0; i < len(rest); i++ {
		if rest[i] < '0' || rest[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(rest)
	if err != nil {
		return 0, false
	}
	return n, true
}

func indexCoreTimes(ts []cpu.TimesStat) map[int]cpu.TimesStat {
	var out map[int]cpu.TimesStat
	for _, t := range ts {
		idx, ok := parseCoreIndex(t.CPU)
		if !ok || idx >= maxPerCoreCPU {
			continue
		}
		if out == nil {
			out = make(map[int]cpu.TimesStat, min(len(ts), maxPerCoreCPU))
		}
		out[idx] = t
	}
	return out
}

func coreUsages(prev, cur map[int]cpu.TimesStat, goos string) []CoreUsage {
	if len(prev) == 0 || len(cur) == 0 {
		return nil
	}
	var out []CoreUsage
	for idx, t2 := range cur {
		t1, ok := prev[idx]
		if !ok {
			continue
		}
		pct, ok := coreBusyPercent(t1, t2, goos)
		if !ok {
			continue
		}
		out = append(out, CoreUsage{Index: idx, Percent: pct})
	}
	slices.SortFunc(out, func(a, b CoreUsage) int {
		return cmp.Compare(a.Index, b.Index)
	})
	return out
}

func (p *systemProbe) CPU(ctx context.Context, perCore bool) (CPUUsage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lastCPU == nil {
		s, err := p.sampleCPU(ctx, perCore)
		if err != nil {
			return CPUUsage{}, err
		}
		p.lastCPU, p.lastAt = &s, time.Now()
	}
	if !p.noWait {
		if wait := minCPUWindow - time.Since(p.lastAt); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return CPUUsage{}, ctx.Err()
			case <-timer.C:
			}
		}
	}
	s, err := p.sampleCPU(ctx, perCore)
	if err != nil {
		return CPUUsage{}, err
	}
	at := time.Now()
	var u CPUUsage
	if p.cg.cpus > 0 {
		u.Percent = cgroupBusyPercent(p.lastCPU.cgroup, s.cgroup, at.Sub(p.lastAt), p.cg.cpus)
	} else {
		goos := p.goos
		if goos == "" {
			goos = runtime.GOOS
		}
		u.Percent = busyPercent(p.lastCPU.host, s.host, goos)
		if perCore {
			u.Cores = coreUsages(p.lastCPU.cores, s.cores, goos)
		}
	}
	p.lastCPU, p.lastAt = &s, at
	return u, nil
}

// cpuTotals returns cumulative total and busy CPU time from a TimesStat,
// matching gopsutil's cpu.Percent: idle and iowait are not busy, and on
// Linux guest time is already part of user time.
func cpuTotals(t cpu.TimesStat, goos string) (total, busy float64) {
	total = t.Total()
	if goos == "linux" {
		total -= t.Guest + t.GuestNice
	}
	return total, total - t.Idle - t.Iowait
}

// busyPercent is the aggregate busy share between two cumulative CPU time
// samples, in [0, 100].
func busyPercent(t1, t2 cpu.TimesStat, goos string) float64 {
	all1, busy1 := cpuTotals(t1, goos)
	all2, busy2 := cpuTotals(t2, goos)
	switch {
	case busy2 <= busy1:
		return 0
	case all2 <= all1:
		return 100
	}
	return min(100, max(0, (busy2-busy1)/(all2-all1)*100))
}

// cpuTimeNoise is the rounding error, in seconds, tolerated in a difference
// of cumulative CPU times. Busy time is total minus idle, so after months of
// uptime a fully idle core can seem to lose a few nanoseconds.
const cpuTimeNoise = 1e-6

// coreBusyPercent is the busy share of one core between two cumulative CPU
// time samples, in [0, 100]. ok is false when there is no usable delta
// (no total time passed, counters went backwards, or non-finite values), so
// the core is left out of that round. A truly idle core (total advanced, busy
// did not) returns 0, true.
func coreBusyPercent(t1, t2 cpu.TimesStat, goos string) (float64, bool) {
	all1, busy1 := cpuTotals(t1, goos)
	all2, busy2 := cpuTotals(t2, goos)
	dAll := all2 - all1
	dBusy := busy2 - busy1
	if !(dAll > cpuTimeNoise) || !(dBusy >= -cpuTimeNoise) || math.IsInf(dAll, 0) || math.IsInf(dBusy, 0) {
		return 0, false
	}
	return min(100, max(0, dBusy/dAll*100)), true
}

// Memory is the cgroup's memory against its limit when one is set,
// otherwise the host's. A cgroup read that fails after it worked at
// construction is an error, not a host reading: switching the total from the
// limit to the host's RAM for one round would resolve and reopen a standing
// memory issue.
func (p *systemProbe) Memory(ctx context.Context) (Usage, error) {
	if p.cg.memLimit > 0 {
		used, err := p.cg.memUsed()
		if err != nil {
			return Usage{}, fmt.Errorf("cgroup memory: %w", err)
		}
		return cgroupMemoryUsage(used, p.cg.memLimit), nil
	}
	v, err := mem.VirtualMemoryWithContext(ctx)
	if err != nil {
		return Usage{}, fmt.Errorf("memory: %w", err)
	}
	return Usage{UsedBytes: v.Used, TotalBytes: v.Total, UsedPercent: v.UsedPercent}, nil
}
