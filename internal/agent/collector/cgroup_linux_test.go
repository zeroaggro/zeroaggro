//go:build linux

package collector

import (
	"context"
	"os"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestCgroupLimitsInContainer checks the real probe against the limits of
// the container it runs in. It is skipped unless the expectations are set:
//
//	docker run --rm --memory 256m --cpus 0.5 \
//	  -e ZEROAGGRO_CGROUP_EXPECT_MEMORY_BYTES=268435456 \
//	  -e ZEROAGGRO_CGROUP_EXPECT_CPUS=0.5 ... go test -run TestCgroupLimitsInContainer -v ./internal/agent/collector/
//
// Set both to "host" in a container without limits to check host values.
func TestCgroupLimitsInContainer(t *testing.T) {
	wantMem := os.Getenv("ZEROAGGRO_CGROUP_EXPECT_MEMORY_BYTES")
	wantCPUs := os.Getenv("ZEROAGGRO_CGROUP_EXPECT_CPUS")
	if wantMem == "" || wantCPUs == "" {
		t.Skip("set ZEROAGGRO_CGROUP_EXPECT_MEMORY_BYTES and ZEROAGGRO_CGROUP_EXPECT_CPUS to run")
	}
	ctx := t.Context()
	p := NewSystemProbe().(*systemProbe)
	t.Logf("cgroup: version=%d memLimit=%d cpus=%v, NumCPU=%d, host mem=%d",
		p.cg.layout.version, p.cg.memLimit, p.cg.cpus, runtime.NumCPU(), hostMemTotal())

	m, err := p.Memory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Memory = %+v", m)
	if wantMem == "host" {
		if p.cg.memLimit != 0 || m.TotalBytes != hostMemTotal() {
			t.Errorf("Memory total = %d, want host %d", m.TotalBytes, hostMemTotal())
		}
	} else {
		want, err := strconv.ParseUint(wantMem, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		if m.TotalBytes != want {
			t.Errorf("Memory total = %d, want limit %d", m.TotalBytes, want)
		}
	}

	// Two busy goroutines for ~2s.
	const busy = 2
	var stop atomic.Bool
	var wg sync.WaitGroup
	for range busy {
		wg.Go(func() {
			x := 0
			for !stop.Load() {
				x++
			}
			_ = x
		})
	}
	if _, err := p.CPU(ctx, true); err != nil { // restart the window under load
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	u, err := p.CPU(cctx, true)
	cancel()
	stop.Store(true)
	wg.Wait()
	if err != nil {
		t.Fatal(err)
	}
	pct := u.Percent
	t.Logf("CPU with %d busy goroutines = %.1f (cores=%d)", busy, pct, len(u.Cores))

	if wantCPUs == "host" {
		if p.cg.cpus != 0 {
			t.Errorf("cgroup cpus = %v, want host mode", p.cg.cpus)
		}
		// Expect about busy/host-cores; only check it is not pegged unless
		// the host is that small.
		if runtime.NumCPU() > 2*busy && pct > 90 {
			t.Errorf("CPU = %.1f on %d host CPUs, want host share", pct, runtime.NumCPU())
		}
		return
	}
	want, err := strconv.ParseFloat(wantCPUs, 64)
	if err != nil {
		t.Fatal(err)
	}
	if p.cg.cpus != want {
		t.Errorf("cgroup cpus = %v, want %v", p.cg.cpus, want)
	}
	if len(u.Cores) != 0 {
		t.Errorf("CPU cores under container quota = %+v, want none", u.Cores)
	}
	// busy goroutines on fewer CPUs than busy saturate the quota.
	if want < busy && pct < 85 {
		t.Errorf("CPU = %.1f, want ~100 against a %v CPU quota", pct, want)
	}
}
