package protocol

import (
	"encoding/json"
	"fmt"
)

// CollectorKind names what a relay's collector reads. Like UpdateState it
// is an OPEN code: a later relay may send a kind this package does not list,
// without a protocol bump. Validation checks only the charset ([a-z0-9_],
// 1..MaxCollectorKindLen bytes), and receivers show an unknown kind
// verbatim.
type CollectorKind string

// CollectorKind values the relay sends today. The list is not exhaustive
// (see CollectorKind).
const (
	CollectorKindIMAP          CollectorKind = "imap"
	CollectorKindHomeAssistant CollectorKind = "homeassistant"
)

// CollectorHealth counts a relay's collectors of one kind by the result of
// their last polls (Heartbeat.Collectors). It is counts and a fixed code
// only, by design: a collector's ID, name, host, account and error text stay
// on the relay, which alone holds the credentials of its collectors.
type CollectorHealth struct {
	// Kind is what the collectors read. Unique within a heartbeat.
	Kind CollectorKind `json:"kind"`
	// Total is how many collectors of the kind are configured, in
	// [1, MaxCollectorCount].
	Total int `json:"total"`
	// OK is how many of them succeeded on their last poll.
	OK int `json:"ok"`
	// Failing is how many failed so often in a row that the relay reports
	// them as unreachable. OK + Failing is at most Total; the rest was not
	// polled yet or failed only just now.
	Failing int `json:"failing"`
}

// Validate reports whether c satisfies the wire contract.
func (c CollectorHealth) Validate() error {
	if err := validateCode("kind", string(c.Kind), MaxCollectorKindLen); err != nil {
		return err
	}
	if c.Total < 1 || c.Total > MaxCollectorCount {
		return invalid("total", fmt.Sprintf("must be in [1, %d]", MaxCollectorCount))
	}
	if c.OK < 0 || c.OK > c.Total {
		return invalid("ok", "must be in [0, total]")
	}
	if c.Failing < 0 || c.Failing > c.Total-c.OK {
		return invalid("failing", "must be in [0, total - ok]")
	}
	return nil
}

// validateCollectors checks Heartbeat.Collectors.
func validateCollectors(cs []CollectorHealth) error {
	if len(cs) > MaxCollectorKinds {
		return invalid("collectors", fmt.Sprintf("must have at most %d entries", MaxCollectorKinds))
	}
	seen := make(map[CollectorKind]bool, len(cs))
	for i, c := range cs {
		if err := c.Validate(); err != nil {
			return within(fmt.Sprintf("collectors[%d]", i), err)
		}
		if seen[c.Kind] {
			return invalid(fmt.Sprintf("collectors[%d].kind", i), "must be unique")
		}
		seen[c.Kind] = true
	}
	return nil
}

// DecodeStoredCollectors parses a Heartbeat.Collectors a receiver stored as
// its JSON encoding. Like DecodeStoredUpdateStatus it never fails: empty or
// unreadable input yields nil.
func DecodeStoredCollectors(data []byte) []CollectorHealth {
	if len(data) == 0 {
		return nil
	}
	var cs []CollectorHealth
	if err := json.Unmarshal(data, &cs); err != nil || validateCollectors(cs) != nil {
		return nil
	}
	return cs
}
