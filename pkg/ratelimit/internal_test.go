package ratelimit

import (
	"fmt"
	"testing"
	"time"
)

// Regression (PR #29 review 2 P3-2): the clock is read only under the
// lock, so racing requests record attempts oldest first, which the window
// and sweep logic rely on.
func TestClockIsReadUnderTheLock(t *testing.T) {
	var l *Limiter
	calls := 0
	l = New(Config{Capacity: 1, Now: func() time.Time {
		if l.mu.TryLock() {
			l.mu.Unlock()
			t.Error("clock read outside the limiter lock")
		}
		calls++
		return time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	}})
	k := EmailKey("a@example.com")
	res, _ := l.Reserve(k)
	l.Check(k)
	l.Reserve(EmailKey("b@example.com")) // full map: the fail-closed path
	res.Release()
	if calls != 3 {
		t.Fatalf("clock read %d times, want 3", calls)
	}
}

var testT0 = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

// testLimiter returns a limiter whose clock is *now.
func testLimiter(cfg Config) (*Limiter, *time.Time) {
	now := testT0
	cfg.Now = func() time.Time { return now }
	return New(cfg), &now
}

func reserveOK(t *testing.T, l *Limiter, keys ...Key) Reservation {
	t.Helper()
	res, wait := l.Reserve(keys...)
	if wait != 0 {
		t.Fatalf("Reserve(%v) refused: %v", keys, wait)
	}
	return res
}

// PR #39 review 2 P2-1: a refusal of a full map does a fixed amount of
// work, however many attempts are layered on the tracked keys and however
// often keys are added and dropped between refusals.
func TestFullRefusalWorkIsBounded(t *testing.T) {
	const capacity = 1000
	l, now := testLimiter(Config{Capacity: capacity})
	// Fill the map: every third key holds one attempt (released later, so
	// the key is dropped), the others 4 attempts, interleaved, so most
	// queue entries are not their key's last attempt.
	held := map[int]Reservation{}
	for round := range 4 {
		for i := range capacity {
			if i%3 == 0 && round > 0 {
				continue
			}
			res := reserveOK(t, l, EmailKey(fmt.Sprint(i)))
			if i%3 == 0 {
				held[i] = res
			}
		}
		*now = now.Add(time.Millisecond)
	}
	for i := range 2000 {
		before := l.touched
		if _, wait := l.Reserve(EmailKey("new"), ClientKeyFor("198.51.100.1")); wait <= 0 {
			t.Fatalf("refusal %d: admitted while full", i)
		}
		if w := l.touched - before; w > 1 {
			t.Fatalf("refusal %d touched %d queue entries, want at most 1", i, w)
		}
		// Drop a key (its only attempt released) and add another between
		// refusals, as a client can with a malformed body or a success.
		if k := 3 * i; k < capacity {
			held[k].Release()
			reserveOK(t, l, EmailKey(fmt.Sprintf("added%d", i)))
		}
	}
}

// ClientKeyFor is the client key of an address, for tests.
func ClientKeyFor(addr string) Key { return Key{ns: nsClient, value: addr} }

// The refusal wait is the FIFO head's expiry; admission follows once enough
// keys have fully expired.
func TestFullWaitIsTheHeadsExpiry(t *testing.T) {
	l, now := testLimiter(Config{Capacity: 2})
	reserveOK(t, l, EmailKey("a")) // t0: head
	*now = testT0.Add(5 * time.Second)
	reserveOK(t, l, EmailKey("a")) // a's last attempt: t0+5s
	*now = testT0.Add(10 * time.Second)
	reserveOK(t, l, EmailKey("b")) // t0+10s
	*now = testT0.Add(20 * time.Second)
	if _, wait := l.Reserve(EmailKey("c")); wait != DefaultWindow-20*time.Second {
		t.Fatalf("wait %v, want the head (t0) to expire in %v", wait, DefaultWindow-20*time.Second)
	}
	// At the head's expiry a's older attempt pops, but a is still live: the
	// lower bound is refused again with the next head's wait.
	*now = testT0.Add(DefaultWindow)
	if _, wait := l.Reserve(EmailKey("c")); wait != 5*time.Second {
		t.Fatalf("wait %v, want 5s", wait)
	}
	*now = testT0.Add(DefaultWindow + 5*time.Second) // a fully expires
	reserveOK(t, l, EmailKey("c"))
	if _, ok := l.entries[EmailKey("a")]; ok || len(l.entries) != 2 {
		t.Fatalf("entries %v", l.entries)
	}
	// Two new keys need two keys gone: refused while only one is.
	*now = testT0.Add(DefaultWindow + 10*time.Second) // b gone
	if _, wait := l.Reserve(EmailKey("d"), EmailKey("e")); wait <= 0 {
		t.Fatal("two new keys admitted with room for one")
	}
	reserveOK(t, l, EmailKey("d"))
}

// PR #39 review 2 P3-1 (a stale room cache): releasing a key's newest
// attempt lets the key expire with its older one, and a new key gets in
// then.
func TestReleasedNewestAttemptMakesRoomOnTime(t *testing.T) {
	l, now := testLimiter(Config{Capacity: 2})
	reserveOK(t, l, EmailKey("a")) // kept, t0
	*now = testT0.Add(10 * time.Second)
	inFlight := reserveOK(t, l, EmailKey("a"))
	*now = testT0.Add(11 * time.Second)
	reserveOK(t, l, EmailKey("b"))
	*now = testT0.Add(12 * time.Second)
	if _, wait := l.Reserve(EmailKey("c")); wait <= 0 {
		t.Fatal("admitted while full")
	}
	inFlight.Release()
	*now = testT0.Add(61 * time.Second) // a's only attempt left expired at t0+60s
	reserveOK(t, l, EmailKey("c"))
}

// A Release that drops a key makes room at once.
func TestReleaseMakesRoom(t *testing.T) {
	l, _ := testLimiter(Config{Capacity: 2})
	reserveOK(t, l, EmailKey("a"))
	b := reserveOK(t, l, EmailKey("b"))
	if _, wait := l.Reserve(EmailKey("c")); wait <= 0 {
		t.Fatal("admitted while full")
	}
	b.Release()
	reserveOK(t, l, EmailKey("c"))
}

// Record-and-release churn (successes, server errors) must not grow the
// queue without bound while the window is still open.
func TestQueueStaysBoundedUnderReleaseChurn(t *testing.T) {
	l := New(Config{Now: func() time.Time { return time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC) }})
	k := Key{ns: nsClient, value: "192.0.2.1"}
	for range 100_000 {
		res, wait := l.Reserve(k, EmailKey("a@example.com"))
		if wait != 0 {
			t.Fatal("refused")
		}
		res.Release()
	}
	if n := len(l.queue) - l.head; n > 256 {
		t.Fatalf("queue holds %d entries after release churn", n)
	}
	if len(l.entries) != 0 {
		t.Fatalf("%d keys left", len(l.entries))
	}
}
