// Package ratelimit is the login brute-force limiter shared by
// zeroaggro-relay and zeroaggro-cloud.
//
// # What it does
//
// A Limiter counts login attempts that did not succeed, per Key, in a
// sliding window: a key with Max attempts younger than Window is blocked
// until the oldest of them leaves the window. Callers use two calls:
//
//	res, wait := l.Reserve(ratelimit.ClientKey(r), ratelimit.EmailKey(email))
//	if wait > 0 { /* 429, Retry-After: ratelimit.RetryAfter(wait) */ }
//	ok, err := checkCredential(...)
//	if err != nil || ok { res.Release() } // a wrong credential keeps it
//
// Reserve checks every key and, if none is blocked, records one attempt on
// all of them, in one critical section. So concurrent requests can never
// get more than Max attempts per key to the (slow) credential check: there
// is no gap between "check" and "record" for a burst to slip through. A
// refused Reserve records nothing on any key. Release forgets the attempt
// again (a success, or a failure that was the server's, not the client's);
// it is idempotent, the zero Reservation is a no-op, and releasing after
// the attempt expired or the key was swept never touches newer attempts.
// Check only reports how long the keys must wait and records nothing; the
// cloud uses it to refuse a blocked client before reading its body.
//
// # Keys
//
// Keys are typed and live in separate namespaces, so a client, an email and
// a device can never collide. ClientKey is the TCP peer (the host of r.RemoteAddr,
// zone stripped): an IPv4 address, IPv4-mapped IPv6 included, on its own;
// a global unicast IPv6 address grouped by its /64, since one host can own
// a whole /64; loopback, link-local (fe80::/10) and ULA (fc00::/7) IPv6
// addresses on their own, so one LAN host cannot lock out its peers.
// ClientKey ignores X-Forwarded-For and every other header, since any
// client can set them; behind a reverse proxy every client would therefore
// share the proxy's budget.
//
// ClientResolver.Key is ClientKey for a server behind reverse proxies it
// is told to trust (ClientResolver.Trusted, parsed by ParseTrustedProxies:
// CIDR prefixes, a bare IP being a /32 or /128). Only a request whose TCP
// peer is a trusted proxy has its header read (X-Forwarded-For, or RFC
// 7239 Forwarded for=, per ClientIPHeader); any other peer is keyed by
// itself. The header's hops are walked from the right, skipping trusted
// proxies, and the first untrusted address is the client, grouped as above;
// if every hop is trusted, the leftmost is. A missing or empty header,
// more than 32 trusted hops, or a malformed, obfuscated or "unknown" hop
// reached by the walk falls back to the peer, so a client outside the
// trusted ranges can never pick an entry to its left (the part of the
// header it wrote itself). X-Forwarded-For is walked in place, so padding
// it changes nothing; a Forwarded header must parse as a whole and stay
// within 8 KiB, so with Forwarded a client can at worst fall back to the
// proxy's own key (an unterminated quote, padding), which then counts
// against every client that also falls back. A host inside a trusted range
// is believed: it may name any client, so trust only the proxies' own
// addresses, never a range that also holds ordinary hosts (a /0 is
// refused). Each trusted proxy must overwrite or append to the configured
// header on every request: one that passes a client's header through
// unchanged (nginx's plain proxy_pass does, for X-Forwarded-For) lets the
// client name anyone. The zero ClientResolver is ClientKey.
//
// EmailKey takes an email the caller already
// normalized; an empty email gives the zero Key, which Check and Reserve
// skip, so a caller passes it unconditionally.
//
// DeviceKey is a known login device (the cloud's device cookie, a browser
// that already logged in to the account): a caller can count a login from
// such a browser on the device instead of on the email, so an attacker who
// blocks an email does not lock out the owner's known browsers. An empty
// id gives the zero Key.
//
// TokenKey is a single-use secret a caller was mailed (e.g. the cloud's
// email verification token), by a stable id the caller derives from it: a
// caller counts attempts that carry the token on it instead of on the
// email, so an attacker who blocks an email cannot block the redemption
// of a token only its mailbox owner holds. An empty id gives the zero Key.
//
// ClientNetKey groups a global IPv6 client key by its /48 (one site's
// usual allocation, 65,536 /64s), so a caller can add a looser aggregate
// budget per network on top of the per-/64 one. EmailClientKey is one
// email as seen from one client, for a budget that one client cannot
// spend for every other client (e.g. the cloud's verification mails).
//
// # Memory and the full map
//
// The limiter has no goroutine. Every recorded attempt also goes on a FIFO
// queue in record order (attempts are stamped no earlier than the previous
// one, so the queue is sorted). Each Check and Reserve first pops the
// attempts that left the window and drops keys with no live attempt left,
// in amortized O(1). At most Capacity keys are tracked. A key that still
// has a live attempt, blocked or not, is never evicted: forgetting it would
// reset its count, and an attacker could flush a victim's key by flooding
// the map with throw-away keys. When a Reserve needs room for new keys that
// the map does not have, it fails closed: it records nothing, and the
// caller answers 429. The wait it returns is O(1): the time until the
// oldest queued attempt (the FIFO head) expires. That is a lower bound on
// purpose: a client that retries then may find the map still full and get
// a new wait. Keys that are already tracked never need room and keep
// working.
//
// Memory: at most Capacity keys with at most Max attempts each, plus the
// queue, which compaction keeps within about twice the live attempts. At
// the defaults (65,536 keys, 5 attempts) that is roughly 60 MB in the worst
// case.
//
// Leftover risk: one wrong attempt holds a key for Window, so a flood of
// fresh keys can fill the map and lock out every login that needs a new key
// (429) until room appears. At the defaults that takes about 65,536 fresh
// client keys per minute against the relay (one IPv6 /48 holds 65,536
// /64s), or about 11,000 per minute against the cloud, where each client
// also creates up to 5 email keys. Mitigations beyond this package (an edge
// or trusted-proxy rate limit, a per-/48 aggregate, proof of work or a
// CAPTCHA) are deferred.
//
// # Clock
//
// The clock (Config.Now) is read only while holding the lock, so every
// key's attempts are recorded in time order even when requests race.
package ratelimit

