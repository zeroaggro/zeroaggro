package protocol

import (
	"encoding/json"
	"time"
)

// Issue is the canonical stored and API model of a standing issue
// (docs/architecture.md §1). Receivers create and update it through the
// reconciler; agents never send it.
type Issue struct {
	// ID is IssueKey.String(): "project:source:stable-key".
	ID string `json:"id"`
	// ProjectID is the owning project.
	ProjectID ProjectID `json:"project_id"`
	// SourceID is the source that reports the issue.
	SourceID SourceID `json:"source_id"`
	// StableKey identifies the issue within its source.
	StableKey StableKey `json:"stable_key"`
	// Severity is the current severity.
	Severity Severity `json:"severity"`
	// Title is a one-line summary.
	Title string `json:"title"`
	// Detail is free text; always present in JSON ("" if none).
	Detail string `json:"detail"`
	// URL is an http(s) link; always present in JSON ("" if none).
	URL string `json:"url"`
	// RouteTags are sorted and unique; always a JSON array, never null.
	RouteTags []string `json:"route_tags"`
	// Status is open or resolved.
	Status Status `json:"status"`
	// FirstSeenAt is when the receiver first saw this occurrence (receiver
	// clock, RFC3339 UTC). A reappearance after resolve starts a new one.
	FirstSeenAt time.Time `json:"first_seen_at"`
	// LastSeenAt is when the receiver last saw the issue in a snapshot.
	LastSeenAt time.Time `json:"last_seen_at"`
	// ResolvedAt is when the issue resolved; JSON null while open.
	ResolvedAt *time.Time `json:"resolved_at"`
}

// Key returns the issue's identity.
func (i Issue) Key() IssueKey {
	return IssueKey{Project: i.ProjectID, Source: i.SourceID, StableKey: i.StableKey}
}

// MarshalJSON encodes the issue with route_tags as [] when empty.
func (i Issue) MarshalJSON() ([]byte, error) {
	type plain Issue // drops methods to avoid recursion
	p := plain(i)
	if p.RouteTags == nil {
		p.RouteTags = []string{}
	}
	return json.Marshal(p)
}

// Validate reports whether i is a consistent issue: ID matches Key, content
// follows the Observation rules, timestamps are set and ordered, and
// ResolvedAt is set exactly when Status is resolved.
func (i Issue) Validate() error {
	if err := i.Key().Validate(); err != nil {
		return err
	}
	if i.ID != i.Key().String() {
		return invalid("id", "must equal project_id:source_id:stable_key")
	}
	if err := validateContent(i.Severity, i.Title, i.Detail, i.URL, i.RouteTags); err != nil {
		return err
	}
	if !i.Status.Valid() {
		return invalid("status", `must be one of "open", "resolved"`)
	}
	if i.FirstSeenAt.IsZero() {
		return invalid("first_seen_at", "must be set")
	}
	if i.LastSeenAt.IsZero() {
		return invalid("last_seen_at", "must be set")
	}
	if i.LastSeenAt.Before(i.FirstSeenAt) {
		return invalid("last_seen_at", "must not be before first_seen_at")
	}
	switch {
	case i.Status == StatusResolved && i.ResolvedAt == nil:
		return invalid("resolved_at", "must be set when status is resolved")
	case i.Status == StatusOpen && i.ResolvedAt != nil:
		return invalid("resolved_at", "must be null while status is open")
	}
	return nil
}
