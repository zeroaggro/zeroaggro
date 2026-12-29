package push

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
)

// MaxRetryAfter caps every hold an HTTPError reports, whether it came from
// a Retry-After header (ParseRetryAfter) or from a response body.
const MaxRetryAfter = time.Hour

// ErrUnexpectedResponse is the cause of an HTTPError for an answer that
// is not what the service promises (a 2xx whose body does not parse, a
// missing ID). It is never permanent: the service misbehaved.
var ErrUnexpectedResponse = errors.New("unexpected response")

// HTTPError is a failed request to an HTTP service: the service answered
// with a status that is a failure (StatusCode set), or the request failed
// in transport (StatusCode 0, Err set). It classifies itself for the
// shared helpers in package sink and for sink.ErrorKindOf. Its text never
// contains a URL path or query, a header, a request body or a response
// body: only Service, Op, the status, the kind and the transport cause
// without its URL (which may name the dialed host and port).
//
// Callers may adjust a returned *HTTPError before passing it on: set Kind
// when the body says more than the status (Pushover's "token": "invalid",
// Slack's HTTP 200 "ok": false), and RetryAfter when the body names a hold
// (Discord's retry_after, Matrix's retry_after_ms).
type HTTPError struct {
	// Service names the sink kind ("ntfy", "webhook"), the first word of
	// the text.
	Service string
	// Op names the call ("open", "resolve", an event name).
	Op string
	// StatusCode is the HTTP status, 0 for a transport failure.
	StatusCode int
	// Kind, if set, overrides the kind the status maps to; permanence,
	// rate limiting and target-gone follow it (see SinkErrorKind).
	Kind api.SinkErrorKind
	// RetryAfter is the hold the service asked for (0 = none). Client.Do
	// sets it from a 429's Retry-After header; a caller may set it from
	// the body instead. RetryDelay caps it at MaxRetryAfter.
	RetryAfter time.Duration
	// Err is the transport failure (StatusCode 0) or another cause such as
	// ErrUnexpectedResponse.
	Err error
}

func (e *HTTPError) Error() string {
	prefix := e.Service + ": " + e.Op + ": "
	switch {
	case e.StatusCode != 0 && e.Err != nil:
		return prefix + "HTTP " + strconv.Itoa(e.StatusCode) + ": " + causeText(e.Err)
	case e.StatusCode != 0 && e.Kind != "":
		return prefix + "HTTP " + strconv.Itoa(e.StatusCode) + ": " + string(e.Kind)
	case e.StatusCode != 0:
		return prefix + "HTTP " + strconv.Itoa(e.StatusCode)
	}
	return prefix + "request failed: " + causeText(e.Err)
}

// Unwrap returns the cause, if any.
func (e *HTTPError) Unwrap() error { return e.Err }

// SinkErrorKind classifies the error for sink.ErrorKindOf. A set Kind
// wins. Otherwise the status decides: 401 and 403 are auth_failed, 404 and
// 410 not_found, 408 timeout, 429 rate_limited, 425 and 5xx server_error,
// any other status (3xx, 4xx) rejected. ErrUnexpectedResponse is
// server_error. A transport failure gives "" so its cause decides (blocked
// address, TLS, timeout, ...).
func (e *HTTPError) SinkErrorKind() api.SinkErrorKind {
	if e.Kind != "" {
		return e.Kind
	}
	if errors.Is(e.Err, ErrUnexpectedResponse) {
		return api.SinkServerError
	}
	return StatusKind(e.StatusCode)
}

// StatusKind maps a failed HTTP status to its sink error kind (see
// HTTPError.SinkErrorKind); 0 gives "".
func StatusKind(code int) api.SinkErrorKind {
	switch {
	case code == 0:
		return ""
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return api.SinkAuthFailed
	case code == http.StatusNotFound || code == http.StatusGone:
		return api.SinkNotFound
	case code == http.StatusRequestTimeout:
		return api.SinkTimeout
	case code == http.StatusTooManyRequests:
		return api.SinkRateLimited
	case code == http.StatusTooEarly || code >= 500:
		return api.SinkServerError
	}
	return api.SinkRejected
}

