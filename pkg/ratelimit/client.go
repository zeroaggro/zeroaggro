package ratelimit

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// ClientIPHeader is the header a trusted reverse proxy reports the client
// address in. The zero value is HeaderXForwardedFor.
type ClientIPHeader uint8

const (
	// HeaderXForwardedFor is X-Forwarded-For: a comma-separated address
	// list, one per hop, the newest on the right.
	HeaderXForwardedFor ClientIPHeader = iota
	// HeaderForwarded is RFC 7239 Forwarded: the for= parameter of each
	// element, the newest element on the right.
	HeaderForwarded
)

// ParseClientIPHeader parses a header setting, case-insensitively:
// "x-forwarded-for" (also the empty string) or "forwarded".
func ParseClientIPHeader(s string) (ClientIPHeader, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "x-forwarded-for":
		return HeaderXForwardedFor, nil
	case "forwarded":
		return HeaderForwarded, nil
	}
	return 0, fmt.Errorf("unknown client IP header %q: want x-forwarded-for or forwarded", s)
}

// String is the setting value ParseClientIPHeader accepts.
func (h ClientIPHeader) String() string {
	if h == HeaderForwarded {
		return "forwarded"
	}
	return "x-forwarded-for"
}

// ParseTrustedProxy parses one trusted proxy: a CIDR prefix, or a bare IP
// address (a /32 or /128). The prefix is masked. Zones and IPv4-mapped IPv6
// are rejected (write an IPv4 address in IPv4 form: peers are compared
// unmapped), and so is a /0, which would trust every address.
//
// List only the proxies' own addresses, as narrowly as possible: every
// address inside a trusted prefix may name any client in the header, so a
// trusted range that also holds ordinary hosts (a whole LAN) lets each of
// them choose its own limiter key.
func ParseTrustedProxy(s string) (netip.Prefix, error) {
	s = strings.TrimSpace(s)
	var p netip.Prefix
	if strings.Contains(s, "/") {
		var err error
		if p, err = netip.ParsePrefix(s); err != nil {
			return netip.Prefix{}, fmt.Errorf("trusted proxy %q: not an IP address or CIDR prefix", s)
		}
	} else {
		a, err := netip.ParseAddr(s)
		if err != nil || a.Zone() != "" {
			return netip.Prefix{}, fmt.Errorf("trusted proxy %q: not an IP address or CIDR prefix", s)
		}
		p = netip.PrefixFrom(a, a.BitLen())
	}
	if p.Addr().Is4In6() {
		return netip.Prefix{}, fmt.Errorf("trusted proxy %q: write IPv4 addresses in IPv4 form", s)
	}
	if p.Bits() == 0 {
		return netip.Prefix{}, fmt.Errorf("trusted proxy %q: trusts every address; list only your proxies", s)
	}
	return p.Masked(), nil
}

// ParseTrustedProxies parses a comma-separated list of ParseTrustedProxy
// entries. An empty (or all-space) list is no trusted proxy; an empty entry
// within a list is an error.
func ParseTrustedProxies(list string) ([]netip.Prefix, error) {
	if strings.TrimSpace(list) == "" {
		return nil, nil
	}
	var ps []netip.Prefix
	for _, s := range strings.Split(list, ",") {
		p, err := ParseTrustedProxy(s)
		if err != nil {
			return nil, err
		}
		ps = append(ps, p)
	}
	return ps, nil
}

// WithHeader returns c with Header set from a header setting
// (ParseClientIPHeader). A non-empty setting without any trusted proxy is an
// error: it would do nothing, since no header is read from an untrusted
// peer.
func (c ClientResolver) WithHeader(setting string) (ClientResolver, error) {
	h, err := ParseClientIPHeader(setting)
	if err != nil {
		return c, err
	}
	if strings.TrimSpace(setting) != "" && len(c.Trusted) == 0 {
		return c, fmt.Errorf("client IP header %q is set but no trusted proxy is: it is read only from a trusted proxy", setting)
	}
	c.Header = h
	return c, nil
}

// Bounds of the client-address walk. The walk visits at most maxHops hops
// from the right (a longer chain of trusted proxies falls back to the
// peer). X-Forwarded-For is walked in place, so its length does not matter
// and padding it cannot push the client's own entry out of reach. A
// Forwarded header must be parsed as a whole (quoted strings), so one over
// maxForwardHeaderBytes (all lines together) falls back to the peer.
const (
	maxHops               = 32
	maxForwardHeaderBytes = 8 << 10
)

// ClientResolver works out the client key of a request that may have come
// through trusted reverse proxies. The zero value trusts no proxy and is
// exactly ClientKey.
type ClientResolver struct {
	// Trusted are the proxies whose client-address header is believed.
	Trusted []netip.Prefix
	// Header is the header those proxies set.
	Header ClientIPHeader
}

