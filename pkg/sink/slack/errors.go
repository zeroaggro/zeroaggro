package slack

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/sink/chat"
)

// Op names the call that failed.
type Op string

// Calls.
const (
	OpPost    Op = "chat.postMessage"
	OpUpdate  Op = "chat.update"
	OpDelete  Op = "chat.delete"
	OpWebhook Op = "webhook"
)

// Web API error strings this package reacts to (the "error" field), from
// the error tables of chat.postMessage, chat.update and chat.delete.
var (
	// The token, the app or the channel refuses this sink as a whole.
	authGoneCodes = codeSet("invalid_auth", "not_authed", "account_inactive", "token_revoked",
		"token_expired", "missing_scope", "no_permission", "team_access_not_granted",
		"ekm_access_denied", "not_in_channel", "access_denied", "accesslimited",
		"not_allowed_token_type", "enterprise_is_restricted", "two_factor_setup_required",
		"app_access_restricted", "messages_tab_disabled", "restricted_action",
		"restricted_action_read_only_channel", "restricted_action_thread_only_channel")
	notFoundGoneCodes = codeSet("channel_not_found", "is_archived", "is_inactive",
		"invalid_channel_id", "team_not_found")
	// This one message cannot be edited or deleted.
	refusedCodes = codeSet("cant_update_message", "edit_window_closed", "cant_delete_message",
		"block_mismatch")
	// Slack failed or is briefly unavailable, not the request.
	serverCodes = codeSet("internal_error", "fatal_error", "service_unavailable", "request_timeout",
		"team_added_to_org", "org_login_required", "update_failed", "external_channel_migrating")
	// Too many calls or messages: ratelimited (throttled, with Retry-After),
	// rate_limited (the app posted too many messages), message_limit_exceeded
	// (a free workspace's message limit).
	rateLimitCodes = codeSet("ratelimited", "rate_limited", "message_limit_exceeded")
)

// Incoming webhook error strings (the plain-text answer). Slack does not
// pin each to a status, so they are checked before it.
var (
	// The hook, its creator or its workspace refuses every post.
	webhookAuthGoneCodes = codeSet("invalid_token", "user_not_found", "team_disabled",
		"action_prohibited", "posting_to_general_channel_denied")
	// The hook, its workspace or its channel no longer exists.
	webhookNotFoundGoneCodes = codeSet("no_service", "no_service_id", "no_team", "no_active_hooks",
		"channel_not_found", "channel_is_archived")
	// This post is malformed; the hook itself still works.
	webhookRejectedCodes = codeSet("invalid_payload", "too_many_attachments", "no_text")
)

const codeMessageNotFound = "message_not_found"

func codeSet(codes ...string) map[string]bool {
	m := make(map[string]bool, len(codes))
	for _, c := range codes {
		m[c] = true
	}
	return m
}

// maxCodeLen bounds a kept error string.
const maxCodeLen = 64

// cleanCode returns s if it looks like a Slack error string
// (^[a-z_]{1,64}$), "" otherwise, so an error never carries arbitrary
// response text.
func cleanCode(s string) string {
	if len(s) < 1 || len(s) > maxCodeLen {
		return ""
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= 'a' && c <= 'z' || c == '_') {
			return ""
		}
	}
	return s
}

// APIError is a refusal or failure answered by Slack: an "ok": false reply
// (Slack answers HTTP 200 for most of them), a non-2xx status, or a reply
// that cannot be read. It classifies itself for the shared helpers in
// package sink (see the package doc). It keeps only the status, Slack's
// error string (if it looks like one) and the 429 hold: never the response
// text, the URL, a token or a webhook secret.
type APIError struct {
	// Op is the failed call.
	Op Op
	// Status is the HTTP status.
	Status int
	// Code is Slack's error string ("" if none or not a plain
	// ^[a-z_]{1,64}$ string).
	Code string
	// RetryAfter is the hold a 429 asked for (0 = none).
	RetryAfter time.Duration
	// Unreadable is a reply that is not a Web API answer (not JSON, no
	// "ok", or "ok": true without a usable "ts").
	Unreadable bool
}

func (e *APIError) Error() string {
	var b strings.Builder
	b.WriteString("slack: " + string(e.Op) + ": HTTP " + strconv.Itoa(e.Status))
	if e.Unreadable {
		b.WriteString(", unreadable reply")
	}
	if e.Code != "" {
		b.WriteString(", error " + e.Code)
	}
	if e.RetryAfter > 0 {
		b.WriteString(" (retry after " + e.RetryAfter.String() + ")")
	}
	return b.String()
}

