package sink

import (
	"context"
	"errors"
	"time"
)

// Error classification shared by every receiver of sink errors (the cloud
// delivery worker and account-deletion cleanup, the relay engine). A sink
// kind classifies its own errors by giving its error values one or more of
// the small method sets below; receivers never look at a kind's error types.
// Each helper finds the first error in err's chain (errors.As) that has its
// method and asks it, so a wrapper (fmt.Errorf("...: %w", err)) keeps the
// classification. An error that has none of the methods is unclassified:
// not permanent, not unavailable, no hold. Receivers treat that as a
// temporary failure of unknown cause (the cloud retries it with backoff;
// the relay logs it as a local failure).
//
// ErrInvalidMessageID is a separate condition, handled by Deliver and
// Refresh; check it with errors.Is.

// permanentError is a failure that retrying never fixes: the target refused
// the call (e.g. Telegram 400 chat not found, 401, 403) or may never be
// called (an address the SSRF guard blocks).
type permanentError interface{ IsPermanent() bool }

// unavailableError is a failure of the target or of the way to it: a
// transport failure (connection refused or dropped, DNS, TLS, timeout), a
// 5xx, flood control (429), or a reply that is not a genuine answer.
type unavailableError interface{ IsUnavailable() bool }

// rateLimitedError is flood control (429), with or without a hold.
type rateLimitedError interface{ IsRateLimited() bool }

// retryDelayError carries the hold the target asked for (e.g. Telegram's
// retry_after, an HTTP Retry-After).
type retryDelayError interface {
	RetryDelay() (time.Duration, bool)
}

// targetGoneError is a refusal of the whole destination rather than of one
// message: revoked credentials (401), no access (403), a chat that is gone.
type targetGoneError interface{ IsTargetGone() bool }

// IsPermanent reports whether retrying the failed call can never succeed:
// err is (or wraps) an error whose IsPermanent method says so. A nil err,
// a cancellation and anything unclassified are not permanent.
func IsPermanent(err error) bool {
	var e permanentError
	return errors.As(err, &e) && e.IsPermanent()
}

// IsUnavailable reports whether err says the target, or the way to it,
// failed rather than refused the call, so a receiver pauses the whole sink.
// It is false for a refusal (IsPermanent), for a cancellation by the caller
// (err is or wraps context.Canceled), and for local errors that never
// reached the target (a request that cannot be encoded, an invalid message
// ID): those say nothing about the sink.
func IsUnavailable(err error) bool {
	var e unavailableError
	return errors.As(err, &e) && e.IsUnavailable() && !errors.Is(err, context.Canceled)
}

// IsRateLimited reports whether the target throttled the call (429). A
// throttled call is also unavailable; RetryAfter says how long to hold, if
// the target named a time.
func IsRateLimited(err error) bool {
	var e rateLimitedError
	return errors.As(err, &e) && e.IsRateLimited()
}

// RetryAfter returns the hold the target asked for before the next call to
// it; ok is false if err names none (a zero or negative hold counts as
// none).
func RetryAfter(err error) (d time.Duration, ok bool) {
	var e retryDelayError
	if !errors.As(err, &e) {
		return 0, false
	}
	if d, ok = e.RetryDelay(); !ok || d <= 0 {
		return 0, false
	}
	return d, true
}

// IsTargetGone reports whether the destination refuses this sink for good
// (revoked credentials, no access, a deleted chat): every further call for
// the sink would be refused the same way. It implies IsPermanent.
func IsTargetGone(err error) bool {
	var e targetGoneError
	return errors.As(err, &e) && e.IsTargetGone() && IsPermanent(err)
}
