package push

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// MaxURLBytes bounds a server URL.
const MaxURLBytes = 2048

// ParseServerURL checks a service's base URL and returns it without a
// trailing slash, ready for appending paths ("/message"). It must be
// absolute, at most MaxURLBytes, with a host, and without userinfo, a
// query, a fragment or a "." or ".." path segment (also percent-encoded);
// a path prefix ("/ntfy") is allowed. Its scheme must
// be https, or http if allowPlainHTTP (nil = never) returns true for its
// hostname. Errors never quote the URL.
func ParseServerURL(raw string, allowPlainHTTP func(host string) bool) (string, error) {
	if raw == "" {
		return "", errors.New("is required")
	}
	if len(raw) > MaxURLBytes {
		return "", fmt.Errorf("is longer than %d bytes", MaxURLBytes)
	}
	if strings.ContainsFunc(raw, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return "", errors.New("contains spaces or control characters")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("does not parse")
	}
	switch {
	case u.Opaque != "" || u.Host == "" || u.Hostname() == "":
		return "", errors.New("must be absolute with a host")
	case u.User != nil:
		return "", errors.New("must not contain userinfo")
	case u.RawQuery != "" || u.ForceQuery:
		return "", errors.New("must not contain a query")
	case u.Fragment != "" || strings.Contains(raw, "#"):
		return "", errors.New("must not contain a fragment")
	case hasDotSegment(u.Path):
		return "", errors.New("must not contain . or .. path segments")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if allowPlainHTTP == nil || !allowPlainHTTP(u.Hostname()) {
			return "", errors.New("must use https")
		}
	default:
		return "", errors.New("must use https")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// hasDotSegment reports a "." or ".." segment in the decoded path, so
// percent-encoded forms ("%2e%2e", and "%2f" slashes) count too.
func hasDotSegment(path string) bool {
	for _, seg := range strings.Split(path, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}
