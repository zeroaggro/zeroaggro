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
	cpu       float64
	cpuErr    error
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

func (f *fakeProbe) CPUPercent(context.Context) (float64, error) { return f.cpu, f.cpuErr }
func (f *fakeProbe) Memory(context.Context) (Usage, error)       { return f.mem, f.memErr }
func (f *fakeProbe) Mounts(context.Context) ([]Mount, error)     { return f.mounts, f.mountsErr }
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
			c := NewCPU(percentCfg("host/cpu"), &fakeProbe{cpu: tc.pct})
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
		"cpu":          NewCPU(percentCfg("h/cpu"), &fakeProbe{cpuErr: boom}),
		"memory":       NewMemory(percentCfg("h/memory"), &fakeProbe{memErr: boom}),
		"memory-zero":  NewMemory(percentCfg("h/memory"), &fakeProbe{}),
		"cpu-nan-bug":  NewCPU(percentCfg("h/cpu"), &fakeProbe{cpu: nan()}),
		"cpu-inf-bug":  NewCPU(percentCfg("h/cpu"), &fakeProbe{cpu: inf()}),
		"memory-nan":   NewMemory(percentCfg("h/memory"), &fakeProbe{mem: Usage{TotalBytes: 1, UsedPercent: nan()}}),
		"memory-error": NewMemory(percentCfg("h/memory"), &fakeProbe{memErr: context.DeadlineExceeded}),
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

func TestSystemProbeSmoke(t *testing.T) {
	// The real probe works on this OS (no WMI, no cgo) and CPUPercent waits
	// for a minimum window instead of returning a noisy first value.
	p := NewSystemProbe()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pct, err := p.CPUPercent(ctx)
	if err != nil || pct < 0 || pct > 100 {
		t.Fatalf("CPUPercent = %v, %v", pct, err)
	}
	// Right after a sample the window has not passed, so CPUPercent waits
	// and honours a cancelled context.
	cancelled, stop := context.WithCancel(context.Background())
	stop()
	if _, err := p.CPUPercent(cancelled); !errors.Is(err, context.Canceled) {
		t.Errorf("CPUPercent(cancelled) error = %v, want context.Canceled", err)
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
