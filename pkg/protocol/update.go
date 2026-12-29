package protocol

import (
	"encoding/json"
	"fmt"
	"time"
)

// UpdateMode is how an agent applies releases from the signed feed (ADR
// 0009). It is a closed enum: adding a value is a breaking change (see the
// package compatibility rule).
type UpdateMode string

// UpdateMode values.
const (
	// UpdateModeAuto installs updates inside the maintenance window.
	UpdateModeAuto UpdateMode = "auto"
	// UpdateModeNotify only reports an available update.
	UpdateModeNotify UpdateMode = "notify"
	// UpdateModeOff neither checks nor installs.
	UpdateModeOff UpdateMode = "off"
)

// Valid reports whether m is one of the defined modes.
func (m UpdateMode) Valid() bool {
	return m == UpdateModeAuto || m == UpdateModeNotify || m == UpdateModeOff
}

// UpdateChannel is the release channel an agent follows. It is a closed
// enum: adding a value is a breaking change (see the package compatibility
// rule). The values match the feed's channels (public/pkg/update).
type UpdateChannel string

// UpdateChannel values.
const (
	UpdateChannelStable UpdateChannel = "stable"
	UpdateChannelEdge   UpdateChannel = "edge"
)

// Valid reports whether c is one of the defined channels. The empty value
// (field omitted) is not Valid but is allowed on the wire; see
// UpdateStatus.Channel.
func (c UpdateChannel) Valid() bool {
	return c == UpdateChannelStable || c == UpdateChannelEdge
}

// UpdateState is where an agent's self-updater stands. Unlike the enums it
// is an OPEN value, a deliberate exception to the compatibility rule: later
// agents may report states this package does not list, without a protocol
// bump. Validation checks only the charset ([a-z0-9_], 1..MaxUpdateCodeLen
// bytes); receivers store and display unknown values verbatim and must not
// reject them or branch on them beyond the states they know.
type UpdateState string

// UpdateState values the agent reports today. The list is not exhaustive
// (see UpdateState).
const (
	UpdateStateOff        UpdateState = "off"
	UpdateStateIdle       UpdateState = "idle"
	UpdateStateUpToDate   UpdateState = "up_to_date"
	UpdateStateAvailable  UpdateState = "available"
	UpdateStateDeferred   UpdateState = "deferred"
	UpdateStateVerifying  UpdateState = "verifying"
	UpdateStateRolledBack UpdateState = "rolled_back"
	UpdateStateBlocked    UpdateState = "blocked"
	UpdateStateError      UpdateState = "error"
)

// UpdateStatus is the agent's self-update status, reported in its heartbeat
// (Heartbeat.Update). Receivers display it; they never act on it.
//
// The host updater (zeroaggro-updater, ADR 0010) reports like an agent, but
// about the Compose service it manages: it sets Component and
// CurrentVersion, and its own version is Heartbeat.AgentVersion.
type UpdateStatus struct {
	// Component is what the status is about when it is not the sending
	// agent itself: the host updater names the service it updates ("cloud"
	// or "relay"). Optional: empty (omitted) means the agent's own
	// self-update. An open code like State: [a-z0-9_], at most
	// MaxUpdateCodeLen bytes.
	Component string `json:"component,omitempty"`
	// CurrentVersion is the version of Component that runs. Optional:
	// omitted when Component is empty (the agent runs
	// Heartbeat.AgentVersion) or the version is unknown. Same format as
	// AvailableVersion.
	CurrentVersion string `json:"current_version,omitempty"`
	// Mode is the configured update mode. Required.
	Mode UpdateMode `json:"mode"`
	// Channel is the followed release channel. Optional: empty (omitted)
	// when the agent does not report it.
	Channel UpdateChannel `json:"channel,omitempty"`
	// State is the updater's state, an open value (see UpdateState).
	// Required.
	State UpdateState `json:"state"`
	// AvailableVersion is the newer release the agent knows of but has not
	// installed (e.g. "v1.4.0"). Optional; at most MaxUpdateVersionLen
	// printable ASCII bytes without spaces.
	AvailableVersion string `json:"available_version,omitempty"`
	// SecurityForced reports that the available release is a security
	// release, which ignores the maintenance window. Optional.
	SecurityForced bool `json:"security_forced,omitempty"`
	// LastCheckAt is when the agent last checked the feed (RFC3339 UTC).
	// Optional: nil (omitted) before the first check. Informational, like
	// every agent timestamp.
	LastCheckAt *time.Time `json:"last_check_at,omitempty"`
	// LastError is a short machine code for the last failure (e.g.
	// "feed_unreachable"), open like State: [a-z0-9_], at most
	// MaxUpdateErrorLen bytes. Optional; never free text, so no secrets or
	// paths reach receivers.
	LastError string `json:"last_error,omitempty"`
	// RolledBackFrom is the version the agent rolled back from after a
	// failed update. Optional; same format as AvailableVersion.
	RolledBackFrom string `json:"rolled_back_from,omitempty"`
}

