package ratelimit_test

import (
	"fmt"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/ratelimit"
)

var t0 = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

// clock is a settable test clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: t0} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

func (c *clock) Advance(d time.Duration) { c.Set(c.Now().Add(d)) }

func client(addr string) ratelimit.Key {
	r := httptest.NewRequest("POST", "/", nil)
	r.RemoteAddr = addr
	return ratelimit.ClientKey(r)
}

func email(e string) ratelimit.Key { return ratelimit.EmailKey(e) }

// mustReserve reserves keys and fails the test if refused.
func mustReserve(t *testing.T, l *ratelimit.Limiter, keys ...ratelimit.Key) ratelimit.Reservation {
	t.Helper()
	res, wait := l.Reserve(keys...)
	if wait != 0 {
		t.Fatalf("Reserve(%v) refused: wait %v", keys, wait)
	}
	return res
}

// fill records n attempts on keys.
func fill(t *testing.T, l *ratelimit.Limiter, n int, keys ...ratelimit.Key) {
	t.Helper()
	for range n {
		mustReserve(t, l, keys...)
	}
}

func wantWait(t *testing.T, l *ratelimit.Limiter, want time.Duration, keys ...ratelimit.Key) {
	t.Helper()
	if _, wait := l.Reserve(keys...); wait != want {
		t.Fatalf("Reserve(%v) = wait %v, want refused with %v", keys, wait, want)
	}
}

func TestDefaults(t *testing.T) {
	c := newClock()
	l := ratelimit.New(ratelimit.Config{Now: c.Now})
	k := client("192.0.2.1:1")
	fill(t, l, ratelimit.DefaultMax, k)
	wantWait(t, l, ratelimit.DefaultWindow, k)
	c.Advance(ratelimit.DefaultWindow)
	mustReserve(t, l, k)
}

func TestSlidingWindow(t *testing.T) {
	c := newClock()
	l := ratelimit.New(ratelimit.Config{Max: 3, Window: time.Minute, Now: c.Now})
	k := client("192.0.2.1:1")
	fill(t, l, 1, k)
	c.Advance(10 * time.Second)
	fill(t, l, 2, k)
	if got := l.Check(k); got != 50*time.Second {
		t.Fatalf("Check = %v, want 50s", got)
	}
	wantWait(t, l, 50*time.Second, k)
	c.Advance(49 * time.Second)
	wantWait(t, l, time.Second, k)
	c.Advance(time.Second) // the first attempt leaves the window
	mustReserve(t, l, k)
	wantWait(t, l, 10*time.Second, k)
}

func TestCheckRecordsNothing(t *testing.T) {
	c := newClock()
	l := ratelimit.New(ratelimit.Config{Max: 2, Now: c.Now})
	k := client("192.0.2.1:1")
	for range 10 {
		if w := l.Check(k, email("a@example.com"), ratelimit.Key{}); w != 0 {
			t.Fatalf("Check = %v", w)
		}
	}
	fill(t, l, 2, k)
	if w := l.Check(email("a@example.com"), k); w != ratelimit.DefaultWindow {
		t.Fatalf("Check of a blocked key = %v", w)
	}
}

func TestMultiKeyIsAllOrNothing(t *testing.T) {
	c := newClock()
	l := ratelimit.New(ratelimit.Config{Max: 2, Now: c.Now})
	ip, alice, bob := client("192.0.2.1:1"), email("alice@example.com"), email("bob@example.com")
	fill(t, l, 2, alice) // alice is blocked
	c.Advance(time.Second)
	for range 5 { // refused attempts record nothing on ip or bob
		wantWait(t, l, ratelimit.DefaultWindow-time.Second, ip, alice)
		wantWait(t, l, ratelimit.DefaultWindow-time.Second, bob, alice)
	}
	if l.Check(ip, bob) != 0 {
		t.Fatal("a refused multi-key Reserve recorded on the free keys")
	}
	// A granted one counts on every key: ip has one attempt left, bob too.
	mustReserve(t, l, ip, bob)
	mustReserve(t, l, ip, email("carol@example.com"))
	wantWait(t, l, ratelimit.DefaultWindow, ip, email("dave@example.com"))
	mustReserve(t, l, client("192.0.2.2:1"), bob)
	wantWait(t, l, ratelimit.DefaultWindow, client("192.0.2.3:1"), bob)
}

