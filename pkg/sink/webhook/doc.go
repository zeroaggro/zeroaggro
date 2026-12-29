// Package webhook implements sink.Sink as signed HTTP POSTs of a JSON
// payload (schema v1, specified in docs/webhook-schema.md).
//
// # Model
//
// A Sink posts to exactly one URL with one secret. It keeps no state: a
// sink.MessageID is a deterministic "wh:" ID derived from the issue ID and
// its first_seen_at (one per occurrence), so the caller's stored ID is only
// a marker that the occurrence was announced. A webhook cannot change or
// remove what it sent, so every lifecycle step is a new request:
//
//   - Open posts issue.opened (notify as given).
//   - Update posts issue.escalated if notify is set, else issue.updated.
//   - Resolve posts issue.resolved for a real resolve. A withdrawal
//     (sink.Withdrawn: the issue is still open but no longer routed to this
//     sink) posts nothing and returns nil.
//   - Refresh posts nothing and returns msg unchanged.
//   - SendTest posts sink.test with a fixed synthetic issue.
//
// Update and Resolve reject a msg that is not a well-formed "wh:" ID with
// an error wrapping sink.ErrInvalidMessageID, before any request.
//
// # Transport
//
// The caller injects the *http.Client (the cloud passes its SSRF-guarded
// client, the relay a LAN client). The sink uses a shallow copy that never
// follows redirects: a 3xx is a permanent error and its Location is never
// followed or logged. The sink sets no proxy; the client's transport
// decides. Each request is bounded by RequestTimeout. Only an https URL is
// accepted, unless Options.AllowPlainHTTP allows plain http for the host.
//
// # Errors
//
// Failed requests return *Error, which classifies itself for the shared
// helpers in package sink: 2xx is success (at most 4 KiB of the body is
// read, never logged); 429 is unavailable and rate limited, with
// Retry-After (seconds or an HTTP date, capped at MaxRetryAfter) as the
// hold; 408, 425, 5xx and transport failures (including timeouts) are
// unavailable; every other status, a 3xx, and a TLS certificate that does
// not verify are permanent. 401, 403, 404 and 410 are also IsTargetGone:
// the receiver refuses this endpoint or secret as a whole, so every further
// request would fail the same way. A client error that reports
// IsPermanent() (e.g. the cloud's blocked-address error) stays permanent.
// No error text contains the URL's path or query, the secret or the
// response body.
package webhook
