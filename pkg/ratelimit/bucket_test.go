package ratelimit_test

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/ratelimit"
)

type bucketClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *bucketClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *bucketClock) Add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newBucketClock() *bucketClock {
	return &bucketClock{now: time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)}
}

// takeN takes n tokens of k and fails the test unless all succeed.
func takeN(t *testing.T, b *ratelimit.Buckets[string], k string, n int) {
	t.Helper()
	for i := range n {
		if ok, wait := b.Take(k); !ok {
			t.Fatalf("take %d of %q refused (wait %v)", i+1, k, wait)
		}
	}
}

func TestBucketsBurstThenRate(t *testing.T) {
	clk := newBucketClock()
	// 30 per minute, burst 10: the analytics per-IP limit (ADR 0015).
	b := ratelimit.NewBuckets[string](ratelimit.BucketConfig{Rate: 30, Per: time.Minute, Burst: 10, Now: clk.Now})
	takeN(t, b, "a", 10)
	ok, wait := b.Take("a")
	if ok || wait != 2*time.Second {
		t.Fatalf("11th take: ok %v wait %v, want refused for 2s", ok, wait)
	}
	// Another key has its own bucket.
	takeN(t, b, "b", 10)

	clk.Add(time.Second)
	if ok, wait := b.Take("a"); ok || wait != time.Second {
		t.Fatalf("after 1s: ok %v wait %v, want refused for 1s", ok, wait)
	}
	clk.Add(time.Second)
	takeN(t, b, "a", 1)
	if ok, _ := b.Take("a"); ok {
		t.Fatal("a token was taken twice")
	}
	// Over a minute a key gets exactly 30 more requests, never a second burst.
	got := 0
	for range 60 {
		clk.Add(time.Second)
		for {
			ok, _ := b.Take("a")
			if !ok {
				break
			}
			got++
		}
	}
	if got != 30 {
		t.Fatalf("one minute of steady requests admitted %d, want 30", got)
	}
	// An idle key refills to its burst, not beyond.
	clk.Add(time.Hour)
	takeN(t, b, "a", 10)
	if ok, _ := b.Take("a"); ok {
		t.Fatal("an idle key refilled beyond its burst")
	}
}

func TestBucketsForget(t *testing.T) {
	clk := newBucketClock()
	b := ratelimit.NewBuckets[string](ratelimit.BucketConfig{Rate: 1, Per: time.Hour, Burst: 2, Now: clk.Now})
	takeN(t, b, "a", 2)
	if ok, _ := b.Take("a"); ok {
		t.Fatal("empty bucket admitted")
	}
	b.Forget("a")
	takeN(t, b, "a", 2)
}

func TestBucketsClockSteppingBackRegainsNothing(t *testing.T) {
	clk := newBucketClock()
	b := ratelimit.NewBuckets[string](ratelimit.BucketConfig{Rate: 1, Per: time.Second, Burst: 1, Now: clk.Now})
	takeN(t, b, "a", 1)
	clk.Add(-time.Hour)
	if ok, _ := b.Take("a"); ok {
		t.Fatal("a clock step back refilled the bucket")
	}
	clk.Add(time.Hour + time.Second)
	takeN(t, b, "a", 1)
}

func TestBucketsCapacityFailsClosedAndSweeps(t *testing.T) {
	clk := newBucketClock()
	// 4 tokens per second, burst 2: an empty bucket is full after 0.5 s.
	b := ratelimit.NewBuckets[string](ratelimit.BucketConfig{Rate: 4, Per: time.Second, Burst: 2, Capacity: 2, Now: clk.Now})
	takeN(t, b, "a", 2)
	takeN(t, b, "b", 1)
	// Full, and no bucket is full again yet: a new key is refused.
	if ok, wait := b.Take("c"); ok || wait != ratelimit.BucketSweepInterval {
		t.Fatalf("new key at capacity: ok %v wait %v", ok, wait)
	}
	if b.Len() != 2 {
		t.Fatalf("Len %d, want 2", b.Len())
	}
	// b is full again after 0.3 s, but no second sweep runs within
	// BucketSweepInterval of the first.
	clk.Add(300 * time.Millisecond)
	if ok, _ := b.Take("c"); ok {
		t.Fatal("swept twice within BucketSweepInterval")
	}
	// After the interval the sweep forgets b (full) and keeps a, which has
	// just emptied its bucket again; c takes b's place.
	clk.Add(800 * time.Millisecond)
	takeN(t, b, "a", 2)
	takeN(t, b, "c", 2)
	if b.Len() != 2 {
		t.Fatalf("Len %d after the sweep, want 2 (a and c)", b.Len())
	}
	if ok, _ := b.Take("a"); ok {
		t.Fatal("a was forgotten by the sweep: it got a fresh bucket")
	}
}

func TestBucketsConcurrentTakesNeverExceedBurst(t *testing.T) {
	clk := newBucketClock()
	b := ratelimit.NewBuckets[string](ratelimit.BucketConfig{Rate: 1, Per: time.Hour, Burst: 25, Now: clk.Now})
	var admitted atomic.Int32
	var wg sync.WaitGroup
	for range 100 {
		wg.Go(func() {
			if ok, _ := b.Take("k"); ok {
				admitted.Add(1)
			}
		})
	}
	wg.Wait()
	if n := admitted.Load(); n != 25 {
		t.Fatalf("admitted %d concurrent takes, want 25", n)
	}
}

func TestNewBucketsPanicsOnBadConfig(t *testing.T) {
	for _, cfg := range []ratelimit.BucketConfig{
		{Rate: 0, Per: time.Second, Burst: 1},
		{Rate: 1, Per: 0, Burst: 1},
		{Rate: 1, Per: time.Second, Burst: 0},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("NewBuckets(%+v) did not panic", cfg)
				}
			}()
			ratelimit.NewBuckets[string](cfg)
		}()
	}
}
