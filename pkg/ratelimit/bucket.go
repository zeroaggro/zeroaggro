package ratelimit

import (
	"fmt"
	"sync"
	"time"
)

// BucketConfig configures Buckets.
type BucketConfig struct {
	// Rate tokens are regained per Per; both must be positive. 30 per
	// time.Minute is one token every 2 s.
	Rate int
	Per  time.Duration
	// Burst is the most tokens a key holds, and what a new key starts
	// with; it must be positive.
	Burst int
	// Capacity is the most keys tracked at once; DefaultCapacity.
	Capacity int
	// Now is the clock; time.Now.
	Now func() time.Time
}

// BucketSweepInterval is the least time between two sweeps of a full
// Buckets, and the wait it reports for a key it has no room for.
const BucketSweepInterval = time.Second

// Buckets is a token bucket per key, for request rates (unlike Limiter,
// which counts failures): every request takes a token, a key regains
// Rate tokens per Per up to Burst, and a key without a token waits.
// It is safe for concurrent use and has no goroutine.
//
// Memory is bounded: at most Capacity keys. A key whose bucket is full
// again is the same as an unknown key, so when a new key finds no room,
// Take forgets every full bucket (at most once per BucketSweepInterval,
// so a flood of new keys costs one pass per interval, not one per
// request). If there is still no room, the new key is refused: Buckets
// fails closed, like Limiter.Reserve. A client can make room for itself
// only by waiting, never by sending more.
//
// The clock is read under the lock; a clock that steps back regains
// nothing until it passes the last reading again.
type Buckets[K comparable] struct {
	burst    float64
	perSec   float64       // tokens regained per second
	refill   time.Duration // time an empty bucket takes to fill
	capacity int
	now      func() time.Time

	mu        sync.Mutex
	entries   map[K]bucket
	lastSweep time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
}

// NewBuckets returns empty Buckets. It panics if Rate, Per or Burst is not
// positive (a programmer error).
func NewBuckets[K comparable](cfg BucketConfig) *Buckets[K] {
	if cfg.Rate <= 0 || cfg.Per <= 0 || cfg.Burst <= 0 {
		panic(fmt.Sprintf("ratelimit: NewBuckets needs a positive Rate, Per and Burst, got %d per %v, burst %d", cfg.Rate, cfg.Per, cfg.Burst))
	}
	b := &Buckets[K]{
		burst:    float64(cfg.Burst),
		perSec:   float64(cfg.Rate) / cfg.Per.Seconds(),
		capacity: cfg.Capacity,
		now:      cfg.Now,
		entries:  map[K]bucket{},
	}
	b.refill = time.Duration(b.burst / b.perSec * float64(time.Second))
	if b.capacity <= 0 {
		b.capacity = DefaultCapacity
	}
	if b.now == nil {
		b.now = time.Now
	}
	return b
}

// Take takes one token of k. If there is none, it takes nothing and
// returns false and how long until there is one (> 0). A key Buckets has
// no room for is refused with BucketSweepInterval.
func (b *Buckets[K]) Take(k K) (ok bool, wait time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	e, known := b.entries[k]
	if !known {
		if len(b.entries) >= b.capacity && !b.sweep(now) {
			return false, BucketSweepInterval
		}
		e = bucket{tokens: b.burst, last: now}
	}
	e = b.refilled(e, now)
	if e.tokens < 1 {
		b.entries[k] = e
		return false, max(time.Duration((1-e.tokens)/b.perSec*float64(time.Second)), time.Nanosecond)
	}
	e.tokens--
	b.entries[k] = e
	return true, 0
}

// Forget drops k's bucket: its next Take starts with a full bucket.
func (b *Buckets[K]) Forget(k K) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.entries, k)
}

// Len is the number of keys tracked.
func (b *Buckets[K]) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.entries)
}

// refilled is e with the tokens regained since its last reading.
func (b *Buckets[K]) refilled(e bucket, now time.Time) bucket {
	if el := now.Sub(e.last); el > 0 {
		e.tokens = min(b.burst, e.tokens+el.Seconds()*b.perSec)
		e.last = now
	}
	return e
}

// sweep forgets every full bucket, at most once per BucketSweepInterval,
// and reports whether there is room for a new key. The caller holds mu.
func (b *Buckets[K]) sweep(now time.Time) bool {
	if !b.lastSweep.IsZero() && now.Sub(b.lastSweep) < BucketSweepInterval && now.Sub(b.lastSweep) >= 0 {
		return false
	}
	b.lastSweep = now
	for k, e := range b.entries {
		if now.Sub(e.last) >= b.refill || b.refilled(e, now).tokens >= b.burst {
			delete(b.entries, k)
		}
	}
	return len(b.entries) < b.capacity
}
