package collector

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/agent/config"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// recordingHandler sends every log record to records.
type recordingHandler struct{ records chan slog.Record }

func (h recordingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h recordingHandler) Handle(_ context.Context, r slog.Record) error {
	h.records <- r
	return nil
}
func (h recordingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h recordingHandler) WithGroup(string) slog.Handler      { return h }

// shortRound is the deadline of a round that must not wait the full
// maxDiskReadWait for a hung mount. The round waits half of it for its
// reads, and the other half is its margin to build the snapshot; both must
// hold on a loaded -race runner, where a CPU-throttled container can stall
// for a whole CFS period (100ms).
const shortRound = time.Second

// settleGoroutines waits until at most want goroutines run and returns the
// count. A finished read's goroutine still has to unwind after handing over
// its result, which on a loaded host can take far longer than a fixed number
// of yields, so it polls until a generous deadline. A leaked goroutine keeps
// the count above want and still fails, once the deadline passes.
func settleGoroutines(want int) int {
	deadline := time.Now().Add(10 * time.Second)
	n := runtime.NumGoroutine()
	for n > want && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
		n = runtime.NumGoroutine()
	}
	return n
}

// hungProbe has /, /data and /srv; DiskUsage of /data blocks until the
// returned channel is closed.
func hungProbe() (*fakeProbe, chan struct{}) {
	unblock := make(chan struct{})
	return &fakeProbe{
		mounts: []Mount{{Path: "/", FSType: "ext4"}, {Path: "/data", FSType: "nfs4"}, {Path: "/srv", FSType: "xfs"}},
		usage:  map[string]Usage{"/": usage(10), "/data": usage(91), "/srv": usage(20)},
		block:  map[string]chan struct{}{"/data": unblock},
	}, unblock
}

func countOf(calls []string, p string) int {
	n := 0
	for _, c := range calls {
		if c == p {
			n++
		}
	}
	return n
}

func TestDiskHungMountIsReadOnceAndReportedStuck(t *testing.T) {
	probe, unblock := hungProbe()
	cfg := diskCfg()
	cfg.IncludeFSTypes = []string{"nfs4"}
	logs := make(chan slog.Record, 16)
	c := NewDisk(cfg, probe, slog.New(recordingHandler{logs}))
	base := runtime.NumGoroutine()

	var stuck protocol.Observation
	for round := 1; round <= 3; round++ {
		// Round 1 waits for the read until half its deadline; later
		// rounds must not wait for the stuck mount at all.
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		if round == 1 {
			ctx, cancel = context.WithTimeout(context.Background(), shortRound)
		}
		start := time.Now()
		res, err := c.Collect(ctx, now.Add(time.Duration(round-1)*time.Minute))
		if ctx.Err() != nil {
			t.Fatalf("round %d: Collect returned after its ctx deadline", round)
		}
		cancel()
		if err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		if round > 1 && time.Since(start) > 5*time.Second {
			t.Errorf("round %d waited %s for a mount already known to be stuck", round, time.Since(start))
		}
		res.Snapshot.ObservedAt = now // checkResult wants now
		for i := range res.Metrics {
			res.Metrics[i].Time = now
		}
		issues := checkResult(t, res, "host/disk")
		if len(issues) != 1 {
			t.Fatalf("round %d: issues = %+v", round, issues)
		}
		stuck = issues[stableKey("disk:", "/data")]
		want := protocol.Observation{
			StableKey: "disk:/data", // the key of /data's usage issue
			Severity:  protocol.SeverityWarn,
			Title:     "Disk /data not responding",
			Detail:    "Reading its usage has not returned since 2026-12-11T12:00:00Z; the mount is skipped until that read returns.",
		}
		if !reflect.DeepEqual(stuck, want) {
			t.Errorf("round %d: stuck = %+v\nwant %+v", round, stuck, want)
		}
		m := metricValues(res)
		if len(m) != 6 || m["disk_root_usage_percent"] != 10 || m["disk_srv_usage_percent"] != 20 {
			t.Errorf("round %d: metrics = %v, want / and /srv only", round, m)
		}
		if n := countOf(probe.usageCalls(), "/data"); n != 1 {
			t.Errorf("round %d: /data read %d times, want 1", round, n)
		}
		if n := countOf(probe.usageCalls(), "/"); n != round {
			t.Errorf("round %d: / read %d times", round, n)
		}
		// Only the one stuck read may outlive the rounds.
		if n := settleGoroutines(base + 1); n > base+1 {
			t.Errorf("round %d: %d goroutines, started with %d", round, n, base)
		}
	}
	if r := <-logs; r.Level != slog.LevelWarn || !strings.Contains(r.Message, "not responding") {
		t.Errorf("first log = %v %q, want the stuck warning", r.Level, r.Message)
	}
	select {
	case r := <-logs:
		t.Fatalf("unexpected log %v %q: the warning is logged once", r.Level, r.Message)
	default:
	}

	// The read returns: its result is discarded and the slot freed.
	close(unblock)
	if r := <-logs; r.Level != slog.LevelInfo || !strings.Contains(r.Message, "returned") {
		t.Fatalf("log = %v %q, want the recovery info", r.Level, r.Message)
	}
	res, err := c.Collect(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	issues := checkResult(t, res, "host/disk")
	if o := issues["disk:/data"]; o.Severity != protocol.SeverityWarn || o.Title != "Disk /data at 91% (warn ≥ 80%)" {
		t.Errorf("after recovery disk:/data = %+v, want the usage issue", o)
	}
	if m := metricValues(res); len(m) != 9 || m["disk_data_usage_percent"] != 91 {
		t.Errorf("after recovery metrics = %v", m)
	}
	if n := countOf(probe.usageCalls(), "/data"); n != 2 {
		t.Errorf("/data read %d times, want 2 (once stuck, once after recovery)", n)
	}
	if n := settleGoroutines(base); n > base {
		t.Errorf("%d goroutines after recovery, started with %d", n, base)
	}
}

func TestDiskStuckReportFitsAShortRound(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		probe, unblock := hungProbe()
		cfg := diskCfg()
		cfg.IncludeFSTypes = []string{"nfs4"}
		if explicit {
			cfg.Mounts = []config.DiskMount{
				{Path: "/", Slug: "root", Warn: 80, Critical: 95},
				{Path: "/data", Slug: "data", Warn: 80, Critical: 95},
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), shortRound)
		res, err := NewDisk(cfg, probe, discardLog).Collect(ctx, now)
		if ctx.Err() != nil {
			t.Errorf("explicit=%v: Collect returned after its ctx deadline", explicit)
		}
		cancel()
		close(unblock)
		if err != nil {
			t.Fatalf("explicit=%v: %v", explicit, err)
		}
		issues := checkResult(t, res, "host/disk")
		if o := issues["disk:/data"]; o.Title != "Disk /data not responding" {
			t.Errorf("explicit=%v: issues = %+v", explicit, issues)
		}
		if m := metricValues(res); m["disk_root_usage_percent"] != 10 || m["disk_data_usage_percent"] != 0 {
			t.Errorf("explicit=%v: metrics = %v", explicit, m)
		}
	}
}