import (
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"time"
)

// Defaults for the zero fields of Config.
const (
	DefaultMax      = 5
	DefaultWindow   = time.Minute
	DefaultCapacity = 1 << 16
)

// Config configures a Limiter. A zero field takes its default.
type Config struct {
	// Max is how many attempts a key may have in one Window; DefaultMax.
	Max int
	// Window is the sliding window; DefaultWindow.
	Window time.Duration
	// Capacity is the most keys tracked at once, of all namespaces
	// together; DefaultCapacity.
	Capacity int
	// Now is the clock; time.Now.
	Now func() time.Time
}

// Limiter is a login brute-force limiter. It is safe for concurrent use.
type Limiter struct {
	max      int
	window   time.Duration
	capacity int
	now      func() time.Time

	mu      sync.Mutex
	nextID  uint64
	last    time.Time         // stamp of the newest recorded attempt
	entries map[Key][]attempt // key → live attempts, oldest first, at most max
	queue   []queued          // recorded attempts from head on, oldest first
	head    int
	stale   int // released attempts possibly still queued (an upper bound)
	touched int // queue entries examined by sweep and fullWait, for tests
}

// attempt is one recorded attempt; id tells it apart from every other one,
// even one recorded at the same instant.
type attempt struct {
	at time.Time
	id uint64
}

// queued is one attempt on one key, in the record-order queue.
type queued struct {
	key Key
	attempt
}

// New returns a Limiter.
func New(cfg Config) *Limiter {
	l := &Limiter{max: cfg.Max, window: cfg.Window, capacity: cfg.Capacity, now: cfg.Now, entries: map[Key][]attempt{}}
	if l.max <= 0 {
		l.max = DefaultMax
	}
	if l.window <= 0 {
		l.window = DefaultWindow
	}
	if l.capacity <= 0 {
		l.capacity = DefaultCapacity
	}
	if l.now == nil {
		l.now = time.Now
	}
	return l
}

// Check returns how long the most blocked of keys must wait before its next
// attempt, or 0 if none is blocked. It records nothing. A key that is not
// tracked yet is never blocked here, even when the map is full (only
// Reserve fails closed).
func (l *Limiter) Check(keys ...Key) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.sweep(now)
	var wait time.Duration
	for _, k := range keys {
		if !k.IsZero() {
			wait = max(wait, l.wait(k, now))
		}
	}
	return wait
}

