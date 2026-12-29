package protocol

import (
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"
)

// validateContent checks the user-visible issue fields shared by Observation
// and Issue.
func validateContent(sev Severity, title, detail, link string, tags []string) error {
	if err := sev.validate(); err != nil {
		return err
	}
	if err := validateTitle(title); err != nil {
		return err
	}
	if err := validateDetail(detail); err != nil {
		return err
	}
	if err := validateURL(link); err != nil {
		return err
	}
	return ValidateRouteTags(tags)
}

func validateTitle(s string) error {
	const field = "title"
	switch {
	case strings.TrimSpace(s) == "":
		return invalid(field, "must not be empty")
	case !utf8.ValidString(s):
		return invalid(field, "must be valid UTF-8")
	case utf8.RuneCountInString(s) > MaxTitleLen:
		return invalid(field, fmt.Sprintf("must be at most %d characters", MaxTitleLen))
	case hasControl(s):
		return invalid(field, "must not contain control characters")
	}
	return nil
}

func validateDetail(s string) error {
	const field = "detail"
	switch {
	case !utf8.ValidString(s):
		return invalid(field, "must be valid UTF-8")
	case utf8.RuneCountInString(s) > MaxDetailLen:
		return invalid(field, fmt.Sprintf("must be at most %d characters", MaxDetailLen))
	}
	return nil
}

// validateURL accepts "" or an absolute http(s) URL with a host. Other
// schemes (javascript:, data:, ...) are rejected because the URL is rendered
// as a link in the SPA and in chat sinks.
func validateURL(s string) error {
	const field = "url"
	if s == "" {
		return nil
	}
	if len(s) > MaxURLLen {
		return invalid(field, fmt.Sprintf("must be at most %d bytes", MaxURLLen))
	}
	if hasControl(s) || strings.ContainsAny(s, " \t") {
		return invalid(field, "must not contain whitespace or control characters")
	}
	u, err := url.Parse(s)
	if err != nil {
		return invalid(field, "must be a valid URL")
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return invalid(field, "must use the http or https scheme")
	}
	if u.Host == "" {
		return invalid(field, "must have a host")
	}
	return nil
}

// ValidateRouteTags checks route tags as Observation.Validate does: at most
// MaxRouteTags entries, each non-empty, at most MaxRouteTagLen bytes of
// [a-z0-9_-], and no duplicates. A violation is a *ValidationError (matching
// ErrInvalid) whose Field is "route_tags" or "route_tags[i]". Receivers use
// it for route tags they accept elsewhere, e.g. on a sink.
func ValidateRouteTags(tags []string) error {
	const field = "route_tags"
	if len(tags) > MaxRouteTags {
		return invalid(field, fmt.Sprintf("must have at most %d entries", MaxRouteTags))
	}
	for i, t := range tags {
		path := fmt.Sprintf("%s[%d]", field, i)
		if t == "" {
			return invalid(path, "must not be empty")
		}
		if len(t) > MaxRouteTagLen {
			return invalid(path, fmt.Sprintf("must be at most %d bytes", MaxRouteTagLen))
		}
		for j := 0; j < len(t); j++ {
			c := t[j]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
				return invalid(path, "must only contain [a-z0-9_-]")
			}
		}
		for _, prev := range tags[:i] {
			if prev == t {
				return invalid(path, fmt.Sprintf("duplicate route tag %q", t))
			}
		}
	}
	return nil
}
