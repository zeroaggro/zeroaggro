package email_test

import (
	"testing"

	"github.com/zeroaggro/zeroaggro/pkg/sink/email"
)

// A sink's own SMTP server mails under the domain of its From address;
// a From the domain of which is no plain host name falls back.
func TestMessageIDDomain(t *testing.T) {
	const fallback = "zeroaggro.example"
	for from, want := range map[string]string{
		"alerts@example.com":                  "example.com",
		"ZeroAggro <alerts@Mail.Example.COM>": "mail.example.com",
		`"a@b" <alerts@example.org>`:          "example.org",
		"alerts@[192.0.2.1]":                  fallback,
		"alerts@example..com":                 fallback,
		"alerts@exa_mple.com":                 fallback,
		"not an address":                      fallback,
		"":                                    fallback,
	} {
		if got := email.MessageIDDomain(from, fallback); got != want {
			t.Errorf("MessageIDDomain(%q) = %q, want %q", from, got, want)
		}
	}
}
