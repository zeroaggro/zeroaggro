package analytics

import (
	"fmt"
	"sort"
)

// Event is one analytics event of a session.
type Event struct {
	// Seq numbers the session's events: at least 1 and strictly increasing
	// within a batch and across the session's batches. Gaps are valid (a
	// client may drop its oldest buffered events). The server drops events
	// whose seq is not above the session's max_seq (the highest seq it has
	// processed, stored or dropped at a cap), so a retried batch is not
	// counted twice.
	Seq int32 `json:"seq"`
	// Name matches ^[a-z0-9][a-z0-9._-]{0,63}$, e.g. EventLevelEnd.
	Name string `json:"name"`
	// ElapsedMS is the time since the session started in milliseconds, in
	// [0, MaxElapsedMS]. It is informational: the server stores events by
	// the time it received them.
	ElapsedMS int64 `json:"elapsed_ms"`
	// Props holds at most MaxPropsPerEvent flat key/value pairs. Keys match
	// ^[a-z0-9][a-z0-9_.-]{0,31}$. nil and empty are the same (omitted).
	Props map[string]PropValue `json:"props,omitempty"`
}

// Batch is the body of one ingest request: up to MaxEventsPerBatch events of
// one session. It carries no user, device or install identity; SessionID
// is random per game launch and never persisted by the client.
type Batch struct {
	// Version is the wire version; must be SchemaVersion.
	Version int `json:"v"`
	// SessionID is a random UUID version 4 in canonical lowercase form,
	// e.g. "550e8400-e29b-41d4-a716-446655440000".
	SessionID string `json:"session_id"`
	// GameVersion is 0..MaxGameVersionLen bytes of printable ASCII
	// (0x20..0x7E) without leading or trailing spaces. Optional: "" and an
	// omitted field are the same.
	GameVersion string `json:"game_version"`
	// OSFamily is the client's coarse OS family.
	OSFamily OSFamily `json:"os_family"`
	// Events holds 1..MaxEventsPerBatch events with strictly increasing Seq.
	Events []Event `json:"events"`
}

// Validate reports whether b satisfies the wire contract. It checks the
// values only; the JSON-level rules (types, unknown fields, duplicate keys,
// size) are ParseBatch's. A non-nil error is a *ValidationError.
func (b Batch) Validate() error {
	if err := b.validate(); err != nil {
		return err
	}
	return nil
}

func (b Batch) validate() *ValidationError {
	if b.Version != SchemaVersion {
		return invalid("v", CodeUnsupportedVersion, "must be 1")
	}
	if !validSessionID(b.SessionID) {
		return invalid("session_id", CodeBadFormat, "must be a lowercase canonical UUID version 4")
	}
	if err := validateGameVersion(b.GameVersion); err != nil {
		return err
	}
	if !b.OSFamily.Valid() {
		return invalid("os_family", CodeBadFormat, "must be one of windows, linux, macos, android, ios, web, other")
	}
	if len(b.Events) < 1 || len(b.Events) > MaxEventsPerBatch {
		return invalid("events", CodeBadCount, fmt.Sprintf("must have 1..%d entries", MaxEventsPerBatch))
	}
	for i, e := range b.Events {
		path := fmt.Sprintf("events[%d]", i)
		if err := e.validate(path); err != nil {
			return err
		}
		if i > 0 && e.Seq <= b.Events[i-1].Seq {
			return invalid(path+".seq", CodeNotIncreasing, "must be greater than the previous event's seq")
		}
	}
	return nil
}

// Validate reports whether e satisfies the wire contract on its own (it
// cannot check seq ordering, which is Batch.Validate's). Field paths in the
// error are relative to the event.
func (e Event) Validate() error {
	if err := e.validate(""); err != nil {
		return err
	}
	return nil
}

func (e Event) validate(path string) *ValidationError {
	if e.Seq < 1 {
		return invalid(join(path, "seq"), CodeOutOfRange, "must be in [1, 2147483647]")
	}
	if err := validateEventName(join(path, "name"), e.Name); err != nil {
		return err
	}
	if e.ElapsedMS < 0 || e.ElapsedMS > MaxElapsedMS {
		return invalid(join(path, "elapsed_ms"), CodeOutOfRange, fmt.Sprintf("must be in [0, %d]", MaxElapsedMS))
	}
	propsPath := join(path, "props")
	if len(e.Props) > MaxPropsPerEvent {
		return invalid(propsPath, CodeBadCount, fmt.Sprintf("must have at most %d entries", MaxPropsPerEvent))
	}
	// Sorted, so the first error reported is the same on every run.
	for _, k := range sortedKeys(e.Props) {
		if err := validatePropKey(propsPath, k); err != nil {
			return err
		}
		if err := e.Props[k].validate(propsPath); err != nil {
			return err
		}
	}
	return nil
}

// validSessionID: ^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$
func validSessionID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		case 14: // version nibble
			if c != '4' {
				return false
			}
		case 19: // RFC 4122 variant
			if c != '8' && c != '9' && c != 'a' && c != 'b' {
				return false
			}
		default:
			if !isLowerHex(c) {
				return false
			}
		}
	}
	return true
}

func validateGameVersion(s string) *ValidationError {
	const field = "game_version"
	if len(s) > MaxGameVersionLen {
		return invalid(field, CodeTooLong, fmt.Sprintf("must be at most %d bytes", MaxGameVersionLen))
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return invalid(field, CodeBadFormat, "must be printable ASCII")
		}
	}
	if s != "" && (s[0] == ' ' || s[len(s)-1] == ' ') {
		return invalid(field, CodeBadFormat, "must not start or end with a space")
	}
	return nil
}

// validateEventName: ^[a-z0-9][a-z0-9._-]{0,63}$
func validateEventName(field, s string) *ValidationError {
	return validateIdent(field, s, MaxEventNameLen)
}

// validatePropKey: ^[a-z0-9][a-z0-9_.-]{0,31}$. Like every prop error it is
// reported on the props object, never on the key.
func validatePropKey(propsPath, k string) *ValidationError {
	if err := validateIdent(propsPath, k, MaxPropKeyLen); err != nil {
		err.Reason = "keys " + err.Reason
		return err
	}
	return nil
}

// validateIdent checks ^[a-z0-9][a-z0-9._-]{0,max-1}$, the shape shared by
// event names and prop keys.
func validateIdent(field, s string, max int) *ValidationError {
	if len(s) > max {
		return invalid(field, CodeTooLong, fmt.Sprintf("must be at most %d bytes", max))
	}
	if s == "" || !isIdentStart(s[0]) {
		return invalid(field, CodeBadFormat, "must start with [a-z0-9]")
	}
	for i := 1; i < len(s); i++ {
		if c := s[i]; !isIdentStart(c) && c != '.' && c != '_' && c != '-' {
			return invalid(field, CodeBadFormat, "must only contain [a-z0-9._-]")
		}
	}
	return nil
}

func isIdentStart(c byte) bool { return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' }

func sortedKeys(m map[string]PropValue) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys) // byte order, as in the canonical encoding
	return keys
}