// Key is r's client key. A TCP peer outside Trusted is the client
// (headers ignored), as in ClientKey. A trusted peer's Header is walked
// from the right, skipping trusted hops, and the first untrusted address is
// the client, grouped like ClientKey (IPv4 alone, global IPv6 by /64, ...).
// If every hop is trusted, the leftmost is the client. A missing or empty
// header, more than 32 trusted hops, or a malformed, obfuscated or
// "unknown" entry reached by the walk falls back to the peer; so does, with
// Forwarded, any syntax error or a header over 8 KiB. The walk never goes
// past an entry it cannot trust, so a client outside Trusted can only ever
// name itself (or, with Forwarded, fall back to the proxy's shared key).
// An address inside Trusted is believed and may name anyone; see
// ParseTrustedProxy. The proxies must overwrite or append to Header on
// every request; one that passes a client's header through unchanged lets
// the client name anyone.
func (c ClientResolver) Key(r *http.Request) Key {
	peer := ClientKey(r)
	if len(c.Trusted) == 0 {
		return peer
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	a, err := netip.ParseAddr(host)
	if err != nil || !c.trusted(a) {
		return peer
	}
	var hops func() (string, bool) // yields hops right to left
	if c.Header == HeaderForwarded {
		fwd, err := forwardedHops(r.Header.Values("Forwarded"))
		if err != nil {
			return peer
		}
		hops = fwd
	} else {
		hops = xffHops(r.Header.Values("X-Forwarded-For"))
	}
	var leftmost netip.Addr
	for n := 0; ; n++ {
		s, ok := hops()
		if !ok {
			break
		}
		if n == maxHops {
			return peer // more trusted hops than any real proxy chain
		}
		hop, err := parseHop(s)
		if err != nil {
			return peer // includes a missing or empty header
		}
		if !c.trusted(hop) {
			return addrKey(hop)
		}
		leftmost = hop
	}
	if !leftmost.IsValid() {
		return peer
	}
	return addrKey(leftmost)
}

// xffHops yields the X-Forwarded-For entries of lines right to left (the
// last line's last entry first), without splitting or copying the whole
// header, so a padded header costs only the hops the walk visits. No
// header yields one empty hop.
func xffHops(lines []string) func() (string, bool) {
	if len(lines) == 0 {
		lines = []string{""}
	}
	li := len(lines) - 1
	rest := lines[li]
	done := false
	return func() (string, bool) {
		if done {
			return "", false
		}
		i := strings.LastIndexByte(rest, ',')
		hop := rest[i+1:]
		if i >= 0 {
			rest = rest[:i]
		} else if li > 0 {
			li--
			rest = lines[li]
		} else {
			done = true
		}
		return hop, true
	}
}

// forwardedHops parses the Forwarded lines (at most maxForwardHeaderBytes
// together; a longer header is an error) and yields their for= values
// right to left.
func forwardedHops(lines []string) (func() (string, bool), error) {
	size := 0
	for _, l := range lines {
		size += len(l) + 1
	}
	if size > maxForwardHeaderBytes {
		return nil, errors.New("forwarded header too long")
	}
	hops, err := forwardedFor(lines)
	if err != nil {
		return nil, err
	}
	i := len(hops)
	return func() (string, bool) {
		if i == 0 {
			return "", false
		}
		i--
		return hops[i], true
	}, nil
}

// trusted reports whether a (zone stripped, unmapped) is a trusted proxy.
func (c ClientResolver) trusted(a netip.Addr) bool {
	a = a.WithZone("").Unmap()
	for _, p := range c.Trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

var errBadHop = errors.New("malformed hop")

// parseHop parses one hop address: an IP address, optionally with a port
// (v4:port, [v6]:port) or in brackets ([v6]); a zone is stripped and an
// IPv4-mapped address unmapped. Anything else (an obfuscated identifier,
// "unknown", garbage) is errBadHop.
func parseHop(s string) (netip.Addr, error) {
	s = strings.TrimSpace(s)
	if a, err := netip.ParseAddr(s); err == nil {
		return a.WithZone("").Unmap(), nil
	}
	host := s
	if h, port, err := net.SplitHostPort(s); err == nil {
		if !validPort(port) {
			return netip.Addr{}, errBadHop
		}
		host = h
		if strings.HasPrefix(s, "[") != strings.Contains(h, ":") {
			return netip.Addr{}, errBadHop // [v4]:port or v6:port
		}
	} else if len(s) > 2 && s[0] == '[' && s[len(s)-1] == ']' {
		host = s[1 : len(s)-1]
		if !strings.Contains(host, ":") {
			return netip.Addr{}, errBadHop // [v4]
		}
	} else {
		return netip.Addr{}, errBadHop
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, errBadHop
	}
	return a.WithZone("").Unmap(), nil
}

// validPort accepts a decimal port or an RFC 7239 obfuscated port (_x).
func validPort(p string) bool {
	if len(p) > 1 && p[0] == '_' {
		return true
	}
	if p == "" || len(p) > 5 {
		return false
	}
	for _, c := range p {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// forwardedFor returns the for= value of every element of the RFC 7239
// Forwarded header lines, in order, unquoted. An element without for= gives
// "", and so does one with for= twice (hops the walk cannot trust). A
// syntax error (an unterminated quote)
// fails the whole header.
func forwardedFor(lines []string) ([]string, error) {
	s := strings.Join(lines, ",")
	var hops []string
	var name, value strings.Builder
	inValue, quoted := false, false
	var forValue string
	fors := 0
	endPair := func() {
		if strings.EqualFold(name.String(), "for") {
			if fors++; fors == 1 {
				forValue = value.String()
			} else {
				forValue = "" // a repeated for= is malformed
			}
		}
		name.Reset()
		value.Reset()
		inValue = false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case quoted:
			switch ch {
			case '\\':
				if i+1 < len(s) {
					i++
					value.WriteByte(s[i])
				}
			case '"':
				quoted = false
			default:
				value.WriteByte(ch)
			}
		case ch == '"' && inValue:
			quoted = true
		case ch == '=' && !inValue:
			inValue = true
		case ch == ';':
			endPair()
		case ch == ',':
			endPair()
			hops = append(hops, forValue)
			forValue, fors = "", 0
		case ch == ' ' || ch == '\t':
			// optional whitespace around elements and pairs
		case inValue:
			value.WriteByte(ch)
		default:
			name.WriteByte(ch)
		}
	}
	if quoted {
		return nil, errors.New("unterminated quoted string")
	}
	endPair()
	hops = append(hops, forValue)
	return hops, nil
}
