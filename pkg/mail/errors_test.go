package mail

import (
	"context"
	"errors"
	"fmt"
	"net/textproto"
	"strings"
	"testing"
)

func TestPermanent(t *testing.T) {
	for err, want := range map[error]bool{
		ErrInvalid:                           true,
		errNoStartTLS:                        true,
		&textproto.Error{Code: 535}:          true,
		&textproto.Error{Code: 421}:          false,
		errors.New("dial tcp: refused"):      false,
		context.DeadlineExceeded:             false,
		&textproto.Error{Code: 554, Msg: ""}: true,
	} {
		if got := Permanent(err); got != want {
			t.Errorf("Permanent(%v) = %v, want %v", err, got, want)
		}
	}
}

// LogAttrs names the step and the reply code, never the error text.
func TestLogAttrs(t *testing.T) {
	quoted := &textproto.Error{Code: 550, Msg: "5.1.1 <bob@example.com> unknown"}
	for _, tc := range []struct {
		err       error
		step      string
		code      int
		permanent bool
	}{
		{&StepError{Step: "RCPT TO", Err: quoted}, "RCPT TO", 550, true},
		{fmt.Errorf("mail: send: %w (%w)", context.DeadlineExceeded, &StepError{Step: "DATA", Err: errors.New("i/o timeout bob@example.com")}), "DATA", 0, false},
		{&StepError{Step: "AUTH", Err: &textproto.Error{Code: 454, Msg: "later"}}, "AUTH", 454, false},
		{fmt.Errorf("%w: bad recipient bob@example.com", ErrInvalid), "invalid message", 0, true},
		{errNoStartTLS, "STARTTLS offered", 0, true},
		{errors.New("bob@example.com"), "other", 0, false},
	} {
		attrs := LogAttrs(tc.err)
		got := map[string]any{}
		for i := 0; i < len(attrs); i += 2 {
			got[attrs[i].(string)] = attrs[i+1]
			if s, ok := attrs[i+1].(string); ok && strings.Contains(s, "bob@") {
				t.Errorf("LogAttrs(%v) leaks %q", tc.err, s)
			}
		}
		if got["step"] != tc.step || got["code"] != tc.code || got["permanent"] != tc.permanent {
			t.Errorf("LogAttrs(%v) = %v; want step %q code %d permanent %v", tc.err, got, tc.step, tc.code, tc.permanent)
		}
	}
}