// Reserve checks keys and, if none is blocked and there is room for every
// new key, records one attempt on each of them, in one critical section.
// It returns the reservation, or no reservation and how long to wait
// (> 0), having recorded nothing. Zero keys and duplicates are skipped; a
// Reserve with no key left reserves nothing and returns 0.
func (l *Limiter) Reserve(keys ...Key) (Reservation, time.Duration) {
	ks := make([]Key, 0, len(keys))
	for _, k := range keys {
		if !k.IsZero() && !slices.Contains(ks, k) {
			ks = append(ks, k)
		}
	}
	if len(ks) == 0 {
		return Reservation{}, 0
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.sweep(now)
	var wait time.Duration
	newKeys := 0
	for _, k := range ks {
		wait = max(wait, l.wait(k, now)) // may drop k if it expired
		if _, ok := l.entries[k]; !ok {
			newKeys++
		}
	}
	if wait > 0 {
		return Reservation{}, wait
	}
	if len(l.entries)+newKeys > l.capacity {
		return Reservation{}, l.fullWait(now, newKeys)
	}
	at := now
	if at.Before(l.last) { // keep the queue sorted if the clock steps back
		at = l.last
	}
	l.last = at
	l.nextID++
	a := attempt{at: at, id: l.nextID}
	for _, k := range ks {
		l.entries[k] = append(l.entries[k], a)
		l.queue = append(l.queue, queued{key: k, attempt: a})
	}
	return Reservation{l: l, keys: ks, id: a.id}, 0
}

// Reservation is one attempt recorded by Reserve. The zero value reserves
// nothing.
type Reservation struct {
	l    *Limiter
	keys []Key
	id   uint64
}

// Release forgets the reservation's attempt on every key: the attempt
// succeeded, or failed through no fault of the client. Releasing twice, or
// after the attempt expired or its key was dropped, does nothing; it never
// removes another attempt.
func (r Reservation) Release() {
	if r.l == nil {
		return
	}
	l := r.l
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, k := range r.keys {
		as := l.entries[k]
		i := slices.IndexFunc(as, func(a attempt) bool { return a.id == r.id })
		if i < 0 {
			continue
		}
		l.stale++
		as = slices.Delete(as, i, i+1)
		if len(as) == 0 {
			delete(l.entries, k)
		} else {
			l.entries[k] = as
		}
	}
	l.compact()
}

// wait returns how long k must wait before its next attempt, or 0. The
// caller holds mu.
func (l *Limiter) wait(k Key, now time.Time) time.Duration {
	as := l.live(k, now)
	if len(as) < l.max {
		return 0
	}
	return as[len(as)-l.max].at.Add(l.window).Sub(now)
}

// live drops k's attempts that left the window and returns the rest (nil,
// and the key dropped, if none is left). The caller holds mu.
func (l *Limiter) live(k Key, now time.Time) []attempt {
	as, ok := l.entries[k]
	if !ok {
		return nil
	}
	i := 0
	for i < len(as) && !now.Before(as[i].at.Add(l.window)) {
		i++
	}
	if i == len(as) {
		delete(l.entries, k)
		return nil
	}
	as = as[i:]
	l.entries[k] = as
	return as
}

// sweep pops the queued attempts that left the window and drops the keys
// left without a live attempt. Amortized O(1) per recorded attempt. The
// caller holds mu.
func (l *Limiter) sweep(now time.Time) {
	for l.head < len(l.queue) && !now.Before(l.queue[l.head].at.Add(l.window)) {
		l.touched++
		l.live(l.queue[l.head].key, now)
		l.queue[l.head] = queued{}
		l.head++
	}
	l.compact()
}

// compact reclaims the popped head of the queue and, once released
// attempts may make up half of it, filters them out. Both are amortized
// O(1). The caller holds mu.
func (l *Limiter) compact() {
	n := len(l.queue) - l.head
	switch {
	case n == 0:
		l.queue, l.head, l.stale = l.queue[:0], 0, 0
	case l.stale > n/2 && n >= 64:
		kept := l.queue[:0]
		for _, q := range l.queue[l.head:] {
			if slices.ContainsFunc(l.entries[q.key], func(a attempt) bool { return a.id == q.id }) {
				kept = append(kept, q)
			}
		}
		clear(l.queue[len(kept):])
		l.queue, l.head, l.stale = kept, 0, 0
	case l.head > n && l.head >= 64:
		m := copy(l.queue, l.queue[l.head:])
		clear(l.queue[m:])
		l.queue, l.head = l.queue[:m], 0
	}
}

// fullWait is the wait of a Reserve refused for lack of room for need new
// keys: the time until the FIFO head, the oldest queued attempt, expires.
// O(1). It is a lower bound (the head may not be its key's last attempt,
// or may be released), so a retry may be refused again. Call it right
// after sweep, so the head has not expired. The caller holds mu.
func (l *Limiter) fullWait(now time.Time, need int) time.Duration {
	if need > l.capacity || l.head == len(l.queue) { // never fits (tiny Capacity)
		return l.window
	}
	l.touched++
	return l.queue[l.head].at.Add(l.window).Sub(now)
}

// RetryAfter is d as a Retry-After value: whole seconds, rounded up, at
// least 1.
func RetryAfter(d time.Duration) int {
	return max(1, int((d+time.Second-1)/time.Second))
}

// Key identifies what an attempt is counted against. The zero Key is no key.
type Key struct {
	ns    namespace
	value string
}

type namespace uint8

const (
	nsClient namespace = iota + 1
	nsEmail
	nsDevice
	nsClientNet
	nsEmailClient
	nsToken
)

// IsZero reports whether k is the zero Key (no key).
func (k Key) IsZero() bool { return k.ns == 0 }

// String is the key's value without its namespace, for logs: the client
// address or /64, the email, the device id, the client's /48, the client
// and the email, or the token id.
func (k Key) String() string { return k.value }

// EmailKey is the key of an email the caller already normalized (as its
// account lookup does). An empty email gives the zero Key, which Check and
// Reserve skip.
func EmailKey(normalized string) Key {
	if normalized == "" {
		return Key{}
	}
	return Key{ns: nsEmail, value: normalized}
}

// DeviceKey is the key of a known login device (a browser that logged in
// before), by a stable id the caller derives from it, e.g. the hex digest of
// its device cookie. It lives in its own namespace, so a device id never
// shares a budget with a client or an email of the same spelling. An empty
// id gives the zero Key, which Check and Reserve skip.
func DeviceKey(id string) Key {
	if id == "" {
		return Key{}
	}
	return Key{ns: nsDevice, value: id}
}

// TokenKey is the key of a mailed single-use token, by a stable id the
// caller derives from it, e.g. the hex digest of the token. It lives in its
// own namespace, so a token id never shares a budget with a client, an
// email or a device of the same spelling. An empty id gives the zero Key,
// which Check and Reserve skip.
func TokenKey(id string) Key {
	if id == "" {
		return Key{}
	}
	return Key{ns: nsToken, value: id}
}

// ClientNetKey is the /48 network of client, a key ClientKey or
// ClientResolver.Key returned, if client is a global unicast IPv6 /64;
// for every other key (IPv4, loopback, link-local, ULA, non-IP, non-client
// keys and the zero Key) it is the zero Key, which Check and Reserve skip.
// IPv4 is not grouped: a /24 is often many unrelated customers behind
// carrier-grade NAT, and IPv4 addresses are scarce enough on their own.
func ClientNetKey(client Key) Key {
	if client.ns != nsClient {
		return Key{}
	}
	p, err := netip.ParsePrefix(client.value)
	if err != nil || p.Bits() != 64 || !p.Addr().Is6() {
		return Key{}
	}
	n, err := p.Addr().Prefix(48)
	if err != nil {
		return Key{}
	}
	return Key{ns: nsClientNet, value: n.String()}
}

// EmailClientKey is the key of the email the caller already normalized as
// requested by client, a client key. An empty email or a key that is no
// client key gives the zero Key, which Check and Reserve skip. The two
// parts cannot run into each other: the client's length prefixes it.
func EmailClientKey(normalized string, client Key) Key {
	if normalized == "" || client.ns != nsClient {
		return Key{}
	}
	return Key{ns: nsEmailClient, value: strconv.Itoa(len(client.value)) + ":" + client.value + " " + normalized}
}

// ClientKey is the key of r's client, the host of r.RemoteAddr with its
// zone stripped: an IPv4 address (IPv4-mapped IPv6 unmapped), or a
// loopback, link-local or ULA IPv6 address, on its own; a global unicast
// IPv6 address by its /64. A RemoteAddr that is no IP address is keyed
// verbatim. Headers such as X-Forwarded-For are never read; behind a
// trusted reverse proxy use ClientResolver (see the package doc).
func ClientKey(r *http.Request) Key {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return Key{ns: nsClient, value: clientValue(host)}
}

func clientValue(host string) string {
	a, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	return addrKey(a).value
}

// addrKey is the client key of address a, grouped as ClientKey describes.
func addrKey(a netip.Addr) Key {
	a = a.WithZone("").Unmap()
	if a.Is4() || !a.IsGlobalUnicast() || a.IsPrivate() {
		return Key{ns: nsClient, value: a.String()}
	}
	p, err := a.Prefix(64)
	if err != nil {
		return Key{ns: nsClient, value: a.String()}
	}
	return Key{ns: nsClient, value: p.String()}
}
