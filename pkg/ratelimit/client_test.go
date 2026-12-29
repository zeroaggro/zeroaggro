package ratelimit_test

import (
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/zeroaggro/zeroaggro/pkg/ratelimit"
)

func mustProxies(t *testing.T, list string) []netip.Prefix {
	t.Helper()
	ps, err := ratelimit.ParseTrustedProxies(list)
	if err != nil {
		t.Fatalf("ParseTrustedProxies(%q): %v", list, err)
	}
	return ps
}

func TestClientResolverKey(t *testing.T) {
	const proxies = "10.0.0.0/8, 2001:db8:ffff::/48, 192.0.2.10"
	type tc struct {
		header ratelimit.ClientIPHeader
		remote string
		values []string // header lines
		want   string
	}
	xff, fwd := ratelimit.HeaderXForwardedFor, ratelimit.HeaderForwarded
	for name, c := range map[string]tc{
		// The peer is not a trusted proxy: the header is never read.
		"spoofed XFF from an untrusted peer": {xff, "198.51.100.7:4000", []string{"203.0.113.9"}, "198.51.100.7"},
		"spoofed Forwarded, untrusted peer":  {fwd, "198.51.100.7:4000", []string{"for=203.0.113.9"}, "198.51.100.7"},
		"trusted peer, no header":            {xff, "10.0.0.1:4000", nil, "10.0.0.1"},
		"trusted peer, empty header":         {xff, "10.0.0.1:4000", []string{""}, "10.0.0.1"},
		"trusted peer, blank entries":        {xff, "10.0.0.1:4000", []string{" , "}, "10.0.0.1"},
		"one proxy":                          {xff, "10.0.0.1:4000", []string{"203.0.113.9"}, "203.0.113.9"},
		"chain through two trusted hops":     {xff, "10.0.0.1:4000", []string{"203.0.113.9, 10.1.2.3, 192.0.2.10"}, "203.0.113.9"},
		// The client wrote the left part itself: only the rightmost
		// untrusted entry counts.
		"spoofed left entries ignored":    {xff, "10.0.0.1:4000", []string{"1.1.1.1, 8.8.8.8, 203.0.113.9"}, "203.0.113.9"},
		"spoofed left, two trusted hops":  {xff, "10.0.0.1:4000", []string{"1.1.1.1, 203.0.113.9, 10.9.9.9"}, "203.0.113.9"},
		"multiple XFF header lines":       {xff, "10.0.0.1:4000", []string{"1.1.1.1, 203.0.113.9", "10.2.2.2"}, "203.0.113.9"},
		"multiple lines, last one client": {xff, "10.0.0.1:4000", []string{"1.1.1.1", "203.0.113.9"}, "203.0.113.9"},
		"malformed rightmost entry":       {xff, "10.0.0.1:4000", []string{"203.0.113.9, garbage"}, "10.0.0.1"},
		"malformed after a trusted hop":   {xff, "10.0.0.1:4000", []string{"203.0.113.9, nope, 10.2.2.2"}, "10.0.0.1"},
		"empty entry reached by the walk": {xff, "10.0.0.1:4000", []string{"203.0.113.9,,10.2.2.2"}, "10.0.0.1"},
		"malformed entry left of client":  {xff, "10.0.0.1:4000", []string{"garbage, 203.0.113.9"}, "203.0.113.9"},
		"every hop trusted: leftmost":     {xff, "10.0.0.1:4000", []string{"10.3.3.3, 10.2.2.2"}, "10.3.3.3"},
		"IPv6 client grouped by /64":      {xff, "10.0.0.1:4000", []string{"2001:db8:1:2::abcd"}, "2001:db8:1:2::/64"},
		"IPv6 trusted peer and hops":      {xff, "[2001:db8:ffff::1]:443", []string{"2001:db8:1:2::1, 2001:db8:ffff:1::2"}, "2001:db8:1:2::/64"},
		"XFF entry with port":             {xff, "10.0.0.1:4000", []string{"203.0.113.9:5555"}, "203.0.113.9"},
		"XFF bracketed IPv6 with port":    {xff, "10.0.0.1:4000", []string{"[2001:db8:1:2::1]:5555"}, "2001:db8:1:2::/64"},
		"XFF IPv4-mapped entry":           {xff, "10.0.0.1:4000", []string{"::ffff:203.0.113.9"}, "203.0.113.9"},
		"XFF bad port":                    {xff, "10.0.0.1:4000", []string{"203.0.113.9:http"}, "10.0.0.1"},
		"XFF bracketed IPv4":              {xff, "10.0.0.1:4000", []string{"[203.0.113.9]:80"}, "10.0.0.1"},
		"ULA client keyed alone":          {xff, "10.0.0.1:4000", []string{"fd00::1"}, "fd00::1"},
		// IPv4-mapped peer in an IPv4 trusted prefix.
		"IPv4-mapped peer is trusted": {xff, "[::ffff:10.0.0.1]:4000", []string{"203.0.113.9"}, "203.0.113.9"},
		"zoned peer":                  {xff, "[2001:db8:ffff::1%eth0]:443", []string{"203.0.113.9"}, "203.0.113.9"},
		"non-IP peer":                 {xff, "@", []string{"203.0.113.9"}, "@"},
		// RFC 7239 Forwarded.
		"Forwarded plain":               {fwd, "10.0.0.1:4000", []string{"for=203.0.113.9"}, "203.0.113.9"},
		"Forwarded quoted with port":    {fwd, "10.0.0.1:4000", []string{`for="203.0.113.9:4711"`}, "203.0.113.9"},
		"Forwarded IPv6":                {fwd, "10.0.0.1:4000", []string{`for="[2001:db8:1:2::1]:4711"`}, "2001:db8:1:2::/64"},
		"Forwarded IPv6 no port":        {fwd, "10.0.0.1:4000", []string{`For="[2001:db8:1:2::1]"`}, "2001:db8:1:2::/64"},
		"Forwarded params and chain":    {fwd, "10.0.0.1:4000", []string{`for=1.1.1.1;proto=https, for=203.0.113.9;by=10.0.0.1;host="a,b;c", for=10.2.2.2`}, "203.0.113.9"},
		"Forwarded multiple lines":      {fwd, "10.0.0.1:4000", []string{"for=1.1.1.1, for=203.0.113.9", "for=10.2.2.2"}, "203.0.113.9"},
		"Forwarded unknown":             {fwd, "10.0.0.1:4000", []string{"for=203.0.113.9, for=unknown"}, "10.0.0.1"},
		"Forwarded obfuscated":          {fwd, "10.0.0.1:4000", []string{`for=203.0.113.9, for="_hidden"`}, "10.0.0.1"},
		"Forwarded obfuscated port":     {fwd, "10.0.0.1:4000", []string{`for="203.0.113.9:_p1"`}, "203.0.113.9"},
		"Forwarded element without for": {fwd, "10.0.0.1:4000", []string{"for=203.0.113.9, by=10.0.0.1"}, "10.0.0.1"},
		"Forwarded repeated for":        {fwd, "10.0.0.1:4000", []string{"for=1.1.1.1;for=203.0.113.9"}, "10.0.0.1"},
		"Forwarded unterminated quote":  {fwd, "10.0.0.1:4000", []string{`for="203.0.113.9`}, "10.0.0.1"},
		"Forwarded escaped quote":       {fwd, "10.0.0.1:4000", []string{`for="203.0.113.\9"`}, "203.0.113.9"},
		"Forwarded ignores XFF":         {fwd, "10.0.0.1:4000", nil, "10.0.0.1"},
		"XFF ignores Forwarded":         {xff, "10.0.0.1:4000", nil, "10.0.0.1"},
		// By design, an address inside a trusted prefix is believed, even a
		// host that is no proxy: it can name any client. That is why only
		// the proxies' own addresses may be listed (ParseTrustedProxy).
		"host inside a trusted range names anyone": {xff, "10.0.0.50:4000", []string{"6.6.6.6"}, "6.6.6.6"},
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/", nil)
			r.RemoteAddr = c.remote
			// The other header is never read.
			own, other, otherValue := "X-Forwarded-For", "Forwarded", "for=203.0.113.200"
			if c.header == fwd {
				own, other, otherValue = "Forwarded", "X-Forwarded-For", "203.0.113.200"
			}
			for _, v := range c.values {
				r.Header.Add(own, v)
			}
			r.Header.Set(other, otherValue)
			res := ratelimit.ClientResolver{Trusted: mustProxies(t, proxies), Header: c.header}
			if got := res.Key(r); got != client(c.want) {
				t.Fatalf("Key = %q, want %q", got, c.want)
			}
		})
	}
}

