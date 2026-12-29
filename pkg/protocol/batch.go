package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"time"
)

// Version is the wire protocol version this package produces.
const Version = 1

// MinSupportedVersion is the oldest wire protocol version this package
// accepts. During a migration receivers accept Version and Version-1.
const MinSupportedVersion = 1

// Heartbeat describes the sending agent. Every Batch carries one, so every
// batch counts as a heartbeat.
type Heartbeat struct {
	// AgentVersion is the agent's build version. Required.
	AgentVersion string `json:"agent_version"`
	// Hostname is the agent host's name. Required.
	Hostname string `json:"hostname"`
	// OS is the agent's operating system (Go GOOS, e.g. "linux"). Optional.
	OS string `json:"os"`
	// Arch is the agent's CPU architecture (Go GOARCH, e.g. "amd64"). Optional.
	Arch string `json:"arch"`
	// IntervalSec is the agent's send interval in seconds, in
	// [1, MaxIntervalSec], so receivers can size the Dead-Man's-Switch grace.
	IntervalSec int `json:"interval_sec"`
	// ActiveEndpoint is set only on batches sent to the agent's fallback
	// endpoint and names the receiver the agent is delivering to:
	// ActiveEndpointFallback (failed over, or a mirrored heartbeat before the
	// primary holds the agent's snapshots) or ActiveEndpointPrimary (a
	// mirrored heartbeat once it does). Optional: empty (omitted) on batches to the
	// primary and from agents that predate the field; receivers then
	// behave as before. See ActiveEndpoint.
	ActiveEndpoint ActiveEndpoint `json:"active_endpoint,omitempty"`
	// FailoverReason says why the agent delivers to its fallback. Optional:
	// set only together with ActiveEndpoint ActiveEndpointFallback on a
	// batch the agent sends there because it failed over, and only for a
	// reason other than an unavailable primary (today
	// FailoverReasonUpgradeRequired). Empty (omitted) for an ordinary
	// failover, on mirrored heartbeats and from agents that predate the
	// field. An open code; see FailoverReason.
	FailoverReason FailoverReason `json:"failover_reason,omitempty"`
	// RecoveryProbeSec is the agent's failover recovery probe interval in
	// whole seconds (rounded up), in [1, MaxIntervalSec]: after a failover
	// the agent returns to its primary at most this long after the primary
	// is back. Receivers size their Dead-Man's-Switch startup grace with it
	// (api.DMSStartupGrace). Optional: 0 (omitted) from agents without a
	// fallback endpoint and from agents that predate the field.
	RecoveryProbeSec int `json:"recovery_probe_sec,omitempty"`
	// Update is the agent's self-update status. Optional: nil (omitted)
	// from agents that predate the field; receivers then show nothing.
	Update *UpdateStatus `json:"update,omitempty"`
	// Collectors counts the sender's collectors by kind and result, at most
	// MaxCollectorKinds entries with unique kinds. Optional: only a relay
	// that reports to a cloud sends it (issue #150), and only if it has
	// collectors; nil (omitted) from agents. For display only.
	Collectors []CollectorHealth `json:"collectors,omitempty"`
}

// FailoverReason is why an agent failed over to its fallback (ADR 0002
// §8). Like UpdateState it is an OPEN value, a deliberate exception to the
// compatibility rule: a later agent may send a reason this package does not
// list, without a protocol bump. Validation checks only the charset
// ([a-z0-9_], 1..MaxUpdateCodeLen bytes); receivers must accept unknown
// reasons and treat them like an ordinary failover (primary unavailable).
// It is a hint, so rejecting a batch over it would drop the data of an
// agent that just failed over.
type FailoverReason string

// FailoverReason values the agent sends today. The list is not exhaustive
// (see FailoverReason).
const (
	// FailoverReasonUpgradeRequired: the primary answered 426
	// upgrade_required, it is reachable but refuses the agent's protocol
	// version. The fallback's cloud-reachability check does not count such
	// an agent as cut off from the cloud.
	FailoverReasonUpgradeRequired FailoverReason = "upgrade_required"
)

// DefaultRecoveryProbeInterval is the agent's default failover recovery
// probe interval (ADR 0002, recovery_probe_interval). Receivers assume it
// for an agent that does not report Heartbeat.RecoveryProbeSec.
const DefaultRecoveryProbeInterval = 60 * time.Second

