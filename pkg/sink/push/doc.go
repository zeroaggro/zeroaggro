// Package push holds what the HTTP sink kinds (ntfy, Gotify, Pushover,
// webhook, and later chat services) share: one way to send a request, one
// way to classify a failure, plain-text formatting and priority mapping.
//
// # Requests
//
// Client sends every request of a sink through the caller's *http.Client
// (NoRedirects makes a copy that never follows a redirect), bounds it with
// a timeout (RequestTimeout by default) and reads at most
// DefaultMaxResponseBytes of the answer (Response.Truncated marks a cut
// body, which DecodeJSON refuses). Do returns the answer of a failed
// status too, so the caller can read the body and refine the error (Kind,
// RetryAfter); a 2xx whose body is not what the service promises becomes
// Client.Unexpected. Request bodies are JSON or a form. ParseServerURL
// checks a configured base URL (https, or http where allowed; no
// userinfo, query, fragment or dot segments).
//
// # Text and priorities
//
// Format renders an issue's notification (Opened, Escalated, Resolved) as
// plain text within a service's Limits (title runes, message runes or
// bytes); TestText is the test notification. OneLine, Block, ClampRunes,
// ClampBytes and SeverityLabel are its building blocks, also used by the
// email sink. Priorities maps a severity to a priority number; each kind
// gives its range to Validate.
//
// Package pushtest holds a recording fake server for the kinds' tests.
//
// # Errors
//
// HTTPError is the one error type of a failed HTTP request. It classifies
// itself for the helpers in package sink (IsPermanent, IsUnavailable,
// IsRateLimited, RetryAfter, IsTargetGone) and for sink.ErrorKindOf:
//
//   - The status maps to a kind (StatusKind): 401/403 auth_failed, 404/410
//     not_found, 408 timeout, 429 rate_limited, 425/5xx server_error, any
//     other 3xx/4xx rejected. 408, 425, 429 and 5xx are temporary; every
//     other failed status is permanent.
//   - Kind, when set, wins over the status, for services whose body says
//     more than the status (Slack's HTTP 200 "ok": false, Pushover's
//     "token": "invalid"). Permanence follows the kind: auth_failed,
//     not_found, rejected, invalid_config, blocked_address and tls_error
//     are permanent; rate_limited, server_error, timeout and unreachable
//     are not. Only rate_limited is rate limited; auth_failed and
//     not_found are target-gone.
//   - RetryAfter is the hold: from a 429's Retry-After header
//     (ParseRetryAfter), or set by the caller from the body (Seconds for
//     float seconds). RetryDelay caps it at MaxRetryAfter.
//   - A transport failure (StatusCode 0) lets its cause decide: a cause
//     that reports IsPermanent() (the cloud's blocked address) or a
//     certificate that does not verify is permanent, everything else
//     temporary.
//   - ErrUnexpectedResponse marks a 2xx whose body is not what the
//     service promises: server_error, temporary.
//
// No error text contains a URL path or query, a header, a token, a
// request body or a response body: only the service, the operation, the
// status, the kind and the transport cause without its URL. A transport
// cause may name the dialed host and port (a DNS failure, a refused
// connection, a certificate for another host).
package push
