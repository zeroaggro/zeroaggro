package email

import (
	"fmt"
	"strings"
	"testing"

	"github.com/zeroaggro/zeroaggro/pkg/mail"
)

func TestSMTPConfigValidate(t *testing.T) {
	ok := SMTPConfig{Host: "smtp.example.com", Port: 587, TLS: mail.TLSStartTLS, Username: "u", Password: "pw-secret", From: "ZeroAggro <alerts@example.com>"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*SMTPConfig){
		"tls 465":        func(c *SMTPConfig) { c.Port, c.TLS = 465, mail.TLSImplicit },
		"port 25":        func(c *SMTPConfig) { c.Port = 25 },
		"port 2525":      func(c *SMTPConfig) { c.Port = 2525 },
		"ip host":        func(c *SMTPConfig) { c.Host = "192.0.2.10" },
		"ipv6 host":      func(c *SMTPConfig) { c.Host = "2001:db8::25" },
		"trailing dot":   func(c *SMTPConfig) { c.Host = "smtp.example.com." },
		"no auth":        func(c *SMTPConfig) { c.Username, c.Password = "", "" },
		"bare from":      func(c *SMTPConfig) { c.From = "alerts@example.com" },
		"single label":   func(c *SMTPConfig) { c.Host = "mailrelay" },
		"hyphenated":     func(c *SMTPConfig) { c.Host = "smtp-1.mail.example.com" },
		"utf-8 password": func(c *SMTPConfig) { c.Password = "pässwort" },
	} {
		c := ok
		mutate(&c)
		if err := c.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, mutate := range map[string]func(*SMTPConfig){
		"no host":       func(c *SMTPConfig) { c.Host = "" },
		"host:port":     func(c *SMTPConfig) { c.Host = "smtp.example.com:587" },
		"host space":    func(c *SMTPConfig) { c.Host = "smtp example.com" },
		"host slash":    func(c *SMTPConfig) { c.Host = "smtp.example.com/x" },
		"leading -":     func(c *SMTPConfig) { c.Host = "-smtp.example.com" },
		"empty label":   func(c *SMTPConfig) { c.Host = "smtp..example.com" },
		"long host":     func(c *SMTPConfig) { c.Host = strings.Repeat("a.", 130) + "com" },
		"port 0":        func(c *SMTPConfig) { c.Port = 0 },
		"port 22":       func(c *SMTPConfig) { c.Port = 22 },
		"port 8025":     func(c *SMTPConfig) { c.Port = 8025 },
		"tls empty":     func(c *SMTPConfig) { c.TLS = "" },
		"tls none":      func(c *SMTPConfig) { c.TLS = "none" },
		"tls upper":     func(c *SMTPConfig) { c.TLS = "TLS" },
		"user only":     func(c *SMTPConfig) { c.Password = "" },
		"password only": func(c *SMTPConfig) { c.Username = "" },
		"ctl password":  func(c *SMTPConfig) { c.Password = "pw-secret\r\n" },
		"no from":       func(c *SMTPConfig) { c.From = "" },
		"bad from":      func(c *SMTPConfig) { c.From = "not an address" },
		"from list":     func(c *SMTPConfig) { c.From = "a@example.com, b@example.com" },
		"from inject":   func(c *SMTPConfig) { c.From = "a@example.com\r\nBcc: b@example.com" },
	} {
		c := ok
		mutate(&c)
		err := c.Validate()
		if err == nil {
			t.Errorf("%s accepted", name)
			continue
		}
		if strings.Contains(err.Error(), "pw-secret") {
			t.Errorf("%s: error contains the password: %v", name, err)
		}
	}
}

func TestSMTPConfigMailConfig(t *testing.T) {
	c := SMTPConfig{Host: "2001:db8::25", Port: 465, TLS: mail.TLSImplicit, Username: "u", Password: "p", From: "a@example.com"}
	mc := c.MailConfig()
	if mc.Addr != "[2001:db8::25]:465" || mc.TLS != mail.TLSImplicit || mc.Username != "u" || mc.Password != "p" || mc.From != "a@example.com" {
		t.Fatalf("%+v", mc)
	}
	if _, err := mail.NewSMTP(mc); err != nil {
		t.Fatal(err)
	}
}

func TestValidateRecipients(t *testing.T) {
	ten := make([]string, mail.MaxRecipients)
	for i := range ten {
		ten[i] = fmt.Sprintf("u%d@example.com", i)
	}
	for _, tc := range []struct {
		name string
		to   []string
		ok   bool
	}{
		{"one", []string{"a@example.com"}, true},
		{"ten", ten, true},
		{"none", nil, false},
		{"eleven", append(append([]string(nil), ten...), "x@example.com"), false},
		{"duplicate case-insensitive", []string{"a@example.com", "A@Example.com"}, false},
		{"display name", []string{"Ann <a@example.com>"}, false},
		{"list", []string{"a@example.com, b@example.com"}, false},
		{"ip literal", []string{"a@[192.0.2.1]"}, false},
		{"crlf", []string{"a@example.com\r\nBcc: b@example.com"}, false},
		{"empty", []string{""}, false},
		{"too long", []string{strings.Repeat("a", 64) + "@" + strings.Repeat("b", 200) + ".com"}, false},
	} {
		if err := ValidateRecipients(tc.to); (err == nil) != tc.ok {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}
