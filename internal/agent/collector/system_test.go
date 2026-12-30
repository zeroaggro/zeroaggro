package collector

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"

	"github.com/zeroaggro/zeroaggro/internal/agent/clockskew"
	"github.com/zeroaggro/zeroaggro/internal/agent/config"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

var now = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

var discardLog = slog.New(slog.DiscardHandler)

// fakeProbe is a scripted SysProbe. The disk collector reads mounts
// concurrently, so the disk methods lock mu.
type fakeProbe struct {
	mu        sync.Mutex
	cpu       CPUUsage
	cpuErr    error
	cpuCalls  []bool
	mem       Usage
	memErr    error
	mounts    []Mount
	mountsErr error
	usage     map[string]Usage
	usageErr  map[string]error
	usageCall []string
	files     map[string]bool  // IsDir reports false
	isDirErr  map[string]error // IsDir fails
	isDirCall []string
	// block, when set for a path, makes DiskUsage wait until it is closed;
	// blockDir does the same for IsDir.
	block    map[string]chan struct{}
	blockDir map[string]chan struct{}
}

func (f *fakeProbe) CPU(_ context.Context, perCore bool) (CPUUsage, error) {
	f.mu.Lock()
	f.cpuCalls = append(f.cpuCalls, perCore)
	f.mu.Unlock()
	if f.cpuErr != nil {
		return CPUUsage{}, f.cpuErr
	}
	u := f.cpu
	if !perCore {
		u.Cores = nil
	}
	return u, nil
}
func (f *fakeProbe) Memory(context.Context) (Usage, error)   { return f.mem, f.memErr }
func (f *fakeProbe) Mounts(context.Context) ([]Mount, error) { return f.mounts, f.mountsErr }
func (f *fakeProbe) DiskUsage(_ context.Context, p string) (Usage, error) {
	f.mu.Lock()
	f.usageCall = append(f.usageCall, p)
	block := f.block[p]
	f.mu.Unlock()
	if block != nil {
		<-block
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.usageErr[p]; err != nil {
		return Usage{}, err
	}
	u, ok := f.usage[p]
	if !ok {
		return Usage{}, fmt.Errorf("statfs %s: no such file or directory", p)
	}
	return u, nil
}

func (f *fakeProbe) IsDir(_ context.Context, p string) (bool, error) {
	f.mu.Lock()
	f.isDirCall = append(f.isDirCall, p)
	block := f.blockDir[p]
	f.mu.Unlock()
	if block != nil {
		<-block
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.isDirErr[p]; err != nil {
		return false, err
	}
	return !f.files[p], nil
}

// usageCalls is the sorted list of DiskUsage calls so far (the disk
// collector reads mounts concurrently, so their order is not fixed).
func (f *fakeProbe) usageCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := slices.Clone(f.usageCall)
	slices.Sort(out)
	return out
}

// checkResult asserts the result is a valid, complete snapshot of source and
// returns its issues keyed by stable key.
func checkResult(t *testing.T, res Result, source protocol.SourceID) map[protocol.StableKey]protocol.Observation {
	t.Helper()
	if res.Snapshot == nil {
		t.Fatal("snapshot is nil")
	}
	if err := res.Snapshot.Validate(); err != nil {
		t.Fatalf("snapshot invalid: %v", err)
	}
	if res.Snapshot.SourceID != source || !res.Snapshot.ObservedAt.Equal(now) || res.Snapshot.Issues == nil {
		t.Fatalf("snapshot = %+v", res.Snapshot)
	}
	for _, m := range res.Metrics {
		if err := m.Validate(); err != nil {
			t.Fatalf("metric %q invalid: %v", m.MetricName, err)
		}
		if m.SourceID != source || !m.Time.Equal(now) {
			t.Fatalf("metric = %+v", m)
		}
	}
	out := map[protocol.StableKey]protocol.Observation{}
	for _, o := range res.Snapshot.Issues {
		out[o.StableKey] = o
	}
	return out
}

func metricValues(res Result) map[string]float64 {
	out := map[string]float64{}
	for _, m := range res.Metrics {
		out[m.MetricName] = m.Value
	}
	return out
}

func percentCfg(id string) config.PercentCollector {
	return config.PercentCollector{Enabled: true, SourceID: protocol.SourceID(id), Warn: 85, Critical: 95}
}

func cpuCfg(id string, perCore bool) config.CPUCollector {
	return config.CPUCollector{Enabled: true, SourceID: protocol.SourceID(id), Warn: 85, Critical: 95, PerCore: perCore}
}

func TestCPUThresholds(t *testing.T) {
	for _, tc := range []struct {
		pct   float64
		sev   protocol.Severity
		title string
	}{
		{0, "", ""},
		{84.99, "", ""},
		{85, protocol.SeverityWarn, "CPU usage at 85% (warn ≥ 85%)"},
		{94.96, protocol.SeverityWarn, "CPU usage at 94.9% (warn ≥ 85%)"}, // never reads as 95%
		{94.99999, protocol.SeverityWarn, "CPU usage at 94.9% (warn ≥ 85%)"},
		{95, protocol.SeverityCritical, "CPU usage at 95% (critical ≥ 95%)"},
		{100, protocol.SeverityCritical, "CPU usage at 100% (critical ≥ 95%)"},
	} {
		t.Run(fmt.Sprint(tc.pct), func(t *testing.T) {
			c := NewCPU(cpuCfg("host/cpu", true), &fakeProbe{cpu: CPUUsage{Percent: tc.pct}})
			if c.Name() != "host/cpu" {
				t.Errorf("Name = %q", c.Name())
			}
			res, err := c.Collect(context.Background(), now)
			if err != nil {
				t.Fatal(err)
			}
			issues := checkResult(t, res, "host/cpu")
			if got := metricValues(res); len(got) != 1 || got["cpu_usage_percent"] != tc.pct {
				t.Errorf("metrics = %v", got)
			}
			if tc.sev == "" {
				if len(issues) != 0 {
					t.Errorf("issues = %v, want all clear", issues)
				}
				return
			}
			o, ok := issues["cpu:usage"]
			if !ok || len(issues) != 1 || o.Severity != tc.sev || o.Title != tc.title {
				t.Errorf("issues = %+v", issues)
			}
		})
	}
}

func TestMemoryThresholds(t *testing.T) {
	const gib = 1 << 30
	for _, tc := range []struct {
		pct float64
		sev protocol.Severity
	}{{50, ""}, {85, protocol.SeverityWarn}, {95, protocol.SeverityCritical}} {
		u := Usage{UsedBytes: uint64(tc.pct * 16 * gib / 100), TotalBytes: 16 * gib, UsedPercent: tc.pct}
		res, err := NewMemory(percentCfg("host/memory"), &fakeProbe{mem: u}).Collect(context.Background(), now)
		if err != nil {
			t.Fatal(err)
		}
		issues := checkResult(t, res, "host/memory")
		m := metricValues(res)
		if len(m) != 3 || m["memory_usage_percent"] != tc.pct || m["memory_used_bytes"] != float64(u.UsedBytes) || m["memory_total_bytes"] != 16*gib {
			t.Errorf("metrics = %v", m)
		}
		o, ok := issues["memory:usage"]
		if tc.sev == "" {
			if ok {
				t.Errorf("%v%%: unexpected issue %+v", tc.pct, o)
			}
			continue
		}
		if !ok || o.Severity != tc.sev || !strings.HasSuffix(o.Detail, " of 16.0 GiB used") {
			t.Errorf("%v%%: issue = %+v", tc.pct, o)
		}
	}
}

func TestCPUAndMemoryProbeErrorsOmitTheSnapshot(t *testing.T) {
	boom := errors.New("boom")
	for name, c := range map[string]Collector{
		"cpu":              NewCPU(cpuCfg("h/cpu", true), &fakeProbe{cpuErr: boom}),
		"memory":           NewMemory(percentCfg("h/memory"), &fakeProbe{memErr: boom}),
		"memory-zero":      NewMemory(percentCfg("h/memory"), &fakeProbe{}),
		"cpu-nan-bug":      NewCPU(cpuCfg("h/cpu", true), &fakeProbe{cpu: CPUUsage{Percent: nan()}}),
		"cpu-inf-bug":      NewCPU(cpuCfg("h/cpu", true), &fakeProbe{cpu: CPUUsage{Percent: inf()}}),
		"cpu-core-nan-bug": NewCPU(cpuCfg("h/cpu", true), &fakeProbe{cpu: CPUUsage{Percent: 10, Cores: []CoreUsage{{Index: 0, Percent: nan()}}}}),
		"memory-nan":       NewMemory(percentCfg("h/memory"), &fakeProbe{mem: Usage{TotalBytes: 1, UsedPercent: nan()}}),
		"memory-error":     NewMemory(percentCfg("h/memory"), &fakeProbe{memErr: context.DeadlineExceeded}),
	} {
		res, err := c.Collect(context.Background(), now)
		if err == nil || res.Snapshot != nil || res.Metrics != nil {
			t.Errorf("%s: res=%+v err=%v, want error and no output", name, res, err)
		}
	}
}

func TestBusyPercent(t *testing.T) {
	t1 := cpu.TimesStat{User: 10, System: 10, Idle: 80, Guest: 5}
	for _, tc := range []struct {
		name string
		t2   cpu.TimesStat
		goos string
		want float64
	}{
		{"half busy", cpu.TimesStat{User: 30, System: 20, Idle: 110, Guest: 5}, "windows", 50},
		{"iowait is idle", cpu.TimesStat{User: 10, System: 10, Idle: 80, Iowait: 20, Guest: 5}, "linux", 0},
		{"linux drops guest", cpu.TimesStat{User: 30, System: 10, Idle: 100, Guest: 25}, "linux", 50},
		{"no progress", t1, "linux", 0},
		{"counter reset", cpu.TimesStat{User: 20, System: 10, Idle: 10}, "windows", 100},
	} {
		if got := busyPercent(t1, tc.t2, tc.goos); got != tc.want {
			t.Errorf("%s: busyPercent = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestCoreBusyPercent(t *testing.T) {
	t1 := cpu.TimesStat{User: 10, System: 10, Idle: 80, Iowait: 10, Guest: 5}
	for _, tc := range []struct {
		name string
		t2   cpu.TimesStat
		goos string
		want float64
		ok   bool
	}{
		{"half busy", cpu.TimesStat{User: 30, System: 20, Idle: 110, Iowait: 10, Guest: 5}, "windows", 50, true},
		{"idle core is 0", cpu.TimesStat{User: 10, System: 10, Idle: 100, Iowait: 10, Guest: 5}, "linux", 0, true},
		{"iowait is idle", cpu.TimesStat{User: 10, System: 10, Idle: 80, Iowait: 30, Guest: 5}, "linux", 0, true},
		{"linux drops guest", cpu.TimesStat{User: 30, System: 10, Idle: 100, Iowait: 10, Guest: 25}, "linux", 50, true},
		{"no time passed", t1, "linux", 0, false},
		{"total went back while busy grew", cpu.TimesStat{User: 20, System: 10, Idle: 10, Iowait: 10}, "windows", 0, false},
		{"busy went back while total grew", cpu.TimesStat{User: 5, System: 10, Idle: 120, Iowait: 10, Guest: 5}, "linux", 0, false},
		{"counter reset", cpu.TimesStat{User: 1, System: 1, Idle: 5}, "linux", 0, false},
		{"clamp over 100", cpu.TimesStat{User: 40, System: 10, Idle: 80, Iowait: 0, Guest: 5}, "linux", 100, true},
		{"nan omitted", cpu.TimesStat{User: nan(), Idle: 100}, "linux", 0, false},
		{"inf omitted", cpu.TimesStat{User: inf(), Idle: 100}, "linux", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := coreBusyPercent(t1, tc.t2, tc.goos)
			if ok != tc.ok || got != tc.want {
				t.Errorf("coreBusyPercent = (%v, %v), want (%v, %v)", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestCoreBusyPercentIdleDespiteRounding(t *testing.T) {
	// With these counters total - idle - iowait drops by 2 ns although only
	// Idle advanced: the core is idle, its counters did not go backwards.
	t1 := cpu.TimesStat{User: 43279.14, System: 15426.74, Idle: 1.670708295e+07, Iowait: 7997.59, Softirq: 3418.89}
	t2 := t1
	t2.Idle += 60
	if got, ok := coreBusyPercent(t1, t2, "linux"); !ok || got != 0 {
		t.Errorf("coreBusyPercent = (%v, %v), want (0, true)", got, ok)
	}
}

func TestParseCoreIndex(t *testing.T) {
	for _, tc := range []struct {
		name string
		idx  int
		ok   bool
	}{
		{"cpu0", 0, true},
		{"cpu3", 3, true},
		{"cpu63", 63, true},
		{"cpu64", 64, true},
		{"cpu-total", 0, false},
		{"cpu", 0, false},
		{"cpu-1", 0, false},
		{"cpu+1", 0, false},
		{"cpu01", 0, false},
		{"core0", 0, false},
		{"cpu3a", 0, false},
		{"", 0, false},
	} {
		idx, ok := parseCoreIndex(tc.name)
		if idx != tc.idx || ok != tc.ok {
			t.Errorf("parseCoreIndex(%q) = (%d, %v), want (%d, %v)", tc.name, idx, ok, tc.idx, tc.ok)
		}
	}
}

func cpuStat(name string, busy, idle float64) cpu.TimesStat {
	return cpu.TimesStat{CPU: name, User: busy, Idle: idle}
}

func TestSystemProbePerCore(t *testing.T) {
	type coreStep struct {
		ts  []cpu.TimesStat
		err error
	}
	scripted := func(totals []cpu.TimesStat, cores []coreStep, warmUp bool) (*systemProbe, *int, *int) {
		var totalCalls, coreCalls int
		readTotal := func(context.Context) (cpu.TimesStat, error) {
			i := totalCalls
			totalCalls++
			if i >= len(totals) {
				i = len(totals) - 1
			}
			return totals[i], nil
		}
		readCores := func(context.Context) ([]cpu.TimesStat, error) {
			i := coreCalls
			coreCalls++
			if i >= len(cores) {
				i = len(cores) - 1
			}
			return cores[i].ts, cores[i].err
		}
		var p *systemProbe
		if warmUp {
			p = newSystemProbe(cgroupProbe{}, readTotal, readCores)
		} else {
			p = &systemProbe{readCPUTotal: readTotal, readCPUPerCore: readCores}
		}
		p.goos = "linux"
		p.noWait = true
		return p, &totalCalls, &coreCalls
	}
	wantCores := func(t *testing.T, got, want []CoreUsage) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Errorf("Cores = %+v, want %+v", got, want)
		}
	}

	t.Run("deltas and warm-up", func(t *testing.T) {
		p, totalCalls, coreCalls := scripted(
			[]cpu.TimesStat{cpuStat("cpu-total", 100, 100), cpuStat("cpu-total", 150, 150)},
			[]coreStep{
				{ts: []cpu.TimesStat{cpuStat("cpu0", 10, 90), cpuStat("cpu1", 20, 80), cpuStat("cpu2", 50, 50)}},
				{ts: []cpu.TimesStat{cpuStat("cpu0", 35, 165), cpuStat("cpu1", 95, 105), cpuStat("cpu2", 50, 150)}},
			},
			true,
		)
		if *totalCalls != 1 || *coreCalls != 1 {
			t.Fatalf("warm-up calls = (%d, %d), want (1, 1)", *totalCalls, *coreCalls)
		}
		u, err := p.CPU(context.Background(), true)
		if err != nil {
			t.Fatal(err)
		}
		if u.Percent != 50 {
			t.Errorf("Percent = %v, want 50", u.Percent)
		}
		wantCores(t, u.Cores, []CoreUsage{{Index: 0, Percent: 25}, {Index: 1, Percent: 75}, {Index: 2, Percent: 0}})
	})

	t.Run("core missing in previous sample", func(t *testing.T) {
		p, _, _ := scripted(
			[]cpu.TimesStat{
				cpuStat("cpu-total", 0, 100),
				cpuStat("cpu-total", 50, 150),
				cpuStat("cpu-total", 100, 200),
			},
			[]coreStep{
				{ts: []cpu.TimesStat{cpuStat("cpu0", 0, 100)}},
				{ts: []cpu.TimesStat{cpuStat("cpu0", 40, 160), cpuStat("cpu1", 10, 90)}},
				{ts: []cpu.TimesStat{cpuStat("cpu0", 60, 240), cpuStat("cpu1", 90, 110)}},
			},
			true,
		)
		u1, err := p.CPU(context.Background(), true)
		if err != nil {
			t.Fatal(err)
		}
		wantCores(t, u1.Cores, []CoreUsage{{Index: 0, Percent: 40}})
		u2, err := p.CPU(context.Background(), true)
		if err != nil {
			t.Fatal(err)
		}
		wantCores(t, u2.Cores, []CoreUsage{{Index: 0, Percent: 20}, {Index: 1, Percent: 80}})
	})

	t.Run("core vanishes and returns", func(t *testing.T) {
		p, _, _ := scripted(
			[]cpu.TimesStat{
				cpuStat("cpu-total", 0, 100),
				cpuStat("cpu-total", 50, 150),
				cpuStat("cpu-total", 100, 200),
				cpuStat("cpu-total", 150, 250),
			},
			[]coreStep{
				{ts: []cpu.TimesStat{cpuStat("cpu0", 0, 100), cpuStat("cpu1", 10, 90)}},
				{ts: []cpu.TimesStat{cpuStat("cpu0", 50, 150)}},
				{ts: []cpu.TimesStat{cpuStat("cpu0", 100, 200), cpuStat("cpu1", 20, 180)}},
				{ts: []cpu.TimesStat{cpuStat("cpu0", 125, 275), cpuStat("cpu1", 80, 220)}},
			},
			true,
		)
		u1, err := p.CPU(context.Background(), true)
		if err != nil {
			t.Fatal(err)
		}
		wantCores(t, u1.Cores, []CoreUsage{{Index: 0, Percent: 50}})
		// Core 1 returned after being absent in round 1: omitted here, never
		// compared against the stale round 0 baseline.
		u2, err := p.CPU(context.Background(), true)
		if err != nil {
			t.Fatal(err)
		}
		wantCores(t, u2.Cores, []CoreUsage{{Index: 0, Percent: 50}})
		u3, err := p.CPU(context.Background(), true)
		if err != nil {
			t.Fatal(err)
		}
		wantCores(t, u3.Cores, []CoreUsage{{Index: 0, Percent: 25}, {Index: 1, Percent: 60}})
	})

	t.Run("counter reset, no time passed, idle and clamp", func(t *testing.T) {
		p, _, _ := scripted(
			[]cpu.TimesStat{cpuStat("cpu-total", 100, 100), cpuStat("cpu-total", 150, 150)},
			[]coreStep{
				{ts: []cpu.TimesStat{
					cpuStat("cpu0", 10, 90),                       // idle next
					cpuStat("cpu1", 20, 80),                       // no time passed
					cpuStat("cpu2", 50, 50),                       // counter reset
					cpuStat("cpu3", 50, 50),                       // busy went back
					{CPU: "cpu4", User: 10, Idle: 80, Iowait: 20}, // clamp > 100
				}},
				{ts: []cpu.TimesStat{
					cpuStat("cpu0", 10, 190),
					cpuStat("cpu1", 20, 80),
					cpuStat("cpu2", 10, 10),
					cpuStat("cpu3", 40, 160),
					{CPU: "cpu4", User: 50, Idle: 80, Iowait: 0},
				}},
			},
			true,
		)
		u, err := p.CPU(context.Background(), true)
		if err != nil {
			t.Fatal(err)
		}
		wantCores(t, u.Cores, []CoreUsage{{Index: 0, Percent: 0}, {Index: 4, Percent: 100}})
	})

	t.Run("cap at 64 with gap in core numbers", func(t *testing.T) {
		p, _, _ := scripted(
			[]cpu.TimesStat{cpuStat("cpu-total", 100, 100), cpuStat("cpu-total", 160, 140)},
			[]coreStep{
				{ts: []cpu.TimesStat{
					cpuStat("cpu0", 0, 100),
					cpuStat("cpu2", 0, 100),
					cpuStat("cpu63", 0, 100),
					cpuStat("cpu64", 0, 100),
					cpuStat("cpu65", 0, 100),
				}},
				{ts: []cpu.TimesStat{
					cpuStat("cpu0", 10, 190),
					cpuStat("cpu2", 20, 180),
					cpuStat("cpu63", 63, 137),
					cpuStat("cpu64", 99, 101),
					cpuStat("cpu65", 99, 101),
				}},
			},
			true,
		)
		u, err := p.CPU(context.Background(), true)
		if err != nil {
			t.Fatal(err)
		}
		if u.Percent != 60 {
			t.Errorf("Percent = %v, want 60", u.Percent)
		}
		wantCores(t, u.Cores, []CoreUsage{{Index: 0, Percent: 10}, {Index: 2, Percent: 20}, {Index: 63, Percent: 63}})
	})

	t.Run("names in another order", func(t *testing.T) {
		p, _, _ := scripted(
			[]cpu.TimesStat{cpuStat("cpu-total", 0, 100), cpuStat("cpu-total", 25, 175)},
			[]coreStep{
				{ts: []cpu.TimesStat{
					cpuStat("cpu3", 0, 100),
					cpuStat("cpu0", 0, 100),
					cpuStat("cpu10", 0, 100),
					cpuStat("cpu2", 0, 100),
					cpuStat("cpu-total", 0, 100),
				}},
				{ts: []cpu.TimesStat{
					cpuStat("cpu10", 40, 160),
					cpuStat("cpu2", 20, 180),
					cpuStat("cpu3", 30, 170),
					cpuStat("cpu0", 10, 190),
				}},
			},
			true,
		)
		u, err := p.CPU(context.Background(), true)
		if err != nil {
			t.Fatal(err)
		}
		wantCores(t, u.Cores, []CoreUsage{
			{Index: 0, Percent: 10},
			{Index: 2, Percent: 20},
			{Index: 3, Percent: 30},
			{Index: 10, Percent: 40},
		})
	})

	t.Run("per-core read error keeps aggregate and recovers", func(t *testing.T) {
		p, _, _ := scripted(
			[]cpu.TimesStat{
				cpuStat("cpu-total", 0, 100),
				cpuStat("cpu-total", 50, 150),
				cpuStat("cpu-total", 75, 225),
				cpuStat("cpu-total", 150, 250),
			},
			[]coreStep{
				{ts: []cpu.TimesStat{cpuStat("cpu0", 0, 100), cpuStat("cpu1", 0, 100)}},
				{err: errors.New("per-core boom")},
				{ts: []cpu.TimesStat{cpuStat("cpu0", 10, 190), cpuStat("cpu1", 20, 180)}},
				{ts: []cpu.TimesStat{cpuStat("cpu0", 90, 210), cpuStat("cpu1", 90, 210)}},
			},
			true,
		)
		// Round 1: per-core read fails; aggregate still returned without cores.
		u1, err := p.CPU(context.Background(), true)
		if err != nil || u1.Percent != 50 || len(u1.Cores) != 0 {
			t.Fatalf("round 1 = %+v, %v, want 50%% and no cores", u1, err)
		}
		// Round 2: per-core read works again, captures baseline for the next
		// window instead of mixing round 0's per-core counters with round 1's total.
		u2, err := p.CPU(context.Background(), true)
		if err != nil || u2.Percent != 25 || len(u2.Cores) != 0 {
			t.Fatalf("round 2 = %+v, %v, want 25%% and no cores", u2, err)
		}
		// Round 3: full recovery on the same window as the aggregate.
		u3, err := p.CPU(context.Background(), true)
		if err != nil || u3.Percent != 75 {
			t.Fatalf("round 3 = %+v, %v, want 75%%", u3, err)
		}
		wantCores(t, u3.Cores, []CoreUsage{{Index: 0, Percent: 80}, {Index: 1, Percent: 70}})
	})

	t.Run("per_core false gives none and reads none", func(t *testing.T) {
		p, _, coreCalls := scripted(
			[]cpu.TimesStat{
				cpuStat("cpu-total", 0, 100),
				cpuStat("cpu-total", 40, 160),
				cpuStat("cpu-total", 70, 230),
			},
			[]coreStep{{err: errors.New("must not be called")}},
			false,
		)
		u1, err := p.CPU(context.Background(), false)
		if err != nil || u1.Percent != 40 || len(u1.Cores) != 0 {
			t.Fatalf("round 1 = %+v, %v, want 40%% and no cores", u1, err)
		}
		u2, err := p.CPU(context.Background(), false)
		if err != nil || u2.Percent != 30 || len(u2.Cores) != 0 {
			t.Fatalf("round 2 = %+v, %v, want 30%% and no cores", u2, err)
		}
		if *coreCalls != 0 {
			t.Errorf("per-core reader called %d times, want 0", *coreCalls)
		}
	})
}

func TestCPUPerCoreCollector(t *testing.T) {
	probe := &fakeProbe{
		cpu: CPUUsage{
			Percent: 40,
			Cores: []CoreUsage{
				{Index: 0, Percent: 100},
				{Index: 1, Percent: 15.5},
				{Index: 10, Percent: 98},
			},
		},
	}
	res, err := NewCPU(cpuCfg("srv-1/cpu", true), probe).Collect(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	// Aggregate is below warn (85%), so high core values must not raise cpu:usage.
	if issues := checkResult(t, res, "srv-1/cpu"); len(issues) != 0 {
		t.Errorf("issues = %+v, want none", issues)
	}
	if !slices.Equal(probe.cpuCalls, []bool{true}) {
		t.Errorf("cpuCalls = %v, want [true]", probe.cpuCalls)
	}
	wantNames := []string{
		"cpu_usage_percent",
		"cpu_core_0_usage_percent",
		"cpu_core_1_usage_percent",
		"cpu_core_10_usage_percent",
	}
	wantVals := []float64{40, 100, 15.5, 98}
	if len(res.Metrics) != len(wantNames) {
		t.Fatalf("metrics = %+v, want %d samples", res.Metrics, len(wantNames))
	}
	for i, m := range res.Metrics {
		if m.MetricName != wantNames[i] || m.Value != wantVals[i] || m.SourceID != "srv-1/cpu" {
			t.Errorf("metric[%d] = %+v, want %s=%v on srv-1/cpu", i, m, wantNames[i], wantVals[i])
		}
	}

	// Aggregate at critical raises cpu:usage regardless of an idle core, and
	// still emits only that single issue.
	probeCrit := &fakeProbe{
		cpu: CPUUsage{
			Percent: 95,
			Cores:   []CoreUsage{{Index: 0, Percent: 0}, {Index: 1, Percent: 100}},
		},
	}
	resCrit, err := NewCPU(cpuCfg("srv-1/cpu", true), probeCrit).Collect(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	issues := checkResult(t, resCrit, "srv-1/cpu")
	if o, ok := issues["cpu:usage"]; !ok || len(issues) != 1 || o.Severity != protocol.SeverityCritical {
		t.Errorf("issues = %+v, want single critical cpu:usage", issues)
	}

	// per_core: false passes false to the probe and emits only the aggregate.
	probeOff := &fakeProbe{
		cpu: CPUUsage{
			Percent: 40,
			Cores:   []CoreUsage{{Index: 0, Percent: 100}},
		},
	}
	resOff, err := NewCPU(cpuCfg("srv-1/cpu", false), probeOff).Collect(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	checkResult(t, resOff, "srv-1/cpu")
	if !slices.Equal(probeOff.cpuCalls, []bool{false}) {
		t.Errorf("cpuCalls = %v, want [false]", probeOff.cpuCalls)
	}
	if got := metricValues(resOff); len(got) != 1 || got["cpu_usage_percent"] != 40 {
		t.Errorf("metrics with per_core=false = %v, want only cpu_usage_percent", got)
	}
}

func TestSystemProbeSmoke(t *testing.T) {
	// The real probe works on this OS (no WMI, no cgo) and CPU waits for a
	// minimum window instead of returning a noisy first value.
	p := NewSystemProbe()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	u, err := p.CPU(ctx, true)
	if err != nil || u.Percent < 0 || u.Percent > 100 {
		t.Fatalf("CPU = %+v, %v", u, err)
	}
	if p.(*systemProbe).cg.cpus > 0 {
		if len(u.Cores) != 0 {
			t.Fatalf("CPU cores under container limit = %+v, want none", u.Cores)
		}
	} else {
		for i, c := range u.Cores {
			if c.Index < 0 || c.Index >= maxPerCoreCPU || c.Percent < 0 || c.Percent > 100 {
				t.Fatalf("core %d invalid: %+v", i, c)
			}
			if i > 0 && c.Index <= u.Cores[i-1].Index {
				t.Fatalf("cores not ascending: %+v", u.Cores)
			}
		}
	}
	// Right after a sample the window has not passed, so CPU waits and
	// honours a cancelled context.
	cancelled, stop := context.WithCancel(context.Background())
	stop()
	if _, err := p.CPU(cancelled, true); !errors.Is(err, context.Canceled) {
		t.Errorf("CPU(cancelled) error = %v, want context.Canceled", err)
	}
	m, err := p.Memory(ctx)
	if err != nil || m.TotalBytes == 0 {
		t.Fatalf("Memory = %+v, %v", m, err)
	}
	mounts, err := p.Mounts(ctx)
	if err != nil || len(mounts) == 0 {
		t.Fatalf("Mounts = %+v, %v", mounts, err)
	}
	if u, err := p.DiskUsage(ctx, os.TempDir()); err != nil || u.TotalBytes == 0 || u.UsedBytes > u.TotalBytes {
		t.Fatalf("DiskUsage(%s) = %+v, %v", os.TempDir(), u, err)
	}
}

func nan() float64 { return math.NaN() }
func inf() float64 { return math.Inf(1) }

func TestFromConfigBuildsEnabledCollectors(t *testing.T) {
	cfg, err := config.Parse([]byte(`
primary_url: https://example.com
primary_token: tok
hostname: unit-host
memory: {enabled: false}
folders:
  - {name: backups, path: /srv/backups}
  - {name: logs, path: /var/log, source_id: custom/logs}
`))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range FromConfig(cfg, &fakeProbe{}, clockskew.NewMonitor(discardLog), discardLog) {
		names = append(names, c.Name())
	}
	want := "unit-host/cpu unit-host/disk unit-host/clock unit-host/folder/backups custom/logs"
	if got := strings.Join(names, " "); got != want {
		t.Errorf("collectors = %q, want %q", got, want)
	}
}