func TestZeroAndDuplicateKeys(t *testing.T) {
	c := newClock()
	l := ratelimit.New(ratelimit.Config{Max: 2, Now: c.Now})
	if !email("").IsZero() || !(ratelimit.Key{}).IsZero() {
		t.Fatal("an empty email is a key")
	}
	res, wait := l.Reserve(email(""), ratelimit.Key{})
	if wait != 0 {
		t.Fatalf("a Reserve of no key waits %v", wait)
	}
	res.Release()
	k := client("192.0.2.1:1")
	mustReserve(t, l, k, k, email("")) // one attempt, not two
	mustReserve(t, l, k)
	wantWait(t, l, ratelimit.DefaultWindow, k)
}

func TestNamespacesNeverCollide(t *testing.T) {
	c := newClock()
	l := ratelimit.New(ratelimit.Config{Max: 1, Now: c.Now})
	ip := client("192.0.2.1:1")
	mustReserve(t, l, ip)
	mustReserve(t, l, email(ip.String())) // an "email" spelled like the IP
	if ip == email(ip.String()) {
		t.Fatal("client and email keys compare equal")
	}
}

// #32 slice B: a device key is its own namespace, so a device id spelled
// like a client address or an email never shares their budget.
func TestDeviceKeysNeverCollide(t *testing.T) {
	c := newClock()
	l := ratelimit.New(ratelimit.Config{Max: 1, Now: c.Now})
	ip, e := client("192.0.2.1:1"), email("a@example.com")
	mustReserve(t, l, ip)
	mustReserve(t, l, e)
	for _, v := range []string{ip.String(), e.String()} {
		d := ratelimit.DeviceKey(v)
		if d == ip || d == e || d.IsZero() || d.String() != v {
			t.Fatalf("DeviceKey(%q) = %+v collides or is malformed", v, d)
		}
		mustReserve(t, l, d) // its own fresh budget
		wantWait(t, l, ratelimit.DefaultWindow, d)
	}
	if !ratelimit.DeviceKey("").IsZero() {
		t.Fatal("DeviceKey(\"\") is not the zero key")
	}
}

// #32 slice C: a token key is its own namespace too, apart from client,
// email and device keys of the same spelling.
func TestTokenKeysNeverCollide(t *testing.T) {
	c := newClock()
	l := ratelimit.New(ratelimit.Config{Max: 1, Now: c.Now})
	ip, e := client("192.0.2.1:1"), email("a@example.com")
	d := ratelimit.DeviceKey("abc")
	for _, k := range []ratelimit.Key{ip, e, d} {
		mustReserve(t, l, k)
	}
	for _, v := range []string{ip.String(), e.String(), d.String()} {
		k := ratelimit.TokenKey(v)
		if k == ip || k == e || k == d || k.IsZero() || k.String() != v {
			t.Fatalf("TokenKey(%q) = %+v collides or is malformed", v, k)
		}
		mustReserve(t, l, k) // its own fresh budget
		wantWait(t, l, ratelimit.DefaultWindow, k)
	}
	if !ratelimit.TokenKey("").IsZero() {
		t.Fatal("TokenKey(\"\") is not the zero key")
	}
}

func TestRelease(t *testing.T) {
	c := newClock()
	l := ratelimit.New(ratelimit.Config{Max: 3, Now: c.Now})
	ip, e := client("192.0.2.1:1"), email("a@example.com")
	fill(t, l, 2, ip, e)
	res := mustReserve(t, l, ip, e)
	wantWait(t, l, ratelimit.DefaultWindow, ip)
	res.Release()
	res.Release() // a second release is a no-op, not a second refund
	cp := res
	cp.Release() // nor is releasing a copy
	mustReserve(t, l, ip, e)
	wantWait(t, l, ratelimit.DefaultWindow, ip)
	wantWait(t, l, ratelimit.DefaultWindow, e)

	ratelimit.Reservation{}.Release() // the zero value is a no-op
}

