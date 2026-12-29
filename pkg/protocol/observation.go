package protocol

import (
	"fmt"
	"time"
)

// Observation is one issue as an agent currently sees it. It carries only
// content: identity comes from the enclosing Snapshot (source) and the
// ingest token (project); status and timestamps are owned by the receiver.
type Observation struct {
	// StableKey identifies the issue within its source across rounds.
	StableKey StableKey `json:"stable_key"`
	// Severity is required.
	Severity Severity `json:"severity"`
	// Title is a one-line summary, non-empty, at most MaxTitleLen runes.
	Title string `json:"title"`
	// Detail is optional free text, at most MaxDetailLen runes.
	Detail string `json:"detail,omitempty"`
	// URL is optional; when set it is an absolute http(s) URL.
	URL string `json:"url,omitempty"`
	// RouteTags select which sinks receive the issue. Optional; order and
	// duplicates are not significant to the reconciler, but the wire rejects
	// duplicates.
	RouteTags []string `json:"route_tags,omitempty"`
}

// Validate reports whether o satisfies the wire contract.
func (o Observation) Validate() error {
	if err := o.StableKey.Validate(); err != nil {
		return err
	}
	return validateContent(o.Severity, o.Title, o.Detail, o.URL, o.RouteTags)
}

// Snapshot is the COMPLETE current set of issues for one source.
//
// The receiver reconciles it against its stored open issues for that source:
// keys missing from Issues resolve. An empty array ("issues": []) means
// "all clear" and resolves every open issue of the source. Issues must
// therefore always be an array: JSON null or a missing field is rejected
// (and in Go a nil slice is rejected; use an empty slice).
//
// If a collector fails, the agent must not send an empty snapshot. It either
// omits the snapshot for that source (the standing set stays unchanged) or
// reports a collector-failure observation in it.
type Snapshot struct {
	// SourceID is the source this snapshot covers.
	SourceID SourceID `json:"source_id"`
	// ObservedAt is when the agent collected the snapshot (RFC3339 UTC). It
	// is informational: agent clocks may be skewed, so receivers stamp issue
	// timestamps with their own clock.
	ObservedAt time.Time `json:"observed_at"`
	// Issues is the complete current set, at most MaxObservationsPerSnapshot,
	// with unique stable keys.
	Issues []Observation `json:"issues"`
}

// Validate reports whether s satisfies the wire contract.
func (s Snapshot) Validate() error {
	if err := s.SourceID.Validate(); err != nil {
		return err
	}
	if s.ObservedAt.IsZero() {
		return invalid("observed_at", "must be set")
	}
	if s.Issues == nil {
		return invalid("issues", "must be an array (use [] for all clear)")
	}
	if len(s.Issues) > MaxObservationsPerSnapshot {
		return invalid("issues", fmt.Sprintf("must have at most %d entries", MaxObservationsPerSnapshot))
	}
	seen := make(map[StableKey]struct{}, len(s.Issues))
	for i, o := range s.Issues {
		path := fmt.Sprintf("issues[%d]", i)
		if err := o.Validate(); err != nil {
			return within(path, err)
		}
		if _, dup := seen[o.StableKey]; dup {
			return invalid(path+".stable_key", fmt.Sprintf("duplicate stable_key %q", o.StableKey))
		}
		seen[o.StableKey] = struct{}{}
	}
	return nil
}
