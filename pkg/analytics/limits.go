package analytics

// SchemaVersion is the wire version this package produces and accepts (the
// "v" field). Any change to the contract bumps it; see the package doc.
const SchemaVersion = 1

// IngestPath is the path of the ingest endpoint on the cloud's ingest
// listener (POST, ADR 0015).
const IngestPath = "/api/v1/analytics/ingest"

// Wire limits, enforced by ParseBatch and Batch.Validate. Lengths are in
// UTF-8 bytes of the decoded string (Go len(s), C#
// Encoding.UTF8.GetByteCount(s)), never in runes or UTF-16 code units.
const (
	// MaxBatchBytes is the maximum size of the raw HTTP request body in
	// bytes (64 KiB), before any JSON decoding. Larger bodies are rejected
	// with CodeTooLarge (HTTP 413).
	MaxBatchBytes = 64 * 1024
	// MaxEventsPerBatch is the maximum number of events in one batch (at
	// least one is required).
	MaxEventsPerBatch = 50
	// MaxElapsedMS is the maximum Event.ElapsedMS: 7 days in milliseconds.
	MaxElapsedMS = 7 * 24 * 60 * 60 * 1000
	// MaxGameVersionLen is the maximum length of Batch.GameVersion in bytes.
	MaxGameVersionLen = 32
	// MaxEventNameLen is the maximum length of Event.Name in bytes.
	MaxEventNameLen = 64
	// MaxPropsPerEvent is the maximum number of props on one event.
	MaxPropsPerEvent = 16
	// MaxPropKeyLen is the maximum length of a prop key in bytes.
	MaxPropKeyLen = 32
	// MaxPropStringLen is the maximum length of a string prop value in UTF-8
	// bytes of the decoded string: 64 ASCII characters, 32 two-byte
	// characters such as "é", 21 three-byte ones such as "日", or 16
	// four-byte ones such as emoji (two UTF-16 code units each). Whether
	// the sender wrote the character raw or as a \uXXXX escape does not
	// matter.
	MaxPropStringLen = 64
)

// Server-side caps (ADR 0015). They are not checked by ParseBatch, because
// they depend on stored state; the ingest handler enforces them.
const (
	// MaxEventsPerSession is the maximum number of events stored per
	// (app, session_id): every accepted, non-duplicate event counts,
	// session.start, session.heartbeat and session.end included. Events
	// beyond it are dropped.
	MaxEventsPerSession = 500
	// MaxDistinctNamesPerApp is the maximum number of distinct event names
	// per analytics app.
	MaxDistinctNamesPerApp = 256
	// MaxDistinctPropKeysPerApp is the maximum number of distinct prop keys
	// per analytics app.
	MaxDistinctPropKeysPerApp = 128
)

// Well-known event names. The dashboard's session and level views are built
// on them; games may send any other name matching the name pattern.
const (
	// EventSessionStart is the first event of a session (elapsed_ms 0).
	EventSessionStart = "session.start"
	// EventSessionHeartbeat is sent periodically while a session runs, so
	// a session that crashes still has a duration (its last elapsed_ms).
	EventSessionHeartbeat = "session.heartbeat"
	// EventSessionEnd is the last event of a session that ended cleanly;
	// it carries PropDurationMS.
	EventSessionEnd = "session.end"
	// EventLevelStart starts one attempt at a level (PropLevel,
	// PropAttempt).
	EventLevelStart = "level.start"
	// EventLevelEnd ends one attempt at a level (PropLevel, PropOutcome,
	// PropDurationMS, PropAttempt).
	EventLevelEnd = "level.end"
)

// Well-known prop keys.
const (
	// PropDurationMS is a number: the duration of the session (on
	// session.end) or of the level attempt (on level.end) in milliseconds.
	PropDurationMS = "duration_ms"
	// PropLevel is a string naming the level, e.g. "1-1".
	PropLevel = "level"
	// PropOutcome is a string: OutcomePass, OutcomeFail or OutcomeAbandon.
	PropOutcome = "outcome"
	// PropAttempt is a number: the 1-based attempt at this level within
	// the session.
	PropAttempt = "attempt"
)

// Values of PropOutcome.
const (
	OutcomePass    = "pass"
	OutcomeFail    = "fail"
	OutcomeAbandon = "abandon"
)

// OSFamily is the coarse operating system family of the client. It is a
// closed enum: any other value is rejected, and adding a value bumps
// SchemaVersion.
type OSFamily string

// OSFamily values.
const (
	OSWindows OSFamily = "windows"
	OSLinux   OSFamily = "linux"
	OSMacOS   OSFamily = "macos"
	OSAndroid OSFamily = "android"
	OSIOS     OSFamily = "ios"
	OSWeb     OSFamily = "web"
	OSOther   OSFamily = "other"
)

// Valid reports whether f is one of the OSFamily values.
func (f OSFamily) Valid() bool {
	switch f {
	case OSWindows, OSLinux, OSMacOS, OSAndroid, OSIOS, OSWeb, OSOther:
		return true
	}
	return false
}

// PublicKeyPrefix starts every public ingest key.
const PublicKeyPrefix = "za_pub_"

// PublicKeyHexLen is the number of lowercase hex digits after
// PublicKeyPrefix (128 random bits).
const PublicKeyHexLen = 32

// ValidatePublicKey reports whether s is a well-formed public ingest key,
// ^za_pub_[0-9a-f]{32}$. It checks the format only, not whether the key
// exists or is enabled. A public key is write-only: it can send events to
// one analytics app and nothing else.
func ValidatePublicKey(s string) bool {
	if len(s) != len(PublicKeyPrefix)+PublicKeyHexLen || s[:len(PublicKeyPrefix)] != PublicKeyPrefix {
		return false
	}
	for i := len(PublicKeyPrefix); i < len(s); i++ {
		if !isLowerHex(s[i]) {
			return false
		}
	}
	return true
}

func isLowerHex(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' }

// ValidEventName reports whether s is a valid event name,
// ^[a-z0-9][a-z0-9._-]{0,63}$ (the rule Batch.Validate applies). Receivers
// use it to check names in queries the same way as on the wire.
func ValidEventName(s string) bool { return validateEventName("", s) == nil }

// ValidPropKey reports whether s is a valid prop key,
// ^[a-z0-9][a-z0-9_.-]{0,31}$.
func ValidPropKey(s string) bool { return validatePropKey("", s) == nil }

// ValidGameVersion reports whether s is a valid game_version: 0..32 bytes
// of printable ASCII without a leading or trailing space ("" is the
// omitted version).
func ValidGameVersion(s string) bool { return validateGameVersion(s) == nil }
