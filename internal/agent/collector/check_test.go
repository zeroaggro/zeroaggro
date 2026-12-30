package collector

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

func TestThresholdLevels(t *testing.T) {
	p := percentThresholds(80, 95)
	b := byteThresholds(0, 1000)
	for _, tc := range []struct {
		t    thresholds
		v    float64
		sev  protocol.Severity
		lim  float64
		fire bool
	}{
		{p, 79.999, "", 0, false},
		{p, 80, protocol.SeverityWarn, 80, true},
		{p, 95, protocol.SeverityCritical, 95, true},
		{percentThresholds(0, 0), 0, protocol.SeverityCritical, 0, true},
		{b, 999, "", 0, false}, // warn 0 = unset
		{b, 1000, protocol.SeverityCritical, 1000, true},
		{byteThresholds(0, 0), 1e18, "", 0, false},
		{p, nan(), "", 0, false},
	} {
		sev, lim, ok := tc.t.level(tc.v)
		if sev != tc.sev || lim != tc.lim || ok != tc.fire {
			t.Errorf("%+v.level(%v) = %q, %v, %v", tc.t, tc.v, sev, lim, ok)
		}
	}
}

func TestFormatting(t *testing.T) {
	// Shown values round down, so they never contradict the severity.
	for v, want := range map[float64]string{0: "0%", 91: "91%", 91.25: "91.2%", 91.3: "91.3%", 94.96: "94.9%", 95: "95%", 99.99: "99.9%", 100: "100%"} {
		if got := formatPercent(v); got != want {
			t.Errorf("formatPercent(%v) = %q, want %q", v, got, want)
		}
	}
	for v, want := range map[float64]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KiB", 1048575: "1023.9 KiB", 412.3 * gib: "412.3 GiB", 1 << 50: "1.0 PiB"} {
		if got := formatBytes(v); got != want {
			t.Errorf("formatBytes(%v) = %q, want %q", v, got, want)
		}
	}
}

func TestStableKey(t *testing.T) {
	if k := stableKey("disk:", "/data"); k != "disk:/data" {
		t.Errorf("plain key = %q", k)
	}
	long := strings.Repeat("ü", 300) // 600 bytes
	k1, k2 := stableKey("folder:", long), stableKey("folder:", long+"x")
	for _, k := range []protocol.StableKey{k1, k2, stableKey("disk:", "/bad\n\xffpath")} {
		if err := k.Validate(); err != nil {
			t.Errorf("key %q: %v", k, err)
		}
	}
	if k1 == k2 || k1 != stableKey("folder:", long) {
		t.Errorf("long keys must be stable and distinct: %q %q", k1, k2)
	}
}

// TestEveryOutputPassesTheProtocol drives each collector with hostile input
// (very long, non-ASCII, control characters, invalid UTF-8) and checks that
// all output validates and long text is cut in runes, not bytes.
func TestEveryOutputPassesTheProtocol(t *testing.T) {
	longPath := "/" + strings.Repeat("überlang/", 60) // > 256 bytes and > 200 runes
	weird := "/mnt/bad\tname\xff"
	probe := &fakeProbe{
		cpu:    CPUUsage{Percent: 99, Cores: []CoreUsage{{Index: 0, Percent: 99}, {Index: 1, Percent: 50}}},
		mem:    Usage{UsedBytes: 99, TotalBytes: 100, UsedPercent: 99},
		mounts: []Mount{{Path: longPath, FSType: "ext4"}, {Path: weird, FSType: "ext4"}, {Path: "/", FSType: "ext4"}},
		usage:  map[string]Usage{longPath: usage(99), weird: usage(99), "/": usage(99)},
	}
	folderRoot := t.TempDir()
	writeFile(t, folderRoot+"/f", 10)
	folder := folderCfg(folderRoot)
	folder.WarnBytes = 1
	collectors := []Collector{
		NewCPU(cpuCfg("h/cpu", true), probe),
		NewMemory(percentCfg("h/memory"), probe),
		NewDisk(diskCfg(), probe, discardLog),
		NewFolder(folder),
	}
	total := 0
	for _, c := range collectors {
		res, err := c.Collect(context.Background(), now)
		if err != nil {
			t.Fatalf("%s: %v", c.Name(), err)
		}
		issues := checkResult(t, res, protocol.SourceID(c.Name()))
		if len(issues) == 0 || len(res.Metrics) == 0 {
			t.Errorf("%s: want issues and metrics, got %+v", c.Name(), res)
		}
		total += len(issues)
		for _, o := range issues {
			if n := utf8.RuneCountInString(o.Title); n > protocol.MaxTitleLen {
				t.Errorf("title has %d runes", n)
			}
		}
	}
	if total != 6 {
		t.Errorf("issues = %d, want 6 (cpu, memory, 3 disks, folder)", total)
	}

	// The long disk title is cut to exactly MaxTitleLen runes with "…".
	res, _ := NewDisk(diskCfg(), probe, discardLog).Collect(context.Background(), now)
	for _, o := range res.Snapshot.Issues {
		if strings.Contains(o.Title, "überlang") {
			if utf8.RuneCountInString(o.Title) != protocol.MaxTitleLen || !strings.HasSuffix(o.Title, "…") {
				t.Errorf("long title = %q", o.Title)
			}
		}
	}

	// A very long detail is cut in runes too.
	obs := thresholdIssue("k", "Subject", 1, percentThresholds(0, 0), formatPercent, strings.Repeat("é", 5000))
	res2, err := finish("h/x", now, obs, nil)
	if err != nil {
		t.Fatal(err)
	}
	if d := res2.Snapshot.Issues[0].Detail; utf8.RuneCountInString(d) != protocol.MaxDetailLen || !strings.HasSuffix(d, "…") {
		t.Errorf("detail has %d runes", utf8.RuneCountInString(d))
	}
}

func TestFinishRejectsInvalidOutput(t *testing.T) {
	if _, err := finish("h/x", now, nil, []protocol.MetricSample{metric("h/x", now, "Bad-Name", 1)}); err == nil {
		t.Error("invalid metric name accepted")
	}
	if _, err := finish("bad:id", now, nil, nil); err == nil {
		t.Error("invalid source ID accepted")
	}
	res, err := finish("h/x", now, nil, nil)
	if err != nil || res.Snapshot.Issues == nil || len(res.Snapshot.Issues) != 0 {
		t.Errorf("all clear = %+v, %v", res, err)
	}
}
