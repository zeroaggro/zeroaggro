package winsvc

import (
	"strings"
	"testing"
)

func TestExitStatus(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stopping bool
		code     int
		specific bool
		want     uint32
	}{
		{"clean stop", true, 0, false, 0},
		{"a stop wins over a restart request", true, 42, false, 0},
		{"a stop wins over an error", true, 1, false, 0},
		{"ended by itself", false, 0, false, 0},
		{"restart request", false, 42, true, 42},
		{"setup error", false, 1, true, 1},
		{"bad flags", false, 2, true, 2},
	} {
		if specific, code := exitStatus(tc.stopping, tc.code); specific != tc.specific || code != tc.want {
			t.Errorf("%s: exitStatus = (%v, %d), want (%v, %d)", tc.name, specific, code, tc.specific, tc.want)
		}
	}
}

func TestCheckName(t *testing.T) {
	for _, ok := range []string{"zeroaggro-relay", "Relay_2.test", "7", strings.Repeat("a", 80)} {
		if err := CheckName(ok); err != nil {
			t.Errorf("CheckName(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "-relay", `a\b`, "a/b", "a b", "a\"b", "relay\x00", "rélay", strings.Repeat("a", 81)} {
		if CheckName(bad) == nil {
			t.Errorf("CheckName(%q) passed", bad)
		}
	}
}