// X-Forwarded-For is walked in place from the right: padding to its left,
// in one line or several, cannot push the client's own (rightmost
// untrusted) entry out of reach, whatever its size. More than 32 trusted
// hops fall back to the peer.
func TestClientResolverXFFPaddingAndHopLimit(t *testing.T) {
	res := ratelimit.ClientResolver{Trusted: mustProxies(t, "10.0.0.0/8")}
	pad := strings.Repeat("6.6.6.6,", 1<<16)
	for name, c := range map[string]struct {
		lines []string
		want  string
	}{
		"padded line":            {[]string{pad + "203.0.113.9"}, "203.0.113.9"},
		"padded lines":           {[]string{pad, pad, "203.0.113.9, 10.1.1.1"}, "203.0.113.9"},
		"32 trusted hops":        {[]string{"203.0.113.9" + strings.Repeat(", 10.1.1.1", 31)}, "203.0.113.9"},
		"33 trusted hops: peer":  {[]string{"203.0.113.9" + strings.Repeat(", 10.1.1.1", 33)}, "10.0.0.1"},
		"32 hops all trusted":    {[]string{strings.TrimPrefix(strings.Repeat(", 10.1.1.1", 32), ", ")}, "10.1.1.1"},
		"trailing comma is peer": {[]string{"203.0.113.9,"}, "10.0.0.1"},
	} {
		r := httptest.NewRequest("POST", "/", nil)
		r.RemoteAddr = "10.0.0.1:4000"
		for _, l := range c.lines {
			r.Header.Add("X-Forwarded-For", l)
		}
		if got := res.Key(r); got != client(c.want) {
			t.Errorf("%s: Key = %q, want %q", name, got, c.want)
		}
	}
}