// DecodeStoredUpdateStatus parses an UpdateStatus a receiver stored as its
// JSON encoding (json.Marshal of a validated status). Empty input, JSON
// null, malformed JSON or a status that fails Validate (a stored value
// written by another release or edited by hand) yield nil: a stored status
// is informational, so reading it never fails the read.
func DecodeStoredUpdateStatus(data []byte) *UpdateStatus {
	if len(data) == 0 {
		return nil
	}
	var u *UpdateStatus
	if err := json.Unmarshal(data, &u); err != nil || u == nil || u.Validate() != nil {
		return nil
	}
	return u
}

// Validate reports whether u satisfies the wire contract.
func (u UpdateStatus) Validate() error {
	if u.Component != "" {
		if err := validateCode("component", u.Component, MaxUpdateCodeLen); err != nil {
			return err
		}
	}
	if err := validateVersionText("current_version", u.CurrentVersion); err != nil {
		return err
	}
	if !u.Mode.Valid() {
		return invalid("mode", `must be one of "auto", "notify", "off"`)
	}
	if u.Channel != "" && !u.Channel.Valid() {
		return invalid("channel", `must be "stable" or "edge" when set`)
	}
	if u.State == "" {
		return invalid("state", "must not be empty")
	}
	if err := validateCode("state", string(u.State), MaxUpdateCodeLen); err != nil {
		return err
	}
	if err := validateVersionText("available_version", u.AvailableVersion); err != nil {
		return err
	}
	if u.LastCheckAt != nil && u.LastCheckAt.IsZero() {
		return invalid("last_check_at", "must be a time when set")
	}
	if u.LastError != "" {
		if err := validateCode("last_error", u.LastError, MaxUpdateErrorLen); err != nil {
			return err
		}
	}
	return validateVersionText("rolled_back_from", u.RolledBackFrom)
}

// validateCode checks an open machine code: 1..max bytes of [a-z0-9_].
func validateCode(field, s string, max int) error {
	if s == "" || len(s) > max {
		return invalid(field, fmt.Sprintf("must be 1..%d bytes", max))
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return invalid(field, "must only contain [a-z0-9_]")
		}
	}
	return nil
}

// validateVersionText checks an optional version string: empty, or at most
// MaxUpdateVersionLen bytes of printable ASCII without spaces. The protocol
// does not parse versions; that is the feed's job (public/pkg/update).
func validateVersionText(field, s string) error {
	if len(s) > MaxUpdateVersionLen {
		return invalid(field, fmt.Sprintf("must be at most %d bytes", MaxUpdateVersionLen))
	}
	for i := 0; i < len(s); i++ {
		if s[i] <= ' ' || s[i] > '~' {
			return invalid(field, "must be printable ASCII without spaces")
		}
	}
	return nil
}
