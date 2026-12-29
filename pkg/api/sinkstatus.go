package api

import "time"

// SinkErrorKind is the outcome of a sink call, reduced to a fixed set of
// kinds: the only thing about a failure the sinks API shows (in a sink's
// status and in a test result). Error text never leaves the server: it can
// name hosts, addresses and recipients. Kinds are classified by
// sink.ErrorKindOf.
type SinkErrorKind string

// The sink error kinds.
const (
	// SinkOK: the call succeeded (test results only; a status never stores
	// it as an error).
	SinkOK SinkErrorKind = "ok"
	// SinkBlockedAddress: the target resolves to an address the server
	// may not connect to (the cloud's SSRF guard).
	SinkBlockedAddress SinkErrorKind = "blocked_address"
	// SinkUnreachable: no connection could be made (DNS, refused, reset),
	// or the failure has no more specific kind.
	SinkUnreachable SinkErrorKind = "unreachable"
	// SinkTimeout: the target did not answer in time.
	SinkTimeout SinkErrorKind = "timeout"
	// SinkTLSError: the TLS handshake failed (certificate not trusted or
	// not for the host, no STARTTLS).
	SinkTLSError SinkErrorKind = "tls_error"
	// SinkAuthFailed: the target refused the credentials (HTTP 401 or
	// 403, SMTP 535, a revoked bot token).
	SinkAuthFailed SinkErrorKind = "auth_failed"
	// SinkNotFound: the target does not exist (HTTP 404 or 410, an
	// unknown chat or mailbox).
	SinkNotFound SinkErrorKind = "not_found"
	// SinkRateLimited: the target asked to slow down (HTTP or Bot API
	// 429), or the sink is held after such a request.
	SinkRateLimited SinkErrorKind = "rate_limited"
	// SinkRejected: the target refused the request for another reason
	// (another 4xx, a 3xx redirect, a 5xx SMTP reply).
	SinkRejected SinkErrorKind = "rejected"
	// SinkServerError: the target failed (HTTP 5xx, a 4xx SMTP reply, a
	// reply that is not a genuine answer).
	SinkServerError SinkErrorKind = "server_error"
	// SinkInvalidConfig: the sink's stored config cannot be used (it does
	// not decrypt or build, or has no recipient left).
	SinkInvalidConfig SinkErrorKind = "invalid_config"
)

// SinkErrorKinds lists every kind, SinkOK first.
var SinkErrorKinds = []SinkErrorKind{
	SinkOK, SinkBlockedAddress, SinkUnreachable, SinkTimeout, SinkTLSError, SinkAuthFailed,
	SinkNotFound, SinkRateLimited, SinkRejected, SinkServerError, SinkInvalidConfig,
}

// Valid reports whether k is one of SinkErrorKinds.
func (k SinkErrorKind) Valid() bool {
	for _, v := range SinkErrorKinds {
		if k == v {
			return true
		}
	}
	return false
}

// SinkStatus is a sink's delivery status, as the sinks API shows it. Every
// field is optional: a sink that never delivered shows {}. Times are UTC.
type SinkStatus struct {
	// LastDeliveredAt is when a call to the sink last succeeded (a
	// delivery or a test). It is kept current to about a minute.
	LastDeliveredAt *time.Time `json:"last_delivered_at,omitempty"`
	// LastError is the sink's last failure; it stays after a later
	// success (compare its At with LastDeliveredAt).
	LastError *SinkLastError `json:"last_error,omitempty"`
	// HeldUntil is set while the sink is held after the target asked to
	// slow down (429): tests are refused until then, and the delivery
	// worker defers its calls (best effort: its hold is not kept across a
	// restart). A later success clears it.
	HeldUntil *time.Time `json:"held_until,omitempty"`
}

// SinkLastError is a sink's last failure: when, and of which kind. The
// error's text is never stored.
type SinkLastError struct {
	At   time.Time     `json:"at"`
	Kind SinkErrorKind `json:"kind"`
}

// SinkTestResult is the body of POST .../sinks/{id}/test: the outcome of
// one test message (Result SinkOK on success) at At. HeldUntil is set
// when the sink is held: the test was not sent (Result
// SinkRateLimited) or the target held it now.
type SinkTestResult struct {
	Result    SinkErrorKind `json:"result"`
	At        time.Time     `json:"at"`
	HeldUntil *time.Time    `json:"held_until,omitempty"`
}
