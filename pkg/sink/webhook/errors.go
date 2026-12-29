package webhook

import (
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/sink/push"
)

// MaxRetryAfter caps the hold a 429's Retry-After can ask for.
const MaxRetryAfter = push.MaxRetryAfter

// Error is a failed webhook request: either the receiver answered with a
// non-2xx status (StatusCode set) or the request failed in transport
// (StatusCode 0, Unwrap returns the cause). It classifies itself for the
// shared helpers in package sink (see the package doc) exactly like a
// push.HTTPError with the same status and cause. Its text never contains
// the URL, the secret or the response body.
type Error struct {
	// Event is the event the request carried.
	Event Event
	// StatusCode is the HTTP status, 0 for a transport failure.
	StatusCode int
	// retryAfter is the parsed Retry-After of a 429 (0 = none).
	retryAfter time.Duration
	// err is the transport failure (StatusCode 0).
	err error
}

// http is e as the shared HTTP error, which does every classification.
func (e *Error) http() *push.HTTPError {
	return &push.HTTPError{Service: "webhook", Op: string(e.Event), StatusCode: e.StatusCode, RetryAfter: e.retryAfter, Err: e.err}
}

func (e *Error) Error() string { return e.http().Error() }

// Unwrap returns the transport failure, if any.
func (e *Error) Unwrap() error { return e.err }

// IsPermanent reports a refusal that retrying never fixes: a status other
// than 2xx, 408, 425, 429 and 5xx (so every 3xx and the other 4xx), a TLS
// certificate that does not verify, or a client error that itself reports
// IsPermanent() (e.g. a blocked address).
func (e *Error) IsPermanent() bool { return e.http().IsPermanent() }

// IsUnavailable reports a failure of the receiver or the way to it: 408,
// 425, 429, 5xx, or a transport failure that is not permanent (connection
// refused or reset, DNS, timeout).
func (e *Error) IsUnavailable() bool { return e.http().IsUnavailable() }

// IsRateLimited reports a 429.
func (e *Error) IsRateLimited() bool { return e.http().IsRateLimited() }

// RetryDelay returns the 429's Retry-After, if it named a usable one.
func (e *Error) RetryDelay() (time.Duration, bool) { return e.http().RetryDelay() }

// IsTargetGone reports 401, 403, 404 and 410: the receiver refuses this
// endpoint or this secret as a whole (bad signature, removed endpoint), so
// every further request fails the same way.
func (e *Error) IsTargetGone() bool { return e.http().IsTargetGone() }

// SinkErrorKind classifies the receiver's answer for sink.ErrorKindOf (see
// push.StatusKind): 401 and 403 are auth_failed, 404 and 410 not_found,
// 408 timeout, 429 rate_limited, 425 and 5xx server_error, any other
// status (3xx, 4xx) rejected. A transport failure (StatusCode 0) gives ""
// so its cause decides (blocked address, TLS, timeout, ...).
func (e *Error) SinkErrorKind() api.SinkErrorKind { return e.http().SinkErrorKind() }