func TestStaleReleaseAfterExpiry(t *testing.T) {
	c := newClock()
	l := ratelimit.New(ratelimit.Config{Max: 2, Now: c.Now})
	k := client("192.0.2.1:1")
	stale := mustReserve(t, l, k)
	c.Advance(ratelimit.DefaultWindow) // stale's attempt expires
	fill(t, l, 2, k)
	stale.Release() // must not refund either of the new attempts
	wantWait(t, l, ratelimit.DefaultWindow, k)
}

func TestStaleReleaseAfterSweepAndAClockStepBack(t *testing.T) {
	// The clock steps back (a wall-clock correction) to the instant of the
	// swept attempt. New attempts are stamped no earlier than the newest
	// recorded one (t0+Window), and Release tells attempts apart by id.
	c := newClock()
	l := ratelimit.New(ratelimit.Config{Max: 2, Capacity: 2, Now: c.Now})
	k := client("192.0.2.1:1")
	stale := mustReserve(t, l, k)
	mustReserve(t, l, client("192.0.2.2:1"))
	c.Advance(ratelimit.DefaultWindow)
	mustReserve(t, l, client("192.0.2.3:1")) // the full map sweeps k and .2
	c.Set(t0)
	fill(t, l, 2, k) // stamped t0+Window, not t0
	stale.Release()
	wantWait(t, l, 2*ratelimit.DefaultWindow, k)
}

func TestRetryAfter(t *testing.T) {
	for d, want := range map[time.Duration]int{
		-time.Second:                      1,
		0:                                 1,
		time.Nanosecond:                   1,
		time.Second:                       1,
		time.Second + time.Nanosecond:     2,
		59*time.Second + time.Millisecond: 60,
		time.Minute:                       60,
		90*time.Second - time.Microsecond: 90,
	} {
		if got := ratelimit.RetryAfter(d); got != want {
			t.Errorf("RetryAfter(%v) = %d, want %d", d, got, want)
		}
	}
}

func TestClientKey(t *testing.T) {
	for remote, want := range map[string]string{
		"192.0.2.1:1234":                    "192.0.2.1",
		"[::ffff:192.0.2.1]:1":              "192.0.2.1", // IPv4-mapped is the IPv4 client
		"[2001:db8:1:2:aaaa::1]:443":        "2001:db8:1:2::/64",
		"[2001:db8:1:2:ffff:ffff:ffff:1]:1": "2001:db8:1:2::/64",
		"[2001:db8:1:2::1%eth0]:1":          "2001:db8:1:2::/64", // zone stripped
		"[2001:db8:1:3::1]:1":               "2001:db8:1:3::/64",
		"[fe80::1%eth0]:1":                  "fe80::1", // link-local: own key, zone stripped
		"[fe80::1%eth5]:1":                  "fe80::1",
		"[fe80::abcd%eth2]:1":               "fe80::abcd",
		"[fd12:3456:789a:1::1]:1":           "fd12:3456:789a:1::1", // ULA: own key
		"[fd12:3456:789a:1::2]:1":           "fd12:3456:789a:1::2",
		"[::1]:1":                           "::1", // loopback: own key
		"127.0.0.1:1":                       "127.0.0.1",
		"10.0.0.7:1":                        "10.0.0.7",
		"192.0.2.9":                         "192.0.2.9", // no port
		"not-an-address":                    "not-an-address",
	} {
		if got := client(remote).String(); got != want {
			t.Errorf("ClientKey(%q) = %q, want %q", remote, got, want)
		}
	}
	// Hosts of one global /64 share a key; a header never changes it.
	r := httptest.NewRequest("POST", "/", nil)
	r.RemoteAddr = "198.51.100.7:4000"
	r.Header.Set("X-Forwarded-For", "203.0.113.99")
	r.Header.Set("X-Real-IP", "203.0.113.99")
	r.Header.Set("Forwarded", "for=203.0.113.99")
	if ratelimit.ClientKey(r) != client("198.51.100.7:1") {
		t.Fatal("a forwarding header changed the client key")
	}
	if client("[2001:db8:1:2::1]:1") != client("[2001:db8:1:2::2]:9") {
		t.Fatal("two hosts of one /64 have different keys")
	}
}

