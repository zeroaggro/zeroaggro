package collector

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/agent/config"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// FromConfig builds the enabled collectors in config order: CPU, memory,
// disk, clock (always on, reading clock), one per folder, then one per
// local JSON target. log receives collector logs (slog.Default() if nil).
func FromConfig(cfg *config.Config, probe SysProbe, clock ClockStatus, log *slog.Logger) []Collector {
	var out []Collector
	if cfg.CPU.Enabled {
		out = append(out, NewCPU(cfg.CPU, probe))
	}
	if cfg.Memory.Enabled {
		out = append(out, NewMemory(cfg.Memory, probe))
	}
	if cfg.Disk.Enabled {
		out = append(out, NewDisk(cfg.Disk, probe, log))
	}
	out = append(out, NewClock(cfg.Clock, clock))
	for _, f := range cfg.Folders {
		out = append(out, NewFolder(f))
	}
	for _, j := range cfg.LocalJSON {
		out = append(out, NewLocalJSON(j))
	}
	return out
}

// NewCPU returns the CPU usage collector: metric cpu_usage_percent and issue
// cpu:usage.
func NewCPU(cfg config.PercentCollector, probe SysProbe) Collector {
	return &cpuCollector{cfg: cfg, probe: probe}
}

type cpuCollector struct {
	cfg   config.PercentCollector
	probe SysProbe
}

func (c *cpuCollector) Name() string { return string(c.cfg.SourceID) }

func (c *cpuCollector) Collect(ctx context.Context, now time.Time) (Result, error) {
	pct, err := c.probe.CPUPercent(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("cpu: %w", err)
	}
	src := c.cfg.SourceID
	issues := thresholdIssue("cpu:usage", "CPU usage", pct,
		percentThresholds(c.cfg.Warn, c.cfg.Critical), formatPercent,
		"Average busy time of all cores since the previous check.")
	return finish(src, now, issues, []protocol.MetricSample{metric(src, now, "cpu_usage_percent", pct)})
}

// NewMemory returns the physical memory collector: metrics
// memory_usage_percent, memory_used_bytes and memory_total_bytes, and issue
// memory:usage.
func NewMemory(cfg config.PercentCollector, probe SysProbe) Collector {
	return &memoryCollector{cfg: cfg, probe: probe}
}

type memoryCollector struct {
	cfg   config.PercentCollector
	probe SysProbe
}

func (c *memoryCollector) Name() string { return string(c.cfg.SourceID) }

func (c *memoryCollector) Collect(ctx context.Context, now time.Time) (Result, error) {
	u, err := c.probe.Memory(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("memory: %w", err)
	}
	if u.TotalBytes == 0 {
		return Result{}, errors.New("memory: total reported as 0 bytes")
	}
	src := c.cfg.SourceID
	issues := thresholdIssue("memory:usage", "Memory usage", u.UsedPercent,
		percentThresholds(c.cfg.Warn, c.cfg.Critical), formatPercent, usedOf(u))
	return finish(src, now, issues, []protocol.MetricSample{
		metric(src, now, "memory_usage_percent", u.UsedPercent),
		metric(src, now, "memory_used_bytes", float64(u.UsedBytes)),
		metric(src, now, "memory_total_bytes", float64(u.TotalBytes)),
	})
}
