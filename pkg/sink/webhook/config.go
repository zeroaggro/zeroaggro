package webhook

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// MaxURLBytes bounds a webhook URL.
const MaxURLBytes = 2048

// SecretPrefix starts every signing secret.
const SecretPrefix = "whsec_"

// secretBytes is the number of random bytes in a secret.
const secretBytes = 32

// Config is one webhook target: where to post and the secret that signs
// every request. The secret is used as the HMAC key byte for byte,
// prefix included (see docs/webhook-schema.md).
type Config struct {
	// URL is the absolute endpoint (https; http only where allowed).
	URL string
	// Secret is SecretPrefix + base64url (no padding) of 32 random bytes,
	// as NewSecret returns.
	Secret string
}

// Validate checks c. The URL must be absolute, at most MaxURLBytes, with a
// host and without userinfo or a fragment; its scheme must be https, or
// http if allowPlainHTTP (nil = never) returns true for its hostname. The
// secret must have the NewSecret format. Errors never quote the URL or the
// secret.
func (c Config) Validate(allowPlainHTTP func(host string) bool) error {
	if _, err := parseURL(c.URL, allowPlainHTTP); err != nil {
		return err
	}
	return ValidateSecret(c.Secret)
}

func parseURL(raw string, allowPlainHTTP func(host string) bool) (*url.URL, error) {
	if raw == "" {
		return nil, errors.New("webhook: URL is required")
	}
	if len(raw) > MaxURLBytes {
		return nil, fmt.Errorf("webhook: URL longer than %d bytes", MaxURLBytes)
	}
	if strings.ContainsFunc(raw, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return nil, errors.New("webhook: URL contains spaces or control characters")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("webhook: URL does not parse")
	}
	switch {
	case u.Opaque != "" || u.Host == "" || u.Hostname() == "":
		return nil, errors.New("webhook: URL must be absolute with a host")
	case u.User != nil:
		return nil, errors.New("webhook: URL must not contain userinfo")
	case u.Fragment != "" || strings.Contains(raw, "#"):
		return nil, errors.New("webhook: URL must not contain a fragment")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if allowPlainHTTP == nil || !allowPlainHTTP(u.Hostname()) {
			return nil, errors.New("webhook: URL must use https")
		}
	default:
		return nil, errors.New("webhook: URL must use https")
	}
	return u, nil
}

// NewSecret returns a fresh signing secret: SecretPrefix + base64url (no
// padding) of 32 random bytes.
func NewSecret() (string, error) {
	b := make([]byte, secretBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("webhook: secret: %w", err)
	}
	return SecretPrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// ValidateSecret checks that s has the NewSecret format. The error never
// quotes s.
func ValidateSecret(s string) error {
	enc, ok := strings.CutPrefix(s, SecretPrefix)
	if !ok {
		return fmt.Errorf("webhook: secret must start with %q", SecretPrefix)
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(enc)
	if err != nil || len(b) != secretBytes {
		return fmt.Errorf("webhook: secret must be %q + base64url of %d bytes", SecretPrefix, secretBytes)
	}
	return nil
}