// Validate reports whether h satisfies the wire contract.
func (h Heartbeat) Validate() error {
	fields := []struct {
		name, value string
		required    bool
	}{
		{"agent_version", h.AgentVersion, true},
		{"hostname", h.Hostname, true},
		{"os", h.OS, false},
		{"arch", h.Arch, false},
	}
	for _, f := range fields {
		switch {
		case f.required && f.value == "":
			return invalid(f.name, "must not be empty")
		case len(f.value) > MaxHeartbeatFieldLen:
			return invalid(f.name, fmt.Sprintf("must be at most %d bytes", MaxHeartbeatFieldLen))
		case hasControl(f.value):
			return invalid(f.name, "must not contain control characters")
		}
	}
	if h.IntervalSec < 1 || h.IntervalSec > MaxIntervalSec {
		return invalid("interval_sec", fmt.Sprintf("must be in [1, %d]", MaxIntervalSec))
	}
	if h.ActiveEndpoint != "" && !h.ActiveEndpoint.Valid() {
		return invalid("active_endpoint", `must be "primary" or "fallback" when set`)
	}
	if h.FailoverReason != "" {
		if err := validateCode("failover_reason", string(h.FailoverReason), MaxUpdateCodeLen); err != nil {
			return err
		}
		if h.ActiveEndpoint != ActiveEndpointFallback {
			return invalid("failover_reason", `must only be set with active_endpoint "fallback"`)
		}
	}
	if h.RecoveryProbeSec < 0 || h.RecoveryProbeSec > MaxIntervalSec {
		return invalid("recovery_probe_sec", fmt.Sprintf("must be in [1, %d] when set", MaxIntervalSec))
	}
	if h.Update != nil {
		if err := h.Update.Validate(); err != nil {
			return within("update", err)
		}
	}
	return validateCollectors(h.Collectors)
}

// MetricSample is one numeric measurement.
//
// The unit is encoded in the metric name suffix: _percent, _bytes, _seconds
// or _count (e.g. "cpu_usage_percent"). Delivery is at-least-once, so
// receivers deduplicate on (source_id, metric_name, time).
type MetricSample struct {
	// Time is when the value was measured (RFC3339 UTC). Required.
	Time time.Time `json:"time"`
	// SourceID is the source that produced the sample.
	SourceID SourceID `json:"source_id"`
	// MetricName is 1..MaxMetricNameLen bytes of [a-z0-9_.], starting with a
	// letter.
	MetricName string `json:"metric_name"`
	// Value must be finite.
	Value float64 `json:"value"`
}

// Validate reports whether m satisfies the wire contract.
func (m MetricSample) Validate() error {
	if m.Time.IsZero() {
		return invalid("time", "must be set")
	}
	if err := m.SourceID.Validate(); err != nil {
		return err
	}
	if err := validateMetricName(m.MetricName); err != nil {
		return err
	}
	if math.IsNaN(m.Value) || math.IsInf(m.Value, 0) {
		return invalid("value", "must be finite")
	}
	return nil
}

func validateMetricName(s string) error {
	const field = "metric_name"
	if s == "" {
		return invalid(field, "must not be empty")
	}
	if len(s) > MaxMetricNameLen {
		return invalid(field, fmt.Sprintf("must be at most %d bytes", MaxMetricNameLen))
	}
	if s[0] < 'a' || s[0] > 'z' {
		return invalid(field, "must start with a lowercase letter")
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '.') {
			return invalid(field, "must only contain [a-z0-9_.]")
		}
	}
	return nil
}

// Batch is the ingest envelope an agent sends to the relay or cloud.
// It never carries a project ID: the receiver derives the project from the
// ingest token.
type Batch struct {
	// Version is the wire protocol version, in [MinSupportedVersion, Version].
	// Required.
	Version int `json:"version"`
	// SentAt is when the agent sent the batch (RFC3339 UTC). Required but
	// informational: agent clocks may be skewed.
	SentAt time.Time `json:"sent_at"`
	// Heartbeat describes the agent. Required.
	Heartbeat Heartbeat `json:"heartbeat"`
	// Snapshots holds at most one snapshot per source, at most
	// MaxSnapshotsPerBatch. Sources not listed are left unchanged.
	Snapshots []Snapshot `json:"snapshots,omitempty"`
	// Metrics holds at most MaxMetricsPerBatch samples.
	Metrics []MetricSample `json:"metrics,omitempty"`
}

// Validate reports whether b satisfies the wire contract with the versions
// this package supports, [MinSupportedVersion, Version]. An older version
// yields an error matching ErrUpgradeRequired, a newer one an error matching
// ErrUnsupportedVersion; both are a *ValidationError on field "version".
func (b Batch) Validate() error {
	return b.validate(MinSupportedVersion, Version)
}

// validate is Validate with the accepted versions [minVersion, maxVersion];
// see DecodeBatchWithRange.
func (b Batch) validate(minVersion, maxVersion int) error {
	switch {
	case b.Version == 0:
		return invalid("version", "must be set")
	case b.Version < 0:
		return invalid("version", "must be positive")
	case b.Version < minVersion:
		return &ValidationError{
			Field:  "version",
			Reason: fmt.Sprintf("protocol version %d is no longer supported (oldest supported: %d); upgrade the agent", b.Version, minVersion),
			cause:  refusedVersion{version: b.Version, min: minVersion},
		}
	case b.Version > maxVersion:
		return &ValidationError{
			Field:  "version",
			Reason: fmt.Sprintf("unsupported version %d (newest supported: %d)", b.Version, maxVersion),
			cause:  ErrUnsupportedVersion,
		}
	}
	if b.SentAt.IsZero() {
		return invalid("sent_at", "must be set")
	}
	if err := b.Heartbeat.Validate(); err != nil {
		return within("heartbeat", err)
	}
	if len(b.Snapshots) > MaxSnapshotsPerBatch {
		return invalid("snapshots", fmt.Sprintf("must have at most %d entries", MaxSnapshotsPerBatch))
	}
	seen := make(map[SourceID]struct{}, len(b.Snapshots))
	for i, s := range b.Snapshots {
		path := fmt.Sprintf("snapshots[%d]", i)
		if err := s.Validate(); err != nil {
			return within(path, err)
		}
		if _, dup := seen[s.SourceID]; dup {
			return invalid(path+".source_id", fmt.Sprintf("duplicate source_id %q", s.SourceID))
		}
		seen[s.SourceID] = struct{}{}
	}
	if len(b.Metrics) > MaxMetricsPerBatch {
		return invalid("metrics", fmt.Sprintf("must have at most %d entries", MaxMetricsPerBatch))
	}
	for i, m := range b.Metrics {
		if err := m.Validate(); err != nil {
			return within(fmt.Sprintf("metrics[%d]", i), err)
		}
	}
	return nil
}

