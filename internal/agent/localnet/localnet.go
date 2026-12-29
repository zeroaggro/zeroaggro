// Package localnet holds the agent's single definition of "loopback". The
// config allowlist for local JSON targets, the collector's dial guard and the
// cleartext-token warning all use it, so the rule cannot drift between them.
package localnet

import (
	"net/netip"
)

// IsLoopbackIP reports whether ip is a loopback address: 127.0.0.0/8, ::1,
// or an IPv4-mapped loopback (::ffff:127.x.y.z). The zero Addr is not.
func IsLoopbackIP(ip netip.Addr) bool {
	return ip.Unmap().IsLoopback()
}

// IsLoopbackHost reports whether host (a URL host without port or brackets,
// as url.URL.Hostname returns it) names loopback by itself: a literal
// loopback IP, or "localhost" in any ASCII letter case. Unicode case folding
// is deliberately not applied ("localhoſt" with a long s is not localhost).
//
// "localhost." (trailing dot) is not accepted: an absolute name skips the
// hosts file on some resolvers and goes to DNS, so it is not guaranteed to
// mean this machine. Other names are never loopback here, even if they
// resolve to 127.0.0.1; the dial guard checks resolved addresses separately.
func IsLoopbackHost(host string) bool {
	if asciiEqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && IsLoopbackIP(ip)
}

// asciiEqualFold reports whether s equals the lower-case ASCII string lower,
// ignoring ASCII letter case only.
func asciiEqualFold(s, lower string) bool {
	if len(s) != len(lower) {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lower[i] {
			return false
		}
	}
	return true
}
