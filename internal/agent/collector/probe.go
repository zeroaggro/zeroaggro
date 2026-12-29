package collector

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/mem"
)

// SysProbe reads host-level counters. It is the seam between the collectors
// and the operating system: production uses NewSystemProbe, tests use fakes.
type SysProbe interface {
	// CPUPercent is the busy share of all cores, in [0, 100], averaged since
	// the previous call. Inside a container with a CPU limit it is the share
	// of the CPUs the container may use.
	CPUPercent(ctx context.Context) (float64, error)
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

// minCPUWindow is the shortest interval CPUPercent averages over. A shorter
// window (e.g. the first round right after startup with -once) gives a noisy
// 0% or 100%, so CPUPercent waits until the window has passed.
const minCPUWindow = 500 * time.Millisecond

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
	cg      cgroupProbe
	mu      sync.Mutex
	lastCPU *cpuSample
	lastAt  time.Time
}

// cpuSample is a cumulative CPU counter: host CPU times, or the cgroup's CPU
// time when the probe measures against a cgroup limit.
type cpuSample struct {
	host   cpu.TimesStat
	cgroup time.Duration
}

// NewSystemProbe returns the production SysProbe. It reads the container
// limits (Linux only) and takes the first CPU sample right away, so the
// first CPUPercent averages from here.
func NewSystemProbe() SysProbe {
	p := &systemProbe{cg: platformCgroup()}
	if s, err := p.sampleCPU(context.Background()); err == nil {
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

// sampleCPU reads the cumulative CPU counter CPUPercent averages over.
// A cgroup counter that fails after it worked at construction is an error,
// not a silent switch to host times: the two counters cannot be mixed.
func (p *systemProbe) sampleCPU(ctx context.Context) (cpuSample, error) {
	if p.cg.cpus > 0 {
		u, err := p.cg.cpuUsage()
		if err != nil {
			return cpuSample{}, fmt.Errorf("cgroup cpu usage: %w", err)
		}
		return cpuSample{cgroup: u}, nil
	}
	t, err := cpuTimes(ctx)
	if err != nil {
		return cpuSample{}, err
	}
	return cpuSample{host: t}, nil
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

func (p *systemProbe) CPUPercent(ctx context.Context) (float64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lastCPU == nil {
		s, err := p.sampleCPU(ctx)
		if err != nil {
			return 0, err
		}
		p.lastCPU, p.lastAt = &s, time.Now()
	}
	if wait := minCPUWindow - time.Since(p.lastAt); wait > 0 {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return 0, ctx.Err()
		case <-timer.C:
		}
	}
	s, err := p.sampleCPU(ctx)
	if err != nil {
		return 0, err
	}
	at := time.Now()
	var pct float64
	if p.cg.cpus > 0 {
		pct = cgroupBusyPercent(p.lastCPU.cgroup, s.cgroup, at.Sub(p.lastAt), p.cg.cpus)
	} else {
		pct = busyPercent(p.lastCPU.host, s.host, runtime.GOOS)
	}
	p.lastCPU, p.lastAt = &s, at
	return pct, nil
}

// busyPercent is the busy share between two cumulative CPU time samples,
// computed like gopsutil's cpu.Percent: idle and iowait are not busy, and on
// Linux guest time is already part of user time.
func busyPercent(t1, t2 cpu.TimesStat, goos string) float64 {
	all := func(t cpu.TimesStat) (total, busy float64) {
		total = t.Total()
		if goos == "linux" {
			total -= t.Guest + t.GuestNice
		}
		return total, total - t.Idle - t.Iowait
	}
	all1, busy1 := all(t1)
	all2, busy2 := all(t2)
	switch {
	case busy2 <= busy1:
		return 0
	case all2 <= all1:
		return 100
	}
	return min(100, max(0, (busy2-busy1)/(all2-all1)*100))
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
