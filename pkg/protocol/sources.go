package protocol

import (
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// ReservedSourcePrefix starts every receiver-owned SourceID, such as the
// Dead-Man's-Switch source "zeroaggro/dms/<agent_id>". Agents can never claim
// or write a reserved source over ingest; receivers answer such a batch with
// HTTP 403.
const ReservedSourcePrefix = "zeroaggro/"

// MaxAutoSourcesPerAgent is the maximum number of sources bound to one agent
// within its scope (a project in the cloud, the relay instance locally),
// disabled ones included. A batch whose new source IDs would exceed it is
// rejected as a whole with HTTP 403, and nothing is claimed.
const MaxAutoSourcesPerAgent = 256

// DeadMansSwitchSourcePrefix starts the receiver-owned Dead-Man's-Switch
// source of each agent (see DeadMansSwitchSourceID).
const DeadMansSwitchSourcePrefix = ReservedSourcePrefix + "dms/"

// MaxAgentIDLen is the maximum length of an AgentID in bytes, sized so that
// DeadMansSwitchSourceID of every valid agent ID is a valid SourceID.
const MaxAgentIDLen = MaxIDLen - len(DeadMansSwitchSourcePrefix)

// DeadMansSwitchSourceID returns the receiver-owned source that holds the
// Dead-Man's-Switch issue of agentID: "zeroaggro/dms/<agentID>". Relay and
// cloud both use it, so the ID is the same on either receiver.
//
// The result is a valid SourceID whenever AgentID(agentID).Validate()
// succeeds (one non-empty segment of at most MaxAgentIDLen bytes).
// Receivers validate the agent ID itself when they register an agent rather
// than relying on SourceID.Validate of the result.
// An empty agentID is a programmer error and makes DeadMansSwitchSourceID
// panic.
func DeadMansSwitchSourceID(agentID string) SourceID {
	if agentID == "" {
		panic("protocol: DeadMansSwitchSourceID: empty agent ID")
	}
	return SourceID(DeadMansSwitchSourcePrefix + agentID)
}

// VersionSourcePrefix starts the receiver-owned version source of each
// agent (see VersionSourceID). It is exactly as long as
// DeadMansSwitchSourcePrefix, so MaxAgentIDLen fits both.
const VersionSourcePrefix = ReservedSourcePrefix + "ver/"

// VersionSourceID returns the receiver-owned source that holds the version
// issues of agentID (outdated release, outdated host updater, deprecated
// protocol; public/pkg/fleet): "zeroaggro/ver/<agentID>". Relay and cloud
// both use it, so the ID is the same on either receiver.
//
// Like DeadMansSwitchSourceID, the result is a valid SourceID whenever
// AgentID(agentID).Validate() succeeds, and an empty agentID is a
// programmer error that makes it panic.
func VersionSourceID(agentID string) SourceID {
	if agentID == "" {
		panic("protocol: VersionSourceID: empty agent ID")
	}
	return SourceID(VersionSourcePrefix + agentID)
}

// DeadMansSwitchMissedHeartbeats is the Dead-Man's-Switch threshold: an
// agent's DMS issue is open while now - lastSeen >= this many send
// intervals (interval_sec of its last heartbeat). Relay, cloud and the read
// API's node status all use it.
const DeadMansSwitchMissedHeartbeats = 3

// DeadMansSwitchStableKey is the stable key of the one issue in an agent's
// Dead-Man's-Switch source.
const DeadMansSwitchStableKey StableKey = "heartbeat"

// deadMansSwitchTitleSuffix follows the agent name in the DMS title.
var deadMansSwitchTitleSuffix = " missed " + strconv.Itoa(DeadMansSwitchMissedHeartbeats) + " heartbeats"

// DeadMansSwitchObservation returns the observation a receiver reconciles
// into an agent's Dead-Man's-Switch source while the DMS is due (and an
// empty snapshot once the agent is back):
//
//   - StableKey DeadMansSwitchStableKey, Severity critical;
//   - Title "<agentName> missed 3 heartbeats": control characters are
//     removed from agentName, a blank name becomes "Agent", and a long name
//     is cut rune-safely (ending in "…") so the title fits MaxTitleLen;
//   - Detail "Last heartbeat at <lastSeen, RFC3339 UTC>";
//   - no URL, and nil RouteTags (the caller sets the agent's DMS routes).
//
// The content depends only on agentName and lastSeen, never on now, so it
// stays identical for the whole outage and reconciling it again yields no
// Update (no message churn, no re-notify). The result passes Validate.
func DeadMansSwitchObservation(agentName string, lastSeen time.Time) Observation {
	return Observation{
		StableKey: DeadMansSwitchStableKey,
		Severity:  SeverityCritical,
		Title:     TitleWithSuffix(agentName, deadMansSwitchTitleSuffix, "Agent"),
		Detail:    "Last heartbeat at " + lastSeen.UTC().Format(time.RFC3339),
	}
}

// relayUnreachableTitleSuffix follows the relay name in the title of
// RelayUnreachableObservation.
const relayUnreachableTitleSuffix = ": home relay unreachable"

// RelayUnreachableObservation is DeadMansSwitchObservation for a home relay
// that reports to a cloud (issue #150): the same source, stable key,
// severity and guarantees, with a title and detail that say what is down.
// The title is "<relayName>: home relay unreachable" (a blank name becomes
// "Relay"); the detail is the last heartbeat and what is not watched
// meanwhile.
func RelayUnreachableObservation(relayName string, lastSeen time.Time) Observation {
	o := DeadMansSwitchObservation(relayName, lastSeen)
	o.Title = TitleWithSuffix(relayName, relayUnreachableTitleSuffix, "Relay")
	o.Detail += ". The relay, its host or its internet connection is down. Until it is back, its e-mail and Home Assistant collectors do not run and agents have no fallback in the LAN."
	return o
}

// TitleWithSuffix builds an issue title from untrusted text (an agent or
// collector name, a mail subject) and a fixed suffix, so that the result is
// a valid title (non-empty, at most MaxTitleLen runes, no control
// characters):
//
//   - invalid UTF-8 is dropped, and so are control characters and Unicode
//     bidirectional controls (e.g. U+202E), which could make a title render
//     differently from what it says;
//   - surrounding white space is trimmed, and a blank result becomes
//     fallback;
//   - text too long to fit before suffix is cut rune-safely and ends in "…".
//
// suffix and fallback must be valid title text themselves, and suffix must
// leave room for at least two runes. Receivers use it for every title they
// build from such text, so there is one sanitising rule.
func TitleWithSuffix(text, suffix, fallback string) string {
	name := strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(text, "")))
	if name == "" {
		name = fallback
	}
	if limit := MaxTitleLen - utf8.RuneCountInString(suffix); utf8.RuneCountInString(name) > limit {
		runes := []rune(name)
		name = strings.TrimSpace(string(runes[:limit-1])) + "…"
	}
	return name + suffix
}

// IsReservedSourceID reports whether id lies in the receiver-owned namespace
// (ReservedSourcePrefix). The prefix matches case-insensitively, so
// "ZeroAggro/dms/x" cannot pose as a receiver-owned source in a listing.
func IsReservedSourceID(id SourceID) bool {
	return len(id) >= len(ReservedSourcePrefix) &&
		strings.EqualFold(string(id[:len(ReservedSourcePrefix)]), ReservedSourcePrefix)
}
