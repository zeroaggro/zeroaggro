package email

import (
	"errors"
	"fmt"
	"net"
	netmail "net/mail"
	"net/netip"
	"strconv"
	"strings"

	"github.com/zeroaggro/zeroaggro/pkg/mail"
)

// smtpPorts are the ports a per-sink SMTP server may use.
var smtpPorts = map[int]bool{25: true, 465: true, 587: true, 2525: true}

// maxHostBytes bounds an SMTP host name.
const maxHostBytes = 253

// SMTPConfig is a sink's own SMTP server (transport smtp in the cloud, the
// relay's local SMTP relay). TLS is always on.
type SMTPConfig struct {
	// Host is the server's host name or IP address (no port).
	Host string
	// Port is 25, 465, 587 or 2525.
	Port int
	// TLS is mail.TLSStartTLS or mail.TLSImplicit, spelled exactly.
	TLS mail.TLSMode
	// Username and Password authenticate (AUTH PLAIN over TLS); both or
	// neither.
	Username string
	Password string
	// From is the sender, a bare address or "Name <address>".
	From string
}

// Validate checks c. Errors never contain the password.
func (c SMTPConfig) Validate() error {
	if err := validateHost(c.Host); err != nil {
		return err
	}
	if !smtpPorts[c.Port] {
		return errors.New("email: SMTP port must be 25, 465, 587 or 2525")
	}
	if c.TLS != mail.TLSStartTLS && c.TLS != mail.TLSImplicit {
		return fmt.Errorf("email: SMTP tls must be %q or %q", mail.TLSStartTLS, mail.TLSImplicit)
	}
	if (c.Username == "") != (c.Password == "") {
		return errors.New("email: SMTP username and password must be set together")
	}
	if strings.ContainsFunc(c.Username, isControl) || strings.ContainsFunc(c.Password, isControl) {
		return errors.New("email: SMTP username and password must not contain control characters")
	}
	if _, err := mail.ParseAddress(c.From); err != nil {
		return fmt.Errorf("email: SMTP from: %w", err)
	}
	return nil
}

// MailConfig returns the mail.SMTPConfig for c. The caller adds what
// depends on where it runs (DialContext, timeouts, LocalName).
func (c SMTPConfig) MailConfig() mail.SMTPConfig {
	return mail.SMTPConfig{
		Addr:     net.JoinHostPort(c.Host, strconv.Itoa(c.Port)),
		TLS:      c.TLS,
		Username: c.Username,
		Password: c.Password,
		From:     c.From,
	}
}

// validateHost accepts an IP address or a DNS host name (letters, digits,
// hyphens and inner dots; at most 253 bytes).
func validateHost(h string) error {
	if h == "" {
		return errors.New("email: SMTP host is required")
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return nil
	}
	if len(h) > maxHostBytes {
		return fmt.Errorf("email: SMTP host longer than %d bytes", maxHostBytes)
	}
	for label := range strings.SplitSeq(strings.TrimSuffix(h, "."), ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' ||
			strings.ContainsFunc(label, func(r rune) bool {
				return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-'
			}) {
			return errors.New("email: SMTP host must be a host name or an IP address")
		}
	}
	return nil
}

func isControl(r rune) bool { return r < ' ' || r == 0x7f }

// ErrInvalidRecipients marks a recipient list that breaks
// ValidateRecipients. Its errors name the rule and the 1-based position,
// never an address (they reach logs).
var ErrInvalidRecipients = errors.New("email: invalid recipients")

// ValidateRecipients checks a recipient list: 1 to mail.MaxRecipients bare
// addresses (mail.ParseRecipient), each at most mail.MaxAddressBytes, no
// duplicates (case-insensitive). Errors wrap ErrInvalidRecipients.
func ValidateRecipients(to []string) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{ErrInvalidRecipients}, args...)...)
	}
	switch {
	case len(to) == 0:
		return bad("at least one recipient is required")
	case len(to) > mail.MaxRecipients:
		return bad("at most %d recipients, got %d", mail.MaxRecipients, len(to))
	}
	seen := make(map[string]bool, len(to))
	for i, addr := range to {
		if len(addr) > mail.MaxAddressBytes {
			return bad("recipient %d is longer than %d bytes", i+1, mail.MaxAddressBytes)
		}
		if _, err := mail.ParseRecipient(addr); err != nil {
			return bad("recipient %d is not a bare name@host address", i+1)
		}
		key := strings.ToLower(addr)
		if seen[key] {
			return bad("recipient %d is a duplicate", i+1)
		}
		seen[key] = true
	}
	return nil
}

// MessageIDDomain returns the domain of the sender address from, lower
// case, as the Message-ID domain of mail sent as from: IDs under another
// domain look spoofed to some filters. The cloud uses it for a sink's own
// SMTP server and for its own mailer, the relay for its email sinks. A from
// whose domain is not a plain host name (an address literal, say) gives
// fallback.
func MessageIDDomain(from, fallback string) string {
	a, err := netmail.ParseAddress(from)
	if err != nil {
		return fallback
	}
	domain := strings.ToLower(a.Address[strings.LastIndexByte(a.Address, '@')+1:])
	for _, label := range strings.Split(domain, ".") {
		if label == "" || len(label) > 63 || strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
			return fallback
		}
	}
	return domain
}