func TestFullMapNeverEvictsALiveKey(t *testing.T) {
	c := newClock()
	l := ratelimit.New(ratelimit.Config{Max: 3, Capacity: 3, Now: c.Now})
	blocked, live := client("192.0.2.1:1"), email("victim@example.com")
	fill(t, l, 3, blocked) // blocked
	c.Advance(time.Second)
	fill(t, l, 2, live) // live failures, not blocked
	c.Advance(time.Second)
	fill(t, l, 1, client("192.0.2.2:1"))
	c.Advance(time.Second)

	// Full: a flood of new keys is refused until the oldest key expires; no
	// tracked key loses its count.
	for i := range 20 {
		wantWait(t, l, ratelimit.DefaultWindow-3*time.Second, client(fmt.Sprintf("203.0.113.%d:1", i+1)))
	}
	wantWait(t, l, ratelimit.DefaultWindow-3*time.Second, blocked)
	mustReserve(t, l, live) // tracked keys need no room
	wantWait(t, l, ratelimit.DefaultWindow-2*time.Second, live)

	// Once blocked's attempts expire, the sweep makes room for exactly one.
	c.Set(t0.Add(ratelimit.DefaultWindow))
	mustReserve(t, l, client("203.0.113.1:1"))
	// Full again: the wait is the FIFO head (live's t0+1s attempt), a lower
	// bound; live itself is still blocked by its t0+1s attempts.
	wantWait(t, l, time.Second, client("203.0.113.2:1"))
	wantWait(t, l, time.Second, live)
}

func TestFullMapOfBlockedKeysFailsClosed(t *testing.T) {
	c := newClock()
	l := ratelimit.New(ratelimit.Config{Max: 2, Capacity: 2, Now: c.Now})
	a, b := client("192.0.2.1:1"), client("192.0.2.2:1")
	fill(t, l, 2, a)
	c.Advance(5 * time.Second)
	fill(t, l, 2, b)
	c.Advance(5 * time.Second)
	wantWait(t, l, ratelimit.DefaultWindow-10*time.Second, client("192.0.2.3:1"))
	wantWait(t, l, ratelimit.DefaultWindow-10*time.Second, a)
	c.Set(t0.Add(ratelimit.DefaultWindow))
	mustReserve(t, l, client("192.0.2.3:1"))
	wantWait(t, l, 5*time.Second, b) // still blocked: never evicted
}

func TestFullMapMultiKeyNeedsRoomForAll(t *testing.T) {
	c := newClock()
	l := ratelimit.New(ratelimit.Config{Capacity: 3, Now: c.Now})
	fill(t, l, 1, client("192.0.2.1:1"))
	c.Advance(time.Second)
	fill(t, l, 1, client("192.0.2.2:1"))
	c.Advance(time.Second)
	ip, e := client("192.0.2.3:1"), email("new@example.com")
	// One free slot, two new keys: refused until one more key expires, and
	// nothing recorded (the slot stays free for a single new key).
	wantWait(t, l, ratelimit.DefaultWindow-2*time.Second, ip, e)
	mustReserve(t, l, client("192.0.2.4:1"))
	wantWait(t, l, ratelimit.DefaultWindow-2*time.Second, ip)
	// With one tracked and one new key, only the new key needs room.
	c.Set(t0.Add(ratelimit.DefaultWindow))
	mustReserve(t, l, client("192.0.2.4:1"), e)
}

func TestTinyCapacityNeverFits(t *testing.T) {
	c := newClock()
	l := ratelimit.New(ratelimit.Config{Capacity: 1, Now: c.Now})
	wantWait(t, l, ratelimit.DefaultWindow, client("192.0.2.1:1"), email("a@example.com"))
	mustReserve(t, l, client("192.0.2.1:1"))
}
func TestFullMapManyNewKeys(t *testing.T) {
	c := newClock()
	l := ratelimit.New(ratelimit.Config{Capacity: 6, Now: c.Now})
	for i := range 6 {
		fill(t, l, 1, client(fmt.Sprintf("192.0.2.%d:1", i+1)))
		c.Advance(time.Second)
	}
	var keys []ratelimit.Key
	for i := range 5 {
		keys = append(keys, email(fmt.Sprintf("u%d@example.com", i)))
	}
	// Five new keys need five keys gone. The wait is the FIFO head's (the
	// t0 key), a lower bound; admission comes once the fifth key is gone.
	wantWait(t, l, ratelimit.DefaultWindow-6*time.Second, keys...)
	c.Set(t0.Add(ratelimit.DefaultWindow + 3*time.Second))
	wantWait(t, l, time.Second, keys...)
	c.Set(t0.Add(ratelimit.DefaultWindow + 4*time.Second))
	mustReserve(t, l, keys...)
}

