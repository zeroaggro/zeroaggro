// Package collector is the seam between zeroaggro-relay and its relay-local
// collectors: adapters that check a source only the relay can reach (an IMAP
// mailbox, Home Assistant) and report its issues as protocol observations.
// The credentials of such sources live only in the relay (ADR 0006).
//
// # Contract
//
// An adapter implements Collector; the relay engine runs it (see
// engine.Options.Collectors). The engine owns everything around Collect:
// the schedule, the per-call timeout, backoff, snapshot validation, the
// reconcile under the source's scope lock, persisting State, the
// collector-health issue, source registration and stale-source cleanup.
// An adapter only answers "what is the complete set of issues now?":
//
//   - Collect is called at most once at a time per collector, so an adapter
//     needs no locking of its own for one Spec.
//   - prev is the State the last successful Collect returned (nil on the
//     first run, after the state was dropped, or when no call has
//     succeeded yet). It is read from the relay's database before every
//     call; the engine keeps no copy.
//   - Collect must be deterministic over (prev, what it reads from the
//     source): the engine reconciles first and saves State after, so a crash
//     in between re-runs the same input with the same prev.
//   - Result.Issues is the COMPLETE current set of the collector's source
//     (ADR 0001 snapshots): a key missing from it resolves. nil or empty
//     means all clear. At most protocol.MaxObservationsPerSnapshot entries
//     with unique stable keys, each valid; an invalid set is an adapter bug
//     and is handled as a failure of KindProtocol (nothing is written).
//   - Never return a partial set. If the source cannot be checked
//     completely, return an error: the standing issues stay as they are.
//   - Result.State is opaque to the engine, valid JSON of at most
//     MaxStateBytes, ideally versioned ({"v":1,...}). nil keeps prev.
//   - Errors say why the source could not be checked. Wrap them in *Error
//     with a FailureKind; Classify decides the kind of other errors. The
//     engine logs the error text, so it must never contain secrets
//     (passwords, tokens, message bodies).
//   - Collect must honour ctx: the engine cancels it after Timeout(interval)
//     and on shutdown.
//
// # Shared adapter helpers
//
// Adapters build on the same helpers instead of keeping their own copies:
// TLSConfig and LoadCAFile (verified TLS with an optional pinned CA file),
// Template ({placeholder} issue templates whose placeholder set the adapter
// supplies), SanitizeTitle, SanitizeDetail and SanitizeKey (issue text cut
// to the protocol limits), and Secret (the credential an adapter receives).
package collector

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Collector checks one relay-local source. See the package doc for the
// contract.
type Collector interface {
	// Collect checks the source once at now. prev is the State the last
	// successful Collect returned (nil on the first run). A non-nil error
	// means "could not check": nothing is reconciled and prev is kept.
	Collect(ctx context.Context, now time.Time, prev State) (Result, error)
}

// State is an adapter's opaque memory between calls (e.g. the last seen
// IMAP UID), persisted by the engine. nil means none.
type State = json.RawMessage

// MaxStateBytes bounds a collector's State; a larger State is an adapter
// bug, handled as a KindProtocol failure.
const MaxStateBytes = 1 << 20

// Result is the outcome of a successful Collect.
type Result struct {
	// Issues is the complete current set of issues; nil means all clear.
	Issues []protocol.Observation
	// State is persisted after the reconcile commits; nil keeps prev.
	State State
}

// FailureKind says why a collector could not check its source. It selects
// the backoff (see Backoff) and appears in the health issue.
type FailureKind string

// Failure kinds.
const (
	// KindUnreachable: the source did not answer (DNS, connect, timeout,
	// server unavailable).
	KindUnreachable FailureKind = "unreachable"
	// KindAuth: the source refused the credentials.
	KindAuth FailureKind = "auth"
	// KindTLS: no acceptable TLS session (bad certificate, no STARTTLS).
	KindTLS FailureKind = "tls"
	// KindProtocol: the source answered something the adapter cannot use,
	// or the adapter returned an invalid result.
	KindProtocol FailureKind = "protocol"
)

// Valid reports whether k is one of the defined kinds.
func (k FailureKind) Valid() bool {
	switch k {
	case KindUnreachable, KindAuth, KindTLS, KindProtocol:
		return true
	}
	return false
}

// Error is a classified collector failure. Its text is logged, so Err must
// never carry secrets.
type Error struct {
	Kind FailureKind
	Err  error
}

func (e *Error) Error() string {
	if e.Err == nil {
		return string(e.Kind)
	}
	return string(e.Kind) + ": " + e.Err.Error()
}

