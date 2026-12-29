package matrix

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/sink/chat"
)

// Matrix error codes this package reacts to.
const (
	errNotFound = "M_NOT_FOUND"
)

// errcodePattern is the only errcode shape an *APIError keeps.
var errcodePattern = regexp.MustCompile(`^M_[A-Z_]{1,64}$`)

// Op names the call that failed.
type Op string

// Calls.
const (
	OpPost   Op = "post"
	OpEdit   Op = "edit"
	OpDelete Op = "delete"
)

// APIError is a non-2xx answer from the homeserver, or a 2xx answer without
// a usable event ID. It classifies itself for the shared helpers in package
// sink (see the package doc). It keeps only the status, a well-formed
// errcode and the 429 hold: never the "error" text, the URL or the token.
type APIError struct {
	// Op is the failed call.
	Op Op
	// Status is the HTTP status.
	Status int
	// ErrCode is the Matrix errcode ("M_FORBIDDEN"), or "" if the answer
	// had none or one not shaped ^M_[A-Z_]{1,64}$.
	ErrCode string
	// RetryAfter is the hold a 429 asked for (0 = none).
	RetryAfter time.Duration
	// Unreadable is a 2xx answer without a usable event ID.
	Unreadable bool
}

func (e *APIError) Error() string {
	var b strings.Builder
	b.WriteString("matrix: " + string(e.Op) + ": HTTP " + strconv.Itoa(e.Status))
	if e.Unreadable {
		b.WriteString(", unreadable reply")
	}
	if e.ErrCode != "" {
		b.WriteString(" (" + e.ErrCode + ")")
	}
	if e.RetryAfter > 0 {
		b.WriteString(" (retry after " + e.RetryAfter.String() + ")")
	}
	return b.String()
}

// Unwrap returns chat.ErrMessageGone for a 404 M_NOT_FOUND on an edit or
// redaction (the event is unknown) and chat.ErrRefused for a 403 on an
// edit or redaction (the user may post but not redact or edit this event,
// e.g. power levels); nil otherwise.
func (e *APIError) Unwrap() error {
	if e.Op == OpPost {
		return nil
	}
	switch {
	case e.Status == http.StatusNotFound && e.ErrCode == errNotFound:
		return chat.ErrMessageGone
	case e.Status == http.StatusForbidden:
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
// (never followed: the client-server API does not redirect).
func (e *APIError) IsPermanent() bool { return !e.temporary() }

// IsUnavailable reports a failure of the homeserver or the way to it: 408,
// 429, 5xx, an unreadable reply.
func (e *APIError) IsUnavailable() bool { return e.temporary() }

// IsRateLimited reports a 429 (M_LIMIT_EXCEEDED).
func (e *APIError) IsRateLimited() bool { return e.Status == http.StatusTooManyRequests }

// RetryDelay returns the 429's hold, if it named one.
func (e *APIError) RetryDelay() (time.Duration, bool) { return e.RetryAfter, e.RetryAfter > 0 }

// IsTargetGone reports a refusal of the user or the room as a whole: any
// 401 (M_UNKNOWN_TOKEN, M_MISSING_TOKEN: a revoked or wrong token), a 403
// on a post (not joined, banned, no power to send), a 404 M_NOT_FOUND on a
// post (unknown room). Every further call would be refused the same way.
// A 403 on an edit or redaction refuses only that event (ErrRefused); if
// the user lost the room, the replacement post then reports target gone.
func (e *APIError) IsTargetGone() bool {
	switch e.Status {
	case http.StatusUnauthorized:
		return true
	case http.StatusForbidden:
		return e.Op == OpPost
	case http.StatusNotFound:
		return e.Op == OpPost && e.ErrCode == errNotFound
	}
	return false
}

// SinkErrorKind classifies the answer for sink.ErrorKindOf: 429 is
// rate_limited; 5xx and unreadable replies server_error; 408 timeout; 401
// and 403 auth_failed; 404 not_found; any other status (3xx, 4xx such as
// 413 M_TOO_LARGE or 400 M_BAD_JSON) rejected.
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

// errorBody is the Matrix JSON error answer (only the fields used; the
// "error" text is never read).
type errorBody struct {
	ErrCode      string `json:"errcode"`
	RetryAfterMS *int64 `json:"retry_after_ms"`
}

// apiError builds the *APIError of a non-2xx answer with body raw. A 429's
// hold comes from the Retry-After header first (spec v1.10), else from the
// deprecated JSON retry_after_ms.
func apiError(op Op, resp *http.Response, raw []byte, now time.Time) *APIError {
	e := &APIError{Op: op, Status: resp.StatusCode}
	var b errorBody
	jsonOK := json.Unmarshal(raw, &b) == nil
	if jsonOK && errcodePattern.MatchString(b.ErrCode) {
		e.ErrCode = b.ErrCode
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		e.RetryAfter = parseRetryAfter(resp.Header.Get("Retry-After"), now)
		if e.RetryAfter == 0 && jsonOK && b.RetryAfterMS != nil {
			ms := *b.RetryAfterMS
			if ms >= MaxRetryAfter.Milliseconds() {
				e.RetryAfter = MaxRetryAfter
			} else {
				e.RetryAfter = capHold(time.Duration(ms) * time.Millisecond)
			}
		}
	}
	return e
}
