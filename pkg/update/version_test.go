package update_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// TestParseVersionLength: a version of MaxVersionLen bytes parses, one byte
// more does not, and the cap fits what a heartbeat may carry.
func TestParseVersionLength(t *testing.T) {
	head := "v1.2.3-"
	if _, err := update.ParseVersion(head + strings.Repeat("a", update.MaxVersionLen-len(head))); err != nil {
		t.Fatalf("%d bytes: %v", update.MaxVersionLen, err)
	}
	if _, err := update.ParseVersion(head + strings.Repeat("a", update.MaxVersionLen+1-len(head))); !errors.Is(err, update.ErrInvalidVersion) {
		t.Fatalf("%d bytes: err = %v, want ErrInvalidVersion", update.MaxVersionLen+1, err)
	}
	if update.MaxVersionLen > protocol.MaxUpdateVersionLen {
		t.Fatalf("MaxVersionLen %d exceeds protocol.MaxUpdateVersionLen %d", update.MaxVersionLen, protocol.MaxUpdateVersionLen)
	}
}

func TestParseVersion(t *testing.T) {
	tests := []struct {
		in    string
		ok    bool
		major uint64
		pre   bool
	}{
		{"v0.1.0", true, 0, false},
		{"v1.2.3", true, 1, false},
		{"v10.20.30", true, 10, false},
		{"v1.2.3-edge.500.g0123456", true, 1, true},
		{"v1.2.3-edge.0.gabcdef0", true, 1, true},
		{"v1.2.3-rc-1.x-y", true, 1, true},
		{"v1.2.3-0", true, 1, true},
		{"v18446744073709551615.0.0", true, 18446744073709551615, false},
		{"1.2.3", false, 0, false},
		{"V1.2.3", false, 0, false},
		{"v1.2", false, 0, false},
		{"v1.2.3.4", false, 0, false},
		{"v1.02.0", false, 0, false},
		{"v01.2.0", false, 0, false},
		{"v1.2.03", false, 0, false},
		{"v1.2.3-01", false, 0, false},
		{"v1.2.3-edge.05.gabcdef0", false, 0, false},
		{"v1.2.3+build", false, 0, false},
		{"v1.2.3-rc.1+build", false, 0, false},
		{"v1.2.3-", false, 0, false},
		{"v1.2.3-a..b", false, 0, false},
		{"v1.2.3-a.", false, 0, false},
		{"v1.2.3-a_b", false, 0, false},
		{"v1.2.3-ä", false, 0, false},
		{"v18446744073709551616.0.0", false, 0, false},
		{"v1.2.3-18446744073709551616", false, 0, false},
		{"v-1.2.3", false, 0, false},
		{"v1.-2.3", false, 0, false},
		{"v1.2.x", false, 0, false},
		{"v 1.2.3", false, 0, false},
		{"", false, 0, false},
		{"dev", false, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			v, err := update.ParseVersion(tt.in)
			if !tt.ok {
				if !errors.Is(err, update.ErrInvalidVersion) {
					t.Fatalf("err = %v, want ErrInvalidVersion", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if v.String() != tt.in || v.Major() != tt.major || v.IsPrerelease() != tt.pre {
				t.Fatalf("got %s major %d pre %v", v, v.Major(), v.IsPrerelease())
			}
		})
	}
}

func TestVersionCompare(t *testing.T) {
	// Each version sorts strictly after the one before it.
	ordered := []string{
		"v0.1.0",
		"v0.1.1-edge.1.gaaaaaaa",
		"v0.1.1",
		"v1.0.0-0",
		"v1.0.0-2",
		"v1.0.0-10",
		"v1.0.0-alpha",
		"v1.0.0-alpha.1",
		"v1.0.0-alpha.beta",
		"v1.0.0-beta",
		"v1.0.0-beta.2",
		"v1.0.0-beta.11",
		"v1.0.0-rc.1",
		"v1.0.0",
		"v1.2.0",
		"v1.2.1-edge.9.gfffffff",
		"v1.2.1-edge.10.g0000000",
		"v1.2.1-edge.500.g0123456",
		"v1.2.1-edge.501.g0000000",
		"v1.2.1",
		"v1.3.0",
		"v1.10.0",
		"v2.0.0",
		"v18446744073709551615.0.0",
	}
	parse := func(s string) update.Version {
		v, err := update.ParseVersion(s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for i := range ordered {
		for j := range ordered {
			want := 0
			switch {
			case i < j:
				want = -1
			case i > j:
				want = 1
			}
			if got := parse(ordered[i]).Compare(parse(ordered[j])); got != want {
				t.Errorf("Compare(%s, %s) = %d, want %d", ordered[i], ordered[j], got, want)
			}
		}
	}
}

func TestVersionParts(t *testing.T) {
	tests := []struct {
		in                  string
		major, minor, patch uint64
		edge                bool
	}{
		{"v0.1.0", 0, 1, 0, false},
		{"v1.2.3", 1, 2, 3, false},
		{"v10.20.30", 10, 20, 30, false},
		{"v1.2.4-edge.500.g0a1b2c3", 1, 2, 4, true},
		{"v1.2.4-edge.0.gabcdef0", 1, 2, 4, true},
		// Pre-releases that are not exactly edge.<height>.g<sha7>.
		{"v1.2.4-edge", 1, 2, 4, false},
		{"v1.2.4-edge.500", 1, 2, 4, false},
		{"v1.2.4-edge.x.g0a1b2c3", 1, 2, 4, false},
		{"v1.2.4-edge.500.g0A1B2C3", 1, 2, 4, false},
		{"v1.2.4-edge.500.g0a1b2c", 1, 2, 4, false},
		{"v1.2.4-edge.500.g0a1b2c3.1", 1, 2, 4, false},
		{"v1.2.4-rc.1", 1, 2, 4, false},
	}
	for _, tt := range tests {
		v, err := update.ParseVersion(tt.in)
		if err != nil {
			t.Fatalf("%s: %v", tt.in, err)
		}
		if v.Major() != tt.major || v.Minor() != tt.minor || v.Patch() != tt.patch {
			t.Errorf("%s: parts %d.%d.%d, want %d.%d.%d", tt.in, v.Major(), v.Minor(), v.Patch(), tt.major, tt.minor, tt.patch)
		}
		if v.IsEdge() != tt.edge {
			t.Errorf("%s: IsEdge = %v, want %v", tt.in, v.IsEdge(), tt.edge)
		}
	}
}