func TestDiskReadWait(t *testing.T) {
	if w := diskReadWait(context.Background()); w != maxDiskReadWait {
		t.Errorf("no deadline: %s", w)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if w := diskReadWait(ctx); w != maxDiskReadWait {
		t.Errorf("long deadline: %s", w)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if w := diskReadWait(ctx); w > 2*time.Second || w < time.Second {
		t.Errorf("4s deadline: %s, want about half", w)
	}
	ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if w := diskReadWait(ctx); w != 0 {
		t.Errorf("past deadline: %s", w)
	}
}

func TestDiskDiscoverySkipsFileMounts(t *testing.T) {
	// A container: / is overlay (skipped), Docker bind-mounts files of the
	// host disk, and a volume of that same disk is mounted as a directory.
	probe := &fakeProbe{
		mounts: []Mount{
			{Path: "/", FSType: "overlay", Device: "overlay"},
			{Path: "/etc/hosts", FSType: "ext4", Device: "/dev/sda1"},
			{Path: "/etc/hostname", FSType: "ext4", Device: "/dev/sda1"},
			{Path: "/etc/resolv.conf", FSType: "ext4", Device: "/dev/sda1"},
			{Path: "/var/lib/app", FSType: "ext4", Device: "/dev/sda1"}, // directory: kept
			{Path: "/var/lib/app/sub", FSType: "ext4", Device: "/dev/sda1"},
			{Path: "/run/secrets/x", FSType: "xfs", Device: "/dev/sdb1"}, // only a file on sdb1
			{Path: "/opt/cfg.yaml", FSType: "zfs", Device: "pool/cfg"},   // non-/dev file
		},
		files: map[string]bool{"/etc/hosts": true, "/etc/hostname": true, "/etc/resolv.conf": true,
			"/run/secrets/x": true, "/opt/cfg.yaml": true},
		usage: map[string]Usage{"/var/lib/app": usage(42)},
	}
	res, err := NewDisk(diskCfg(), probe, discardLog).Collect(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	checkResult(t, res, "host/disk")
	if want := []string{"/var/lib/app"}; !reflect.DeepEqual(probe.usageCalls(), want) {
		t.Errorf("DiskUsage calls = %v, want %v", probe.usageCalls(), want)
	}
	if m := metricValues(res); len(m) != 3 || m["disk_"+config.DiskSlug("/var/lib/app")+"_usage_percent"] != 42 {
		t.Errorf("metrics = %v", m)
	}
}

func TestDiskFileMountChecksAreAllOrNothing(t *testing.T) {
	probe := &fakeProbe{
		mounts:   []Mount{{Path: "/", FSType: "ext4"}, {Path: "/data", FSType: "ext4"}},
		usage:    map[string]Usage{"/": usage(1), "/data": usage(1)},
		isDirErr: map[string]error{"/data": errors.New("stat /data: input/output error")},
	}
	res, err := NewDisk(diskCfg(), probe, discardLog).Collect(context.Background(), now)
	if err == nil || res.Snapshot != nil || res.Metrics != nil {
		t.Errorf("res=%+v err=%v, want error and no output", res, err)
	}
}

func TestDiskExplicitFilePathIsItsFilesystem(t *testing.T) {
	cfg := diskCfg()
	cfg.Mounts = []config.DiskMount{{Path: "/etc/hosts", Slug: "etc_hosts", Warn: 80, Critical: 95}}
	probe := &fakeProbe{files: map[string]bool{"/etc/hosts": true}, usage: map[string]Usage{"/etc/hosts": usage(5)}}
	res, err := NewDisk(cfg, probe, discardLog).Collect(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	checkResult(t, res, "host/disk")
	if m := metricValues(res); m["disk_etc_hosts_usage_percent"] != 5 {
		t.Errorf("metrics = %v", m)
	}
	if len(probe.isDirCall) != 0 {
		t.Errorf("IsDir called for an explicit mount: %v", probe.isDirCall)
	}
}

// containerProbe is a container whose disk sda1 shows up as bind-mounted
// files and one directory volume, plus /data (a share) whose usage read
// blocks until the returned channel is closed.
func containerProbe() (*fakeProbe, chan struct{}) {
	unblock := make(chan struct{})
	return &fakeProbe{
		mounts: []Mount{
			{Path: "/", FSType: "overlay", Device: "overlay"},
			{Path: "/etc/hosts", FSType: "ext4", Device: "/dev/sda1"},
			{Path: "/var/lib/app", FSType: "ext4", Device: "/dev/sda1"},
			{Path: "/data", FSType: "nfs4", Device: "nas:/export"},
		},
		files: map[string]bool{"/etc/hosts": true},
		usage: map[string]Usage{"/var/lib/app": usage(42), "/data": usage(50)},
		block: map[string]chan struct{}{"/data": unblock},
	}, unblock
}

func TestDiskHungMountDoesNotStallOtherFilesystems(t *testing.T) {
	// /var/lib/app is only reached after /etc/hosts turns out to be a file.
	// A hung /data must not use up its wait: every filesystem is one
	// guarded read, so all of them share the round's single wait.
	probe, unblock := containerProbe()
	defer close(unblock)
	cfg := diskCfg()
	cfg.IncludeFSTypes = []string{"nfs4"}
	ctx, cancel := context.WithTimeout(context.Background(), shortRound)
	defer cancel()
	res, err := NewDisk(cfg, probe, discardLog).Collect(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	issues := checkResult(t, res, "host/disk")
	if o, ok := issues[stableKey("disk:", "/var/lib/app")]; ok {
		t.Errorf("/var/lib/app reported %q, want it read normally", o.Title)
	}
	if o := issues["disk:/data"]; o.Title != "Disk /data not responding" {
		t.Errorf("issues = %+v, want /data stuck", issues)
	}
	if m := metricValues(res); m["disk_"+config.DiskSlug("/var/lib/app")+"_usage_percent"] != 42 {
		t.Errorf("metrics = %v, want /var/lib/app read", m)
	}
}

func TestDiskStuckFileCheckIsReportedOnTheDirectory(t *testing.T) {
	// The mount-point check of /etc/hosts hangs after /var/lib/app was read
	// for that disk: the stuck report goes on /var/lib/app's key, so its
	// standing usage issue updates instead of resolving.
	probe, unblock := containerProbe()
	close(unblock)
	cfg := diskCfg()
	cfg.Warn = 40 // /var/lib/app at 42% has a standing warning
	c := NewDisk(cfg, probe, discardLog)
	res, err := c.Collect(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	key := stableKey("disk:", "/var/lib/app")
	if o := checkResult(t, res, "host/disk")[key]; o.Severity != protocol.SeverityWarn {
		t.Fatalf("round 1: %s = %+v, want the usage warning", key, o)
	}
	hang := make(chan struct{})
	defer close(hang)
	probe.mu.Lock()
	probe.blockDir = map[string]chan struct{}{"/etc/hosts": hang}
	probe.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), shortRound)
	defer cancel()
	res, err = c.Collect(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	issues := checkResult(t, res, "host/disk")
	if o := issues[key]; o.Title != "Disk /var/lib/app not responding" {
		t.Errorf("round 2: issues = %+v, want /var/lib/app stuck", issues)
	}
	if _, ok := issues[stableKey("disk:", "/etc/hosts")]; ok {
		t.Errorf("round 2: stuck report on the file /etc/hosts: %+v", issues)
	}
}
