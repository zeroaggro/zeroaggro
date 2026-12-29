package update

import (
	"fmt"
	"strconv"
	"strings"
)

// Version is a parsed ZeroAggro release version: "v" followed by a SemVer
// 2.0.0 version without build metadata, e.g. v1.2.3 or
// v1.2.4-edge.500.g0a1b2c3. The zero Version is not valid; obtain one from
// ParseVersion.
type Version struct {
	major, minor, patch uint64
	pre                 []prereleaseID
}

// MaxVersionLen is the maximum length in bytes of a version string. It fits
// the heartbeat's protocol.MaxUpdateVersionLen, so every version a client
// accepts can be reported back unchanged.
const MaxVersionLen = 64

// prereleaseID is one dot-separated pre-release identifier.
type prereleaseID struct {
	s       string
	numeric bool
	n       uint64 // value when numeric
}

// ParseVersion parses s strictly: a mandatory leading "v", three numeric
// core identifiers without leading zeros, an optional pre-release of
// dot-separated non-empty identifiers of [0-9A-Za-z-] (numeric ones without
// leading zeros), and no "+build" metadata. Numbers must fit in a uint64,
// and s must be at most MaxVersionLen bytes. Errors match ErrInvalidVersion.
func ParseVersion(s string) (Version, error) {
	if len(s) > MaxVersionLen {
		return Version{}, fmt.Errorf("%w: %d bytes, at most %d allowed", ErrInvalidVersion, len(s), MaxVersionLen)
	}
	bad := func(reason string) (Version, error) {
		return Version{}, fmt.Errorf("%w: %q: %s", ErrInvalidVersion, s, reason)
	}
	if !strings.HasPrefix(s, "v") {
		return bad(`must start with "v"`)
	}
	if strings.Contains(s, "+") {
		return bad("build metadata is not allowed")
	}
	core, pre, hasPre := strings.Cut(s[1:], "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return bad("must be v<major>.<minor>.<patch>")
	}
	var nums [3]uint64
	for i, p := range parts {
		n, err := parseNumeric(p)
		if err != nil {
			return bad(err.Error())
		}
		nums[i] = n
	}
	v := Version{major: nums[0], minor: nums[1], patch: nums[2]}
	if hasPre {
		for _, id := range strings.Split(pre, ".") {
			if id == "" {
				return bad("empty pre-release identifier")
			}
			if !isIdentChars(id) {
				return bad("pre-release identifiers must only contain [0-9A-Za-z-]")
			}
			if isDigits(id) {
				n, err := parseNumeric(id)
				if err != nil {
					return bad(err.Error())
				}
				v.pre = append(v.pre, prereleaseID{s: id, numeric: true, n: n})
				continue
			}
			v.pre = append(v.pre, prereleaseID{s: id})
		}
	}
	return v, nil
}

// parseNumeric parses a numeric identifier: digits only, no leading zero,
// fits in a uint64.
func parseNumeric(s string) (uint64, error) {
	if s == "" || !isDigits(s) {
		return 0, fmt.Errorf("%q is not a number", s)
	}
	if len(s) > 1 && s[0] == '0' {
		return 0, fmt.Errorf("%q has a leading zero", s)
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%q overflows uint64", s)
	}
	return n, nil
}

func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

func isIdentChars(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-') {
			return false
		}
	}
	return true
}

// Compare returns -1, 0 or +1 when v sorts before, equal to or after w, by
// SemVer 2.0.0 precedence: a release sorts after its pre-releases;
// pre-release identifiers compare numerically when both are numeric, a
// numeric identifier sorts before an alphanumeric one, alphanumeric ones
// compare in ASCII order, and a shorter list sorts before a longer one it is
// a prefix of.
func (v Version) Compare(w Version) int {
	if c := cmpUint(v.major, w.major); c != 0 {
		return c
	}
	if c := cmpUint(v.minor, w.minor); c != 0 {
		return c
	}
	if c := cmpUint(v.patch, w.patch); c != 0 {
		return c
	}
	switch {
	case len(v.pre) == 0 && len(w.pre) == 0:
		return 0
	case len(v.pre) == 0:
		return 1
	case len(w.pre) == 0:
		return -1
	}
	for i := 0; i < len(v.pre) && i < len(w.pre); i++ {
		a, b := v.pre[i], w.pre[i]
		var c int
		switch {
		case a.numeric && b.numeric:
			c = cmpUint(a.n, b.n)
		case a.numeric:
			c = -1
		case b.numeric:
			c = 1
		default:
			c = strings.Compare(a.s, b.s)
		}
		if c != 0 {
			return c
		}
	}
	return cmpUint(uint64(len(v.pre)), uint64(len(w.pre)))
}

func cmpUint(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// String returns the canonical form, e.g. "v1.2.3-edge.5.g0a1b2c3".
func (v Version) String() string {
	s := fmt.Sprintf("v%d.%d.%d", v.major, v.minor, v.patch)
	if len(v.pre) > 0 {
		ids := make([]string, len(v.pre))
		for i, id := range v.pre {
			ids[i] = id.s
		}
		s += "-" + strings.Join(ids, ".")
	}
	return s
}

// Major returns the major version number.
func (v Version) Major() uint64 { return v.major }

// Minor returns the minor version number.
func (v Version) Minor() uint64 { return v.minor }

// Patch returns the patch version number.
func (v Version) Patch() uint64 { return v.patch }

// IsEdge reports whether v is an edge build: its pre-release is exactly
// edge.<height>.g<sha7>, the format of every edge channel version.
func (v Version) IsEdge() bool {
	_, ok := v.edgeCommitPrefix()
	return ok
}

// IsPrerelease reports whether v has a pre-release part.
func (v Version) IsPrerelease() bool { return len(v.pre) > 0 }

// edgeCommitPrefix reports whether v's pre-release is exactly
// edge.<height>.g<sha7>: height a decimal without leading zero, sha7 seven
// lowercase hex digits. It returns the sha7.
func (v Version) edgeCommitPrefix() (string, bool) {
	if len(v.pre) != 3 || v.pre[0].s != "edge" || !v.pre[1].numeric {
		return "", false
	}
	g := v.pre[2].s
	if len(g) != 8 || g[0] != 'g' || !isLowerHex(g[1:]) {
		return "", false
	}
	return g[1:], true
}

func isLowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return s != ""
}
