package protocol_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

func TestValidateRouteTags(t *testing.T) {
	tooMany := make([]string, protocol.MaxRouteTags+1)
	for i := range tooMany {
		tooMany[i] = string(rune('a' + i))
	}
	for _, ok := range [][]string{
		nil,
		{},
		{"ops"},
		{"a-b_c9", "x"},
		{strings.Repeat("a", protocol.MaxRouteTagLen)},
		tooMany[:protocol.MaxRouteTags],
	} {
		if err := protocol.ValidateRouteTags(ok); err != nil {
			t.Errorf("ValidateRouteTags(%q) = %v, want nil", ok, err)
		}
	}
	for _, tc := range []struct {
		tags  []string
		field string
	}{
		{tooMany, "route_tags"},
		{[]string{""}, "route_tags[0]"},
		{[]string{"ok", "Ops"}, "route_tags[1]"},
		{[]string{"a b"}, "route_tags[0]"},
		{[]string{"a/b"}, "route_tags[0]"},
		{[]string{strings.Repeat("a", protocol.MaxRouteTagLen+1)}, "route_tags[0]"},
		{[]string{"ops", "x", "ops"}, "route_tags[2]"},
	} {
		err := protocol.ValidateRouteTags(tc.tags)
		if !errors.Is(err, protocol.ErrInvalid) {
			t.Errorf("ValidateRouteTags(%q) = %v, want ErrInvalid", tc.tags, err)
			continue
		}
		var ve *protocol.ValidationError
		if !errors.As(err, &ve) || ve.Field != tc.field {
			t.Errorf("ValidateRouteTags(%q) field = %v, want %q", tc.tags, err, tc.field)
		}
	}
}

// Observation.Validate applies exactly ValidateRouteTags to its route tags.
func TestObservationUsesValidateRouteTags(t *testing.T) {
	for _, tags := range [][]string{{"ops"}, {"Ops"}, {"a", "a"}} {
		o := protocol.Observation{StableKey: "k", Severity: protocol.SeverityWarn, Title: "t", RouteTags: tags}
		want := protocol.ValidateRouteTags(tags)
		got := o.Validate()
		if (got == nil) != (want == nil) || (got != nil && got.Error() != want.Error()) {
			t.Errorf("tags %q: Observation.Validate = %v, ValidateRouteTags = %v", tags, got, want)
		}
	}
}
