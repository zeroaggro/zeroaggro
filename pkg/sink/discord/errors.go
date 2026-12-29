package discord

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/sink/chat"
)

// MaxRetryAfter caps the hold a 429 can ask for.
const MaxRetryAfter = time.Hour

// Discord JSON error codes this package reacts to.
const (
	codeUnknownChannel = 10003
	codeUnknownMessage = 10008
	codeUnknownWebhook = 10015
	codeMissingAccess  = 50001
	codeMissingPerms   = 50013
)

// Op names the call that failed.
type Op string

// Calls.
const (
	OpPost   Op = "post"
	OpEdit   Op = "edit"
	OpDelete Op = "delete"
)

// APIError is a non-2xx answer from Discord, or a 2xx answer without a
// usable message. It classifies itself for the shared helpers in package
// sink (see the package doc). It keeps only the status, Discord's JSON code
// and the rate-limit fields: never the response text, the URL or a token.
type APIError struct {
	// Op is the failed call.
	Op Op
	// Status is the HTTP status.
	Status int
	// Code is Discord's JSON error code (0 if none or not JSON).
	Code int
	// RetryAfter is the hold a 429 asked for (0 = none).
	RetryAfter time.Duration
	// Global is a 429's "global" flag: the whole bot is throttled.
	Global bool
	// Unreadable is a 2xx answer that is not a message.
	Unreadable bool
}

func (e *APIError) Error() string {
	var b strings.Builder
	b.WriteString("discord: " + string(e.Op) + ": HTTP " + strconv.Itoa(e.Status))
	if e.Unreadable {
		b.WriteString(", unreadable reply")
	}
	if e.Code != 0 {
		b.WriteString(" (code " + strconv.Itoa(e.Code) + ")")
	}
	if e.RetryAfter > 0 {
		b.WriteString(" (retry after " + e.RetryAfter.String() + ")")
	}
	if e.Global {
		b.WriteString(" (global)")
	}
	return b.String()
}

// Unwrap returns chat.ErrMessageGone for an unknown message (404, code
// 10008) and chat.ErrRefused for another 403 on an edit or delete (e.g.
// 50005, a message by another author); nil otherwise.
func (e *APIError) Unwrap() error {
	switch {
	case e.Status == http.StatusNotFound && e.Code == codeUnknownMessage:
		return chat.ErrMessageGone
	case e.Status == http.StatusForbidden && e.Op != OpPost && !e.IsTargetGone():
		return chat.ErrRefused
	}
	return nil
}

// temporary reports a failure worth retrying: an unreadable 2xx reply,
// 408, 429 and 5xx (a proxy's 502 included).
func (e *APIError) temporary() bool {
	return e.Unreadable || e.Status == http.StatusRequestTimeout ||
		e.Status == http.StatusTooManyRequests || e.Status >= 500
}

// IsPermanent reports a refusal: any 4xx but 408 and 429, and a redirect
// (never followed: the API does not redirect).
func (e *APIError) IsPermanent() bool { return !e.temporary() }

// IsUnavailable reports a failure of Discord or the way to it: 408, 429,
// 5xx, an unreadable reply.
func (e *APIError) IsUnavailable() bool { return e.temporary() }

// IsRateLimited reports a 429.
func (e *APIError) IsRateLimited() bool { return e.Status == http.StatusTooManyRequests }

// RetryDelay returns the 429's hold, if it named one.
func (e *APIError) RetryDelay() (time.Duration, bool) { return e.RetryAfter, e.RetryAfter > 0 }

// IsTargetGone reports a refusal of the webhook, bot or channel as a whole:
// 401 (bad token), 403 with code 50001 or 50013 (no access to the channel,
// missing permissions), 404 with code 10015 (unknown webhook) or 10003
// (unknown channel). Every further call would be refused the same way.
func (e *APIError) IsTargetGone() bool {
	switch e.Status {
	case http.StatusUnauthorized:
		return true
	case http.StatusForbidden:
		return e.Code == codeMissingAccess || e.Code == codeMissingPerms
	case http.StatusNotFound:
		return e.Code == codeUnknownWebhook || e.Code == codeUnknownChannel
	}
	return false
}