// A Forwarded header must be parsed whole, so one over 8 KiB (all lines
// together) falls back to the peer.
func TestClientResolverOversizedForwarded(t *testing.T) {
	res := ratelimit.ClientResolver{Trusted: mustProxies(t, "10.0.0.0/8"), Header: ratelimit.HeaderForwarded}
	for _, c := range []struct {
		pad  int
		want string
	}{{9 << 10, "10.0.0.1"}, {7 << 10, "203.0.113.9"}} {
		r := httptest.NewRequest("POST", "/", nil)
		r.RemoteAddr = "10.0.0.1:4000"
		r.Header.Set("Forwarded", strings.Repeat(",", c.pad)+"for=203.0.113.9")
		if got := res.Key(r); got != client(c.want) {
			t.Errorf("pad %d: Key = %q, want %q", c.pad, got, c.want)
		}
	}
}

func TestClientResolverWithHeader(t *testing.T) {
	trusted := ratelimit.ClientResolver{Trusted: mustProxies(t, "192.0.2.1")}
	if got, err := trusted.WithHeader("forwarded"); err != nil || got.Header != ratelimit.HeaderForwarded || len(got.Trusted) != 1 {
		t.Fatalf("WithHeader(forwarded) = %+v, %v", got, err)
	}
	if got, err := trusted.WithHeader(""); err != nil || got.Header != ratelimit.HeaderXForwardedFor {
		t.Fatalf("WithHeader(\"\") = %+v, %v", got, err)
	}
	if _, err := trusted.WithHeader("x-real-ip"); err == nil {
		t.Fatal("WithHeader(x-real-ip) accepted")
	}
	// A header setting without a trusted proxy would do nothing.
	if _, err := (ratelimit.ClientResolver{}).WithHeader("x-forwarded-for"); err == nil {
		t.Fatal("WithHeader without trusted proxies accepted")
	}
	if _, err := (ratelimit.ClientResolver{}).WithHeader(""); err != nil {
		t.Fatalf("empty setting without trusted proxies: %v", err)
	}
}

