package api_test

import (
	"testing"

	"github.com/zeroaggro/zeroaggro/pkg/api"
)

func TestBearerToken(t *testing.T) {
	for _, c := range []struct {
		in, token string
		ok        bool
	}{
		{"Bearer abc", "abc", true},
		{"bearer abc", "abc", true},
		{"BEARER  abc ", "abc", true},
		{"Bearer", "", false},
		{"Bearer ", "", false},
		{"Basic abc", "", false},
		{"", "", false},
		{"Bearerabc", "", false},
	} {
		if token, ok := api.BearerToken(c.in); token != c.token || ok != c.ok {
			t.Errorf("BearerToken(%q) = %q, %v; want %q, %v", c.in, token, ok, c.token, c.ok)
		}
	}
}
