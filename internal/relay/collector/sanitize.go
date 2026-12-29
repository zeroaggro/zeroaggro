package collector

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Sanitising: an adapter's issue text is filled from what the source
// reports (mail headers, entity names), so it is cleaned and cut to the
// protocol limits before it leaves the relay.

// SanitizeTitle makes one line of at most protocol.MaxTitleLen runes with
// protocol.TitleWithSuffix (the receivers' one title rule: no control or
// bidi characters); runs of white space become one space first, and
// fallback is used when nothing printable is left.
func SanitizeTitle(s, fallback string) string {
	return protocol.TitleWithSuffix(strings.Join(strings.FieldsFunc(cleanText(s, false), unicode.IsSpace), " "), "", fallback)
}

// SanitizeDetail keeps newlines and tabs, drops other control and bidi
// characters, and cuts to protocol.MaxDetailLen runes.
func SanitizeDetail(s string) string {
	return cutRunes(strings.TrimSpace(cleanText(s, true)), protocol.MaxDetailLen)
}

// keyHashLen is the hex length of the hash suffix of a shortened key.
const keyHashLen = 16

// SanitizeKey removes control and bidi characters, uses fallback when
// nothing is left, and shortens a key over protocol.MaxStableKeyLen bytes
// to a prefix plus "~" and a hash of the whole key, so distinct long keys
// stay distinct. It is deterministic: the same input always gives the same
// key.
func SanitizeKey(s, fallback string) string {
	s = strings.TrimSpace(cleanText(s, false))
	if s == "" {
		s = fallback
	}
	if len(s) <= protocol.MaxStableKeyLen {
		return s
	}
	sum := sha256.Sum256([]byte(s))
	suffix := "~" + hex.EncodeToString(sum[:])[:keyHashLen]
	prefix := s[:protocol.MaxStableKeyLen-len(suffix)]
	for !utf8.ValidString(prefix) {
		prefix = prefix[:len(prefix)-1]
	}
	return prefix + suffix
}

// cleanText makes s valid UTF-8, drops Unicode bidi controls (e.g. U+202E,
// which would make a text render differently from what it says) and
// replaces control characters with a space (keeping \n and \t when
// keepLines).
func cleanText(s string, keepLines bool) string {
	return strings.Map(func(r rune) rune {
		if keepLines && (r == '\n' || r == '\t') {
			return r
		}
		if unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
		if unicode.IsControl(r) || r == utf8.RuneError {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(strings.ReplaceAll(s, "\r\n", "\n"), ""))
}

// cutRunes cuts s to at most n runes, ending in "…" when cut.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n-1])) + "…"
}