// BenchmarkFullRefusal is a refused Reserve of a new key while the map is
// full at the default capacity (PR #39 review P2-1: it used to sweep and
// sort the whole map under the lock).
func BenchmarkFullRefusal(b *testing.B) {
	c := newClock()
	l := ratelimit.New(ratelimit.Config{Now: c.Now})
	for i := range ratelimit.DefaultCapacity {
		if _, wait := l.Reserve(email(fmt.Sprintf("u%d@example.com", i))); wait != 0 {
			b.Fatal("refused while filling")
		}
	}
	k := client("192.0.2.1:1")
	for b.Loop() {
		if _, wait := l.Reserve(k); wait <= 0 {
			b.Fatal("admitted while full")
		}
	}
}

// #32 slice C: a global IPv6 client groups by /48 on top of its /64;
// nothing else has a network key.
func TestClientNetKey(t *testing.T) {
	for addr, want := range map[string]string{
		"[2001:db8:1:2::1]:1":      "2001:db8:1::/48",
		"[2001:db8:1:ffff::1]:1":   "2001:db8:1::/48",
		"[2001:db8:2:2::1]:1":      "2001:db8:2::/48",
		"192.0.2.1:1":              "",
		"[::ffff:192.0.2.1]:1":     "",
		"[::1]:1":                  "",
		"[fe80::1]:1":              "",
		"[fd00:1:2:3::1]:1":        "",
		"not-an-ip":                "",
		"[2001:db8:1:2::1%eth0]:1": "2001:db8:1::/48",
	} {
		got := ratelimit.ClientNetKey(client(addr))
		if got.IsZero() != (want == "") || got.String() != want {
			t.Errorf("ClientNetKey(%s) = %q (zero %v), want %q", addr, got.String(), got.IsZero(), want)
		}
	}
	if !ratelimit.ClientNetKey(email("2001:db8:1:2::/64")).IsZero() || !ratelimit.ClientNetKey(ratelimit.Key{}).IsZero() {
		t.Fatal("a non-client key has a network key")
	}
	// Its own namespace: it never shares a budget with a client key.
	c := newClock()
	l := ratelimit.New(ratelimit.Config{Max: 1, Now: c.Now})
	k := client("[2001:db8:1:2::1]:1")
	mustReserve(t, l, k)
	mustReserve(t, l, ratelimit.ClientNetKey(k))
	wantWait(t, l, ratelimit.DefaultWindow, ratelimit.ClientNetKey(client("[2001:db8:1:3::1]:1")))
}

// #32 slice C: one email per client is its own key, distinct per client
// and per email, and never collides with the email or client alone.
func TestEmailClientKey(t *testing.T) {
	c := newClock()
	l := ratelimit.New(ratelimit.Config{Max: 1, Now: c.Now})
	a, b := client("192.0.2.1:1"), client("192.0.2.2:1")
	k := ratelimit.EmailClientKey("x@example.com", a)
	if k.IsZero() {
		t.Fatal("zero key")
	}
	mustReserve(t, l, k)
	mustReserve(t, l, email("x@example.com"), a)
	mustReserve(t, l, ratelimit.EmailClientKey("x@example.com", b))
	mustReserve(t, l, ratelimit.EmailClientKey("y@example.com", a))
	wantWait(t, l, ratelimit.DefaultWindow, ratelimit.EmailClientKey("x@example.com", a))
	// Parts cannot run into each other.
	if ratelimit.EmailClientKey("2 x@e.com", client("1:1")) == ratelimit.EmailClientKey("x@e.com", client("1 2:1")) {
		t.Fatal("ambiguous key")
	}
	for _, z := range []ratelimit.Key{
		ratelimit.EmailClientKey("", a),
		ratelimit.EmailClientKey("x@example.com", ratelimit.Key{}),
		ratelimit.EmailClientKey("x@example.com", email("a@example.com")),
	} {
		if !z.IsZero() {
			t.Fatalf("%q is not the zero key", z.String())
		}
	}
}