// DecodeBatch reads exactly one JSON Batch from r and validates it.
//
// Unknown JSON fields are ignored (forward compatibility within a version).
// Trailing data after the object is rejected. On error the zero Batch is
// returned. Errors:
//
//   - input over MaxBatchBytes: matches ErrBatchTooLarge (and ErrInvalid);
//     answer HTTP 413.
//   - a version older than MinSupportedVersion: matches ErrUpgradeRequired
//     (and ErrUnsupportedVersion, ErrInvalid), as a *ValidationError; answer
//     HTTP 426 upgrade_required.
//   - malformed JSON or another contract violation: matches ErrInvalid, as
//     a *ValidationError; answer HTTP 400 (ErrUnsupportedVersion, a version
//     newer than Version: unsupported_version).
//   - an error returned by r itself (e.g. the connection dropped): wrapped
//     and NOT matching ErrInvalid; it is not the sender's fault.
//
// An HTTP layer that also wraps the body with http.MaxBytesReader must use a
// limit of at least MaxBatchBytes, or receivers would disagree on the limit
// again; its error is a read error and can be matched with errors.As.
func DecodeBatch(r io.Reader) (Batch, error) {
	return DecodeBatchWithRange(r, MinSupportedVersion, Version)
}

// DecodeBatchWithRange is DecodeBatch for a receiver that accepts the
// protocol versions [minVersion, maxVersion]: a version below minVersion
// matches ErrUpgradeRequired, one above maxVersion ErrUnsupportedVersion,
// and a version below 1 is invalid whatever the range. The range itself is
// not checked; minVersion > maxVersion refuses every version. Receivers use
// it so they (and their tests) can raise the oldest version they accept
// without changing MinSupportedVersion.
func DecodeBatchWithRange(r io.Reader, minVersion, maxVersion int) (Batch, error) {
	lr := &limitReader{r: r, n: MaxBatchBytes}
	dec := json.NewDecoder(lr)
	var b Batch
	if err := dec.Decode(&b); err != nil {
		return Batch{}, lr.classify(err)
	}
	if _, err := dec.Token(); err != io.EOF {
		if errors.Is(err, ErrBatchTooLarge) || lr.readErr != nil {
			return Batch{}, lr.classify(err)
		}
		return Batch{}, invalid("", "unexpected data after the batch object")
	}
	if err := b.validate(minVersion, maxVersion); err != nil {
		return Batch{}, err
	}
	return b, nil
}

// classify maps an error from the JSON decoder to DecodeBatch's error
// classes. Only an error that r itself returned is a read error; everything
// else the decoder reports (syntax, wrong types, bad timestamps, an
// unexpected end of input) is the sender's fault.
func (l *limitReader) classify(err error) error {
	var ve *ValidationError
	switch {
	case errors.Is(err, ErrBatchTooLarge):
		return ErrBatchTooLarge
	case l.readErr != nil:
		return fmt.Errorf("protocol: read batch: %w", l.readErr)
	case errors.As(err, &ve):
		// Raised by Severity/Status.UnmarshalJSON; the decoder does not
		// know the full path, so only the leaf field is reported.
		return ve
	default:
		return &ValidationError{Reason: "malformed JSON: " + err.Error(), cause: err}
	}
}

// limitReader reads at most n bytes from r and returns ErrBatchTooLarge if r
// holds more. Unlike io.LimitReader it tells "exactly n bytes" apart from
// "more than n". It records the first non-EOF error r returns, so read
// failures can be told apart from bad input.
type limitReader struct {
	r       io.Reader
	n       int64
	readErr error
}

func (l *limitReader) Read(p []byte) (int, error) {
	if l.n <= 0 {
		var probe [1]byte
		n, err := l.r.Read(probe[:])
		if n > 0 {
			return 0, ErrBatchTooLarge
		}
		return 0, l.record(err)
	}
	if int64(len(p)) > l.n {
		p = p[:l.n]
	}
	n, err := l.r.Read(p)
	l.n -= int64(n)
	return n, l.record(err)
}

func (l *limitReader) record(err error) error {
	if err != nil && err != io.EOF && l.readErr == nil {
		l.readErr = err
	}
	return err
}
