package collector_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

func TestSanitizeTitle(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"plain", "Backup failed", "Backup failed"},
		{"whitespace runs", "  Backup\r\n\tfailed  ", "Backup failed"},
		{"control chars", "a\x00b\x1bc", "a b c"},
		{"bidi dropped", "evil‮txt.exe", "eviltxt.exe"},
		{"invalid utf8", "ok\xffok", "okok"},
		{"blank uses fallback", " \x07 ", "rule-1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := collector.SanitizeTitle(tc.in, "rule-1"); got != tc.want {
				t.Fatalf("SanitizeTitle(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
	long := collector.SanitizeTitle(strings.Repeat("ü", 1000), "x")
	if n := utf8.RuneCountInString(long); n != protocol.MaxTitleLen || !strings.HasSuffix(long, "…") {
		t.Fatalf("long title: %d runes", n)
	}
}

func TestSanitizeDetail(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"keeps lines and tabs", "From: a\r\nSubject:\tb", "From: a\nSubject:\tb"},
		{"control to space", "a\x00b", "a b"},
		{"bidi dropped", "a⁦b⁩", "ab"},
		{"trimmed", "\n x \n", "x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := collector.SanitizeDetail(tc.in); got != tc.want {
				t.Fatalf("SanitizeDetail(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
	long := collector.SanitizeDetail(strings.Repeat("a", protocol.MaxDetailLen+10))
	if n := utf8.RuneCountInString(long); n != protocol.MaxDetailLen || !strings.HasSuffix(long, "…") {
		t.Fatalf("long detail: %d runes", n)
	}
}

func TestSanitizeKey(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"plain", "backup:nas", "backup:nas"},
		{"control to space, trimmed", "\x00a\x01b ", "a b"},
		{"bidi dropped", "a‮b", "ab"},
		{"blank uses fallback", " \t ", "rule-1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := collector.SanitizeKey(tc.in, "rule-1"); got != tc.want {
				t.Fatalf("SanitizeKey(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	// Long keys are cut to a valid prefix plus a hash of the whole key:
	// deterministic, within the limit, and distinct for distinct inputs.
	a := strings.Repeat("ü", protocol.MaxStableKeyLen) + "a"
	b := strings.Repeat("ü", protocol.MaxStableKeyLen) + "b"
	ka, kb := collector.SanitizeKey(a, "x"), collector.SanitizeKey(b, "x")
	for _, k := range []string{ka, kb} {
		if len(k) > protocol.MaxStableKeyLen || !utf8.ValidString(k) || !strings.Contains(k, "~") {
			t.Fatalf("long key %q: %d bytes", k, len(k))
		}
		if err := protocol.StableKey(k).Validate(); err != nil {
			t.Fatalf("long key invalid: %v", err)
		}
	}
	if ka == kb || ka != collector.SanitizeKey(a, "x") {
		t.Fatalf("long keys not distinct/deterministic: %q %q", ka, kb)
	}
}
