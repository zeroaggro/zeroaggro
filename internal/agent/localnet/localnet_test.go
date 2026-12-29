package localnet

import (
	"net/netip"
	"testing"
)

func TestIsLoopbackHost(t *testing.T) {
	for host, want := range map[string]bool{
		"127.0.0.1":        true,
		"127.2.3.4":        true,
		"127.255.255.255":  true,
		"::1":              true,
		"::ffff:127.0.0.1": true,
		"::1%lo":           true, // zoned loopback
		"localhost":        true,
		"LOCALHOST":        true,
		"LocalHost":        true,

		"localhost.":             false, // trailing dot: absolute DNS name
		"localhost.example.com":  false,
		"example.com":            false,
		"10.0.0.1":               false,
		"192.168.1.1":            false,
		"169.254.1.1":            false,
		"0.0.0.0":                false,
		"::":                     false,
		"::ffff:10.0.0.1":        false,
		"128.0.0.1":              false,
		"":                       false,
		"127.0.0.1.nip.io":       false,
		"[::1]":                  false, // callers pass Hostname(), without brackets
		"0x7f000001":             false, // not a canonical literal
		"2130706433":             false,
		"fe80::1":                false,
		"::1:0":                  false,
		"localhost\x00evil.test": false,
		"localhoſt":              false, // long s: Unicode-folds to "s", not ASCII
		"LOCALHOſT":              false,
	} {
		if got := IsLoopbackHost(host); got != want {
			t.Errorf("IsLoopbackHost(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestIsLoopbackIP(t *testing.T) {
	if IsLoopbackIP(netip.Addr{}) {
		t.Error("zero Addr is loopback")
	}
	if !IsLoopbackIP(netip.MustParseAddr("::ffff:127.9.9.9")) {
		t.Error("mapped loopback rejected")
	}
}