// SinkErrorKind classifies Discord's answer for sink.ErrorKindOf: 429 is
// rate_limited; 5xx and unreadable replies server_error; 408 timeout; 401
// and 403 auth_failed; 404 not_found; any other status (3xx, 4xx)
// rejected.
func (e *APIError) SinkErrorKind() api.SinkErrorKind {
	switch s := e.Status; {
	case s == http.StatusTooManyRequests:
		return api.SinkRateLimited
	case e.Unreadable || s >= 500:
		return api.SinkServerError
	case s == http.StatusRequestTimeout:
		return api.SinkTimeout
	case s == http.StatusUnauthorized || s == http.StatusForbidden:
		return api.SinkAuthFailed
	case s == http.StatusNotFound:
		return api.SinkNotFound
	}
	return api.SinkRejected
}

// transportError is a failed round trip (connection refused or reset, DNS,
// TLS, timeout, a reply that could not be read). Its text has no URL and no
// token; it wraps the cause, so errors.Is(err, context.Canceled) and a
// blocked-address error's own classification keep working.
type transportError struct {
	op  Op
	msg string
	err error
}

func (e *transportError) Error() string { return "discord: " + string(e.op) + ": " + e.msg }
func (e *transportError) Unwrap() error { return e.err }

// IsPermanent reports a certificate that does not verify, or a cause that
// is itself permanent (e.g. an address the SSRF guard blocks).
func (e *transportError) IsPermanent() bool {
	var perm interface{ IsPermanent() bool }
	if errors.As(e.err, &perm) && perm.IsPermanent() {
		return true
	}
	var (
		cve *tls.CertificateVerificationError
		ua  x509.UnknownAuthorityError
		he  x509.HostnameError
		ci  x509.CertificateInvalidError
	)
	return errors.As(e.err, &cve) || errors.As(e.err, &ua) || errors.As(e.err, &he) || errors.As(e.err, &ci)
}

// IsUnavailable reports every other transport failure; sink.IsUnavailable
// excludes a cancellation by the caller.
func (e *transportError) IsUnavailable() bool { return !e.IsPermanent() }

// SinkErrorKind is "": the cause decides (timeout, TLS, blocked address).
func (e *transportError) SinkErrorKind() api.SinkErrorKind { return "" }

// newTransportError strips the request URL (an *url.Error quotes it, with
// the webhook token in its path) and, as a defence in depth, any token.
func newTransportError(op Op, err error, secrets ...string) error {
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		err = ue.Err
	}
	msg := err.Error()
	for _, s := range secrets {
		if s != "" {
			msg = strings.ReplaceAll(msg, s, "<redacted>")
		}
	}
	return &transportError{op: op, msg: msg, err: err}
}

// errorBody is Discord's JSON error answer (only the fields used).
type errorBody struct {
	Code       int      `json:"code"`
	RetryAfter *float64 `json:"retry_after"`
	Global     bool     `json:"global"`
}

// apiError builds the *APIError of a non-2xx answer with body raw.
func apiError(op Op, resp *http.Response, raw []byte, now time.Time) *APIError {
	e := &APIError{Op: op, Status: resp.StatusCode}
	var b errorBody
	jsonOK := json.Unmarshal(raw, &b) == nil
	if jsonOK {
		e.Code = b.Code
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		if jsonOK && b.RetryAfter != nil {
			e.RetryAfter = secondsHold(*b.RetryAfter)
			e.Global = b.Global
		}
		if e.RetryAfter == 0 {
			e.RetryAfter = parseRetryAfter(resp.Header.Get("Retry-After"), now)
		}
		if resp.Header.Get("X-RateLimit-Global") == "true" {
			e.Global = true
		}
	}
	return e
}

// secondsHold turns a number of seconds (Discord sends fractions) into a
// hold, rounded up to the millisecond and capped at MaxRetryAfter. 0 means
// none.
func secondsHold(s float64) time.Duration {
	if math.IsNaN(s) || s <= 0 {
		return 0
	}
	if s >= MaxRetryAfter.Seconds() {
		return MaxRetryAfter
	}
	return time.Duration(math.Ceil(s*1000)) * time.Millisecond
}

// parseRetryAfter parses a Retry-After header (seconds, possibly with a
// fraction, or an HTTP date) relative to now, capped at MaxRetryAfter. 0
// means none.
func parseRetryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if s, err := strconv.ParseFloat(v, 64); err == nil {
		return secondsHold(s)
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := t.Sub(now); d > 0 {
			return min(d, MaxRetryAfter)
		}
	}
	return 0
}