func (e *Error) Unwrap() error { return e.Err }

// Errorf returns an *Error of kind with a formatted message.
func Errorf(kind FailureKind, format string, args ...any) *Error {
	return &Error{Kind: kind, Err: fmt.Errorf(format, args...)}
}

// tlsRemoteErrorOp is the net.OpError.Op of a TLS alert from the server.
const tlsRemoteErrorOp = "remote error"

// Secret is a credential an adapter receives from the relay config (a
// password, an access token). config.Secret implements it. The embedded
// fmt interfaces make every implementation decide how it prints, so
// %v, %+v, %#v and %s of a Secret (or of a struct holding one in an
// exported field) never reach the value by reflection; implementations
// must print a redaction. Reveal it only to the client that sends it to
// the source, and never into an error text.
type Secret interface {
	fmt.Stringer
	fmt.GoStringer
	fmt.Formatter
	Reveal() string
	IsZero() bool
}

// Classify returns the FailureKind of err (nil → ""):
//
//   - an *Error anywhere in the chain (with a valid Kind) wins;
//   - context.DeadlineExceeded is KindUnreachable;
//   - TLS failures are KindTLS: certificate errors, a non-TLS answer
//     (tls.RecordHeaderError, e.g. an https client on a plain-HTTP port;
//     net/http's client reports it as http.ErrSchemeMismatch), or a TLS
//     alert the server sent (the *net.OpError with Op "remote error"
//     crypto/tls returns). An alert we send over TCP surfaces as Op
//     "local error" and stays KindUnreachable (the patient backoff);
//     tls.AlertError itself only appears on QUIC connections;
//   - other net.Error values are KindUnreachable;
//   - anything else is KindProtocol: an unclassified error means the adapter
//     did not recognise what happened, which is closest to "the source
//     answered something unexpected", and KindProtocol gets the patient
//     backoff (from the third failure), so a misclassified transient
//     outage is not punished early.
func Classify(err error) FailureKind {
	if err == nil {
		return ""
	}
	var ce *Error
	if errors.As(err, &ce) && ce.Kind.Valid() {
		return ce.Kind
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return KindUnreachable
	}
	var (
		cv *tls.CertificateVerificationError
		ua x509.UnknownAuthorityError
		he x509.HostnameError
		ci x509.CertificateInvalidError
	)
	if errors.As(err, &cv) || errors.As(err, &ua) || errors.As(err, &he) || errors.As(err, &ci) {
		return KindTLS
	}
	var (
		rh tls.RecordHeaderError
		oe *net.OpError
	)
	if errors.As(err, &rh) || errors.Is(err, http.ErrSchemeMismatch) {
		return KindTLS
	}
	// crypto/tls reports an alert from the server as a *net.OpError with
	// Op "remote error" around its unexported alert type; no other package
	// uses that Op.
	if errors.As(err, &oe) && oe.Op == tlsRemoteErrorOp {
		return KindTLS
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return KindUnreachable
	}
	return KindProtocol
}

// Source IDs. Both are receiver-owned (protocol.ReservedSourcePrefix), so
// no agent can write them.
const (
	// SourcePrefix starts the source that holds a collector's issues.
	SourcePrefix = protocol.ReservedSourcePrefix + "collector/"
	// HealthSourcePrefix starts the source that holds a collector's health
	// issue (see HealthObservation).
	HealthSourcePrefix = protocol.ReservedSourcePrefix + "collector-health/"
)

// MaxCollectorIDLen is the longest collector ID: both SourceID(id) and
// HealthSourceID(id) stay within protocol.MaxIDLen.
const MaxCollectorIDLen = protocol.MaxIDLen - len(HealthSourcePrefix)

// SourceID returns the source of collector id's issues.
func SourceID(id string) protocol.SourceID { return protocol.SourceID(SourcePrefix + id) }

// HealthSourceID returns the source of collector id's health issue.
func HealthSourceID(id string) protocol.SourceID {
	return protocol.SourceID(HealthSourcePrefix + id)
}

// ValidateID reports whether id is a valid collector ID: one segment of
// [A-Za-z0-9_.-], not "." or "..", at most MaxCollectorIDLen bytes.
func ValidateID(id string) error {
	if len(id) > MaxCollectorIDLen {
		return fmt.Errorf("collector id %q: must be at most %d bytes", id, MaxCollectorIDLen)
	}
	// AgentIDs have exactly the single-segment rule (and a longer limit).
	if err := protocol.AgentID(id).Validate(); err != nil {
		var ve *protocol.ValidationError
		if errors.As(err, &ve) {
			return fmt.Errorf("collector id %q: %s", id, ve.Reason)
		}
		return fmt.Errorf("collector id %q: %w", id, err)
	}
	return nil
}

