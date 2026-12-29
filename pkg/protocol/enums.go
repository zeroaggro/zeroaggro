package protocol

import "encoding/json"

// Severity is how urgent an issue is. Adding a value is a breaking change
// (see the package compatibility rule).
type Severity string

// Severity values, in ascending rank.
const (
	SeverityInfo     Severity = "info"
	SeverityWarn     Severity = "warn"
	SeverityCritical Severity = "critical"
)

// Valid reports whether s is one of the defined severities.
func (s Severity) Valid() bool { return s.Rank() > 0 }

// Rank orders severities: info=1 < warn=2 < critical=3. Invalid values rank 0.
func (s Severity) Rank() int {
	switch s {
	case SeverityInfo:
		return 1
	case SeverityWarn:
		return 2
	case SeverityCritical:
		return 3
	}
	return 0
}

// UnmarshalJSON accepts only a defined severity string; unknown or empty
// values are rejected with a *ValidationError.
func (s *Severity) UnmarshalJSON(b []byte) error {
	var v string
	if err := json.Unmarshal(b, &v); err != nil {
		return invalid("severity", "must be a string")
	}
	if !Severity(v).Valid() {
		return invalid("severity", `must be one of "info", "warn", "critical"`)
	}
	*s = Severity(v)
	return nil
}

func (s Severity) validate() error {
	if !s.Valid() {
		return invalid("severity", `must be one of "info", "warn", "critical"`)
	}
	return nil
}

// ActiveEndpoint names the receiver an agent is delivering to (ADR 0002):
// its primary_url (normally the cloud) or its fallback_url (normally the
// home relay). It is an optional heartbeat field; adding a value is a
// breaking change (see the package compatibility rule).
//
// Only batches sent to the agent's fallback endpoint carry it; batches sent
// to the primary never do. It tells the fallback receiver whether it is the
// agent's active receiver:
//
//   - "fallback": the agent has failed over; this batch is its normal
//     delivery and its snapshots arrive here.
//   - "primary": the agent delivers to its primary, which holds its current
//     snapshots (the primary accepted an ingest batch since the agent's last
//     failover); this is a heartbeat-only batch the primary accepted,
//     mirrored here. The receiver no longer gets the agent's snapshots: the
//     relay resolves that agent's standing issues and keeps using the
//     heartbeat for its Dead-Man's-Switch.
//
// A mirror sent before the primary accepted any ingest batch (just after a
// recovery, or while the primary takes heartbeats but rejects ingest) is
// stamped "fallback": liveness only, nothing resolves. Receivers act on
// "primary" only for heartbeat-only batches.
//
// Keeping the field off primary-bound batches matters: a relay can also be
// an agent's primary (a setup without the cloud), and must then never read
// the agent's normal traffic as a mirror.
type ActiveEndpoint string

// ActiveEndpoint values.
const (
	ActiveEndpointPrimary  ActiveEndpoint = "primary"
	ActiveEndpointFallback ActiveEndpoint = "fallback"
)

// Valid reports whether a is one of the defined endpoints. The empty value
// (field omitted) is not Valid but is allowed on the wire; see
// Heartbeat.ActiveEndpoint.
func (a ActiveEndpoint) Valid() bool {
	return a == ActiveEndpointPrimary || a == ActiveEndpointFallback
}

// Status is the lifecycle state of an Issue. Adding a value is a breaking
// change (see the package compatibility rule).
type Status string

// Status values.
const (
	StatusOpen     Status = "open"
	StatusResolved Status = "resolved"
)

// Valid reports whether s is one of the defined statuses.
func (s Status) Valid() bool { return s == StatusOpen || s == StatusResolved }

// UnmarshalJSON accepts only a defined status string; unknown or empty values
// are rejected with a *ValidationError.
func (s *Status) UnmarshalJSON(b []byte) error {
	var v string
	if err := json.Unmarshal(b, &v); err != nil {
		return invalid("status", "must be a string")
	}
	if !Status(v).Valid() {
		return invalid("status", `must be one of "open", "resolved"`)
	}
	*s = Status(v)
	return nil
}