// The zero resolver, and one without trusted proxies, is ClientKey.
func TestClientResolverZeroIsClientKey(t *testing.T) {
	for _, remote := range []string{"10.0.0.1:1", "[2001:db8:1:2::1]:1", "[::ffff:10.0.0.1]:1", "junk"} {
		r := httptest.NewRequest("POST", "/", nil)
		r.RemoteAddr = remote
		r.Header.Set("X-Forwarded-For", "203.0.113.9")
		r.Header.Set("Forwarded", "for=203.0.113.9")
		for _, res := range []ratelimit.ClientResolver{{}, {Header: ratelimit.HeaderForwarded}} {
			if got, want := res.Key(r), ratelimit.ClientKey(r); got != want {
				t.Errorf("%+v.Key(%q) = %q, want ClientKey %q", res, remote, got, want)
			}
		}
	}
}

func TestParseTrustedProxies(t *testing.T) {
	ok := map[string][]string{
		"":                                 nil,
		"  ":                               nil,
		"10.0.0.0/8":                       {"10.0.0.0/8"},
		"10.1.2.3/8":                       {"10.0.0.0/8"}, // masked
		" 192.0.2.10 , 2001:db8::1":        {"192.0.2.10/32", "2001:db8::1/128"},
		"2001:db8:ffff::/48,172.16.0.0/12": {"2001:db8:ffff::/48", "172.16.0.0/12"},
	}
	for in, want := range ok {
		ps, err := ratelimit.ParseTrustedProxies(in)
		if err != nil {
			t.Errorf("ParseTrustedProxies(%q): %v", in, err)
			continue
		}
		var got []string
		for _, p := range ps {
			got = append(got, p.String())
		}
		if !slices.Equal(got, want) {
			t.Errorf("ParseTrustedProxies(%q) = %v, want %v", in, got, want)
		}
	}
	for _, in := range []string{
		"garbage", "10.0.0.0/33", "10.0.0.0/8,", ",10.0.0.0/8", "10.0.0.0/8,,192.0.2.1",
		"fe80::1%eth0", "::ffff:10.0.0.1", "::ffff:10.0.0.0/104", "10.0.0.0/", "10.0.0.1:80",
		"0.0.0.0/0", "::/0", "10.0.0.0/8, 1.2.3.4/0",
	} {
		if ps, err := ratelimit.ParseTrustedProxies(in); err == nil {
			t.Errorf("ParseTrustedProxies(%q) = %v, want an error", in, ps)
		}
	}
}

func TestParseClientIPHeader(t *testing.T) {
	for in, want := range map[string]ratelimit.ClientIPHeader{
		"":                ratelimit.HeaderXForwardedFor,
		"x-forwarded-for": ratelimit.HeaderXForwardedFor,
		"X-Forwarded-For": ratelimit.HeaderXForwardedFor,
		"forwarded":       ratelimit.HeaderForwarded,
		" Forwarded ":     ratelimit.HeaderForwarded,
	} {
		got, err := ratelimit.ParseClientIPHeader(in)
		if err != nil || got != want {
			t.Errorf("ParseClientIPHeader(%q) = %v, %v; want %v", in, got, err, want)
		}
		if again, _ := ratelimit.ParseClientIPHeader(got.String()); again != got {
			t.Errorf("String() %q does not parse back", got)
		}
	}
	for _, in := range []string{"x-real-ip", "xff", "forwarded-for"} {
		if _, err := ratelimit.ParseClientIPHeader(in); err == nil {
			t.Errorf("ParseClientIPHeader(%q) accepted", in)
		}
	}
}