// IsPermanent reports a refusal that retrying never fixes. With Kind set:
// auth_failed, not_found, rejected, invalid_config, blocked_address and
// tls_error are permanent; rate_limited, server_error, timeout and
// unreachable are not. Otherwise: a status other than 408, 425, 429 and
// 5xx (so every 3xx and the other 4xx), a TLS certificate that does not
// verify, or a cause that itself reports IsPermanent() (e.g. a blocked
// address). ErrUnexpectedResponse is never permanent.
func (e *HTTPError) IsPermanent() bool {
	if e.Kind != "" {
		return permanentKind(e.Kind)
	}
	if errors.Is(e.Err, ErrUnexpectedResponse) {
		return false
	}
	if e.StatusCode != 0 {
		return !temporaryStatus(e.StatusCode)
	}
	var perm interface{ IsPermanent() bool }
	if errors.As(e.Err, &perm) && perm.IsPermanent() {
		return true
	}
	return certificateError(e.Err)
}

// IsUnavailable reports a failure of the service or the way to it: every
// failure that is not permanent.
func (e *HTTPError) IsUnavailable() bool { return !e.IsPermanent() }

// IsRateLimited reports a 429, or Kind rate_limited.
func (e *HTTPError) IsRateLimited() bool {
	if e.Kind != "" {
		return e.Kind == api.SinkRateLimited
	}
	return e.StatusCode == http.StatusTooManyRequests
}

// RetryDelay returns RetryAfter capped at MaxRetryAfter, if positive.
func (e *HTTPError) RetryDelay() (time.Duration, bool) {
	if e.RetryAfter <= 0 {
		return 0, false
	}
	return min(e.RetryAfter, MaxRetryAfter), true
}

// IsTargetGone reports a refusal of the whole destination: kind
// auth_failed or not_found (401, 403, 404, 410 without a Kind), so every
// further request fails the same way.
func (e *HTTPError) IsTargetGone() bool {
	switch e.SinkErrorKind() {
	case api.SinkAuthFailed, api.SinkNotFound:
		return true
	}
	return false
}

// permanentKind reports whether a failure of kind k is permanent.
func permanentKind(k api.SinkErrorKind) bool {
	switch k {
	case api.SinkAuthFailed, api.SinkNotFound, api.SinkRejected, api.SinkInvalidConfig,
		api.SinkBlockedAddress, api.SinkTLSError:
		return true
	}
	return false
}

// temporaryStatus reports the non-2xx statuses worth retrying.
func temporaryStatus(code int) bool {
	switch code {
	case http.StatusRequestTimeout, http.StatusTooEarly, http.StatusTooManyRequests:
		return true
	}
	return code >= 500
}

// causeText renders a cause without the request URL: an *url.Error's text
// quotes the URL (and so its query), its cause does not.
func causeText(err error) string {
	if err == nil {
		return "unknown error"
	}
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		return ue.Err.Error()
	}
	return err.Error()
}

// certificateError reports a TLS certificate that does not verify.
func certificateError(err error) bool {
	var (
		cve *tls.CertificateVerificationError
		ua  x509.UnknownAuthorityError
		he  x509.HostnameError
		ci  x509.CertificateInvalidError
	)
	return errors.As(err, &cve) || errors.As(err, &ua) || errors.As(err, &he) || errors.As(err, &ci)
}

// ParseRetryAfter parses a Retry-After header value (delay-seconds or an
// HTTP date) relative to now, capped at MaxRetryAfter. 0 means none
// (missing, unparsable, zero, negative or past).
func ParseRetryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	var d time.Duration
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		if n <= 0 {
			return 0
		}
		if n >= int64(MaxRetryAfter/time.Second) {
			return MaxRetryAfter
		}
		d = time.Duration(n) * time.Second
	} else if t, err := http.ParseTime(v); err == nil {
		d = t.Sub(now)
	} else {
		return 0
	}
	if d <= 0 {
		return 0
	}
	return min(d, MaxRetryAfter)
}

// Seconds converts a hold in (fractional) seconds from a response body,
// e.g. Discord's retry_after, to a duration capped at MaxRetryAfter. A
// non-positive or non-finite value gives 0.
func Seconds(s float64) time.Duration {
	if !(s > 0) { // also NaN
		return 0
	}
	if s >= MaxRetryAfter.Seconds() {
		return MaxRetryAfter
	}
	return time.Duration(s * float64(time.Second))
}