// class is what an APIError means.
type class struct {
	kind      api.SinkErrorKind
	temporary bool
	gone      bool
	// sentinel is chat.ErrMessageGone, chat.ErrRefused or nil.
	sentinel error
}

func (e *APIError) classify() class {
	if e.Op == OpWebhook {
		return e.classifyWebhook()
	}
	switch c, s := e.Code, e.Status; {
	case e.Unreadable:
		return class{kind: api.SinkServerError, temporary: true}
	case s == http.StatusTooManyRequests || rateLimitCodes[c]:
		return class{kind: api.SinkRateLimited, temporary: true}
	case s >= 500 || serverCodes[c]:
		return class{kind: api.SinkServerError, temporary: true}
	case s == http.StatusRequestTimeout:
		return class{kind: api.SinkTimeout, temporary: true}
	case authGoneCodes[c]:
		return class{kind: api.SinkAuthFailed, gone: true}
	case notFoundGoneCodes[c]:
		return class{kind: api.SinkNotFound, gone: true}
	case c == codeMessageNotFound && e.Op != OpPost:
		return class{kind: api.SinkNotFound, sentinel: chat.ErrMessageGone}
	case refusedCodes[c] && e.Op != OpPost:
		return class{kind: api.SinkRejected, sentinel: chat.ErrRefused}
	}
	// msg_too_long, invalid_blocks, no_text, invalid_arguments,
	// posting_to_channel_denied (images only, never sent), any other
	// error string, and a non-2xx status without one (a redirect, a wrong
	// base path).
	return class{kind: api.SinkRejected}
}

// classifyWebhook classifies an incoming webhook's answer: by its error
// string first, then by status (400 invalid_payload, 403
// action_prohibited, 404 channel_not_found/no_service, 410
// channel_is_archived are the documented pairs).
func (e *APIError) classifyWebhook() class {
	switch c, s := e.Code, e.Status; {
	case webhookAuthGoneCodes[c]:
		return class{kind: api.SinkAuthFailed, gone: true}
	case webhookNotFoundGoneCodes[c]:
		return class{kind: api.SinkNotFound, gone: true}
	case webhookRejectedCodes[c]:
		return class{kind: api.SinkRejected}
	case s == http.StatusTooManyRequests:
		return class{kind: api.SinkRateLimited, temporary: true}
	case s >= 500:
		return class{kind: api.SinkServerError, temporary: true}
	case s == http.StatusRequestTimeout:
		return class{kind: api.SinkTimeout, temporary: true}
	case s == http.StatusUnauthorized || s == http.StatusForbidden:
		return class{kind: api.SinkAuthFailed, gone: true}
	case s == http.StatusNotFound || s == http.StatusGone:
		return class{kind: api.SinkNotFound, gone: true}
	}
	return class{kind: api.SinkRejected}
}

// Unwrap returns chat.ErrMessageGone for message_not_found and
// chat.ErrRefused for cant_update_message, edit_window_closed,
// cant_delete_message and block_mismatch (on an edit or delete); nil
// otherwise.
func (e *APIError) Unwrap() error { return e.classify().sentinel }

// IsPermanent reports a refusal: everything but a rate limit, a server
// error, a timeout and an unreadable reply.
func (e *APIError) IsPermanent() bool { return !e.classify().temporary }

// IsUnavailable reports a failure of Slack or the way to it: 408, 429 or a
// rate-limit error string, 5xx or a server error string, an unreadable
// reply.
func (e *APIError) IsUnavailable() bool { return e.classify().temporary }

// IsRateLimited reports a 429 or a rate-limit error string (ratelimited,
// rate_limited, message_limit_exceeded).
func (e *APIError) IsRateLimited() bool { return e.classify().kind == api.SinkRateLimited }

// RetryDelay returns the 429's hold, if it named one.
func (e *APIError) RetryDelay() (time.Duration, bool) { return e.RetryAfter, e.RetryAfter > 0 }

// IsTargetGone reports a refusal of the token, the channel or the webhook
// as a whole (see the package doc). Every further call would be refused
// the same way.
func (e *APIError) IsTargetGone() bool { return e.classify().gone }

// SinkErrorKind classifies Slack's answer for sink.ErrorKindOf (see the
// package doc).
func (e *APIError) SinkErrorKind() api.SinkErrorKind { return e.classify().kind }
