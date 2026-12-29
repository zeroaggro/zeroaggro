package protocol

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ProjectID identifies a project, the tenant every resource belongs to.
// It is 1..MaxIDLen bytes of [A-Za-z0-9_./-] and never contains a colon,
// which keeps IssueKey.String unambiguous. "/" separates segments: no
// segment is empty, "." or "..", so an ID is always a clean URL path (e.g.
// "home-server/folder/backups").
//
// Agents never send a ProjectID: receivers derive it from the ingest token.
type ProjectID string

// Validate reports whether p is a well-formed project ID.
func (p ProjectID) Validate() error { return validateID("project_id", string(p)) }

// SourceID identifies a source (one collector/check) within a project.
// It follows the same rules as ProjectID.
type SourceID string

// Validate reports whether s is a well-formed source ID.
func (s SourceID) Validate() error { return validateID("source_id", string(s)) }

// StableKey identifies one issue within a source across reconcile rounds,
// e.g. "github:HomeWarden#pr-4". It is 1..MaxStableKeyLen bytes of valid
// UTF-8 without control characters. Colons are allowed.
type StableKey string

// Validate reports whether k is a well-formed stable key.
func (k StableKey) Validate() error {
	const field = "stable_key"
	s := string(k)
	switch {
	case s == "":
		return invalid(field, "must not be empty")
	case len(s) > MaxStableKeyLen:
		return invalid(field, fmt.Sprintf("must be at most %d bytes", MaxStableKeyLen))
	case !utf8.ValidString(s):
		return invalid(field, "must be valid UTF-8")
	case hasControl(s):
		return invalid(field, "must not contain control characters")
	}
	return nil
}

// AgentID identifies an agent within its project (cloud) or relay. Receivers
// use it as a single URL path segment (e.g. /nodes/{agent_id}) and inside
// DeadMansSwitchSourceID, so it is exactly one segment: 1..MaxAgentIDLen
// bytes of [A-Za-z0-9_.-], no "/", and not "." or "..".
type AgentID string

// Validate reports whether a is a well-formed agent ID.
func (a AgentID) Validate() error {
	const field = "agent_id"
	s := string(a)
	if err := validateIDChars(field, s, MaxAgentIDLen, false); err != nil {
		return err
	}
	return validateSegments(field, s)
}

func validateID(field, s string) error {
	if err := validateIDChars(field, s, MaxIDLen, true); err != nil {
		return err
	}
	return validateSegments(field, s)
}

// validateIDChars checks length and charset: [A-Za-z0-9_.-], plus "/" when
// slash is true. Everything else (\, %, ?, #, whitespace, control
// characters, colons) misbehaves in URL paths, logs or IssueKey.
func validateIDChars(field, s string, maxLen int, slash bool) error {
	if s == "" {
		return invalid(field, "must not be empty")
	}
	if len(s) > maxLen {
		return invalid(field, fmt.Sprintf("must be at most %d bytes", maxLen))
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '_' || c == '.' || c == '-' || slash && c == '/'
		if !ok {
			if slash {
				return invalid(field, "must only contain [A-Za-z0-9_./-]")
			}
			return invalid(field, "must only contain [A-Za-z0-9_.-]")
		}
	}
	return nil
}

// validateSegments rejects IDs that are not clean URL path segments: a
// leading or trailing "/", an empty segment ("a//b"), or a "." or ".."
// segment. Receivers route by ID (e.g. /sources/{id...}), and HTTP routers
// clean such paths, so "x/../prod" would address "prod".
func validateSegments(field, s string) error {
	for _, seg := range strings.Split(s, "/") {
		switch seg {
		case "":
			return invalid(field, `must not start or end with "/" or contain an empty segment`)
		case ".", "..":
			return invalid(field, `must not contain a "." or ".." segment`)
		}
	}
	return nil
}

func hasControl(s string) bool {
	return strings.ContainsFunc(s, unicode.IsControl)
}

// IssueKey is the identity of an issue: unique per (project, source,
// stable key). The same stable key in another project or source is a
// different issue.
type IssueKey struct {
	Project   ProjectID
	Source    SourceID
	StableKey StableKey
}

// String returns the canonical issue ID "project:source:stable-key"
// (Issue.ID). It is unambiguous because project and source IDs contain no
// colons; the stable key may.
func (k IssueKey) String() string {
	return string(k.Project) + ":" + string(k.Source) + ":" + string(k.StableKey)
}

// Validate reports whether all three parts are well-formed.
func (k IssueKey) Validate() error {
	if err := k.Project.Validate(); err != nil {
		return err
	}
	if err := k.Source.Validate(); err != nil {
		return err
	}
	return k.StableKey.Validate()
}

// ParseIssueKey parses a canonical issue ID produced by IssueKey.String. It
// splits on the first two colons and validates each part.
func ParseIssueKey(s string) (IssueKey, error) {
	parts := strings.SplitN(s, ":", 3)
	if len(parts) != 3 {
		return IssueKey{}, invalid("id", `must have the form "project:source:stable-key"`)
	}
	k := IssueKey{Project: ProjectID(parts[0]), Source: SourceID(parts[1]), StableKey: StableKey(parts[2])}
	if err := k.Validate(); err != nil {
		return IssueKey{}, within("id", err)
	}
	return k, nil
}