// MinInterval is the shortest collector interval Spec.Validate accepts.
const MinInterval = time.Second

// Spec is one configured collector.
type Spec struct {
	// ID names the collector; see ValidateID. It is part of its source IDs,
	// so renaming it starts a new source (the old one's issues resolve).
	ID string
	// Name is shown in the health issue's title; blank means ID.
	Name string
	// Kind is what the relay's cloud heartbeat counts the collector under
	// (Engine.CollectorHealth); "" leaves it out.
	Kind protocol.CollectorKind
	// Interval is the time between checks (at least MinInterval).
	Interval time.Duration
	// RouteTags route the health issue. The adapter sets its own issues'
	// route tags.
	RouteTags []string
	// Collector is the adapter.
	Collector Collector
}

// Validate reports whether s is complete and valid.
func (s Spec) Validate() error {
	if err := ValidateID(s.ID); err != nil {
		return err
	}
	if s.Interval < MinInterval {
		return fmt.Errorf("collector %s: interval %s is below %s", s.ID, s.Interval, MinInterval)
	}
	if err := protocol.ValidateRouteTags(s.RouteTags); err != nil {
		return fmt.Errorf("collector %s: %w", s.ID, err)
	}
	if s.Collector == nil {
		return fmt.Errorf("collector %s: no adapter", s.ID)
	}
	return nil
}

// MaxTimeout caps the time one Collect may take.
const MaxTimeout = 60 * time.Second

// Timeout is the deadline of one Collect at interval: min(MaxTimeout,
// interval/2), so a hanging source never delays the next check.
func Timeout(interval time.Duration) time.Duration {
	return min(MaxTimeout, interval/2)
}

// HealthFailures is how many consecutive failures open the health issue.
const HealthFailures = 3

// MaxBackoff caps the backoff of collectors whose interval is shorter.
const MaxBackoff = time.Hour

// Backoff returns how long after a failure the next check waits, given the
// kind of the latest failure and the consecutive failures so far
// (including it). 0 means no backoff: check again at the next interval.
//
// KindAuth and KindTLS back off from the first failure (repeating them
// only hammers the server or locks the account); the others from the
// HealthFailures-th (a blip should be re-checked at the normal pace). The
// delay doubles from 2×interval per further failure and is capped at
// max(interval, MaxBackoff).
func Backoff(kind FailureKind, failures int, interval time.Duration) time.Duration {
	n := failures
	if kind != KindAuth && kind != KindTLS {
		n = failures - (HealthFailures - 1)
	}
	if n <= 0 || interval <= 0 {
		return 0
	}
	ceil := max(interval, MaxBackoff)
	d := interval
	for range n {
		if d >= ceil/2 {
			return ceil
		}
		d *= 2
	}
	return min(d, ceil)
}

// HealthStableKey is the stable key of a collector's health issue.
const HealthStableKey protocol.StableKey = "health"

const healthTitleSuffix = ": collector cannot check its source"

// HealthObservation returns the issue the engine opens in
// HealthSourceID(spec.ID) after HealthFailures consecutive failures:
//
//   - StableKey HealthStableKey, Severity warn, the spec's route tags;
//   - Title "<name>: collector cannot check its source", built with
//     protocol.TitleWithSuffix (a blank name becomes the ID);
//   - Detail names only the failure kind that opened the issue and the first
//     failure time (RFC3339 UTC), never the error text, which may come from
//     the server.
//
// It depends only on its arguments; the engine passes the kind of the
// failure that opened the issue, so an outage whose failures alternate
// between kinds reconciles without an Update. The result passes Validate
// for a valid spec.
func HealthObservation(spec Spec, kind FailureKind, firstFailure time.Time) protocol.Observation {
	if !kind.Valid() {
		kind = KindProtocol
	}
	var tags []string
	if len(spec.RouteTags) > 0 {
		tags = append([]string(nil), spec.RouteTags...)
	}
	return protocol.Observation{
		StableKey: HealthStableKey,
		Severity:  protocol.SeverityWarn,
		Title:     protocol.TitleWithSuffix(spec.Name, healthTitleSuffix, spec.ID),
		Detail:    "Failure: " + string(kind) + ". Failing since " + firstFailure.UTC().Format(time.RFC3339) + ".",
		RouteTags: tags,
	}
}
