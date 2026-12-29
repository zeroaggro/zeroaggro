// Package matrix implements sink.Sink on a Matrix room, through the
// client-server API v3 as one user, on the edit-in-place engine of package
// chat.
//
// # Model
//
// A Config names one room (its ID, "!opaque:server", or "!hash" from room
// version 12 on; aliases are refused) on one homeserver, and the access
// token of a user who has joined it. New
// returns a *chat.Sink; the edit, re-post, remove and rollback rules are
// the engine's (see package chat). A sink.MessageID is the event ID of the
// message as the homeserver returned it ("$…", at most 255 bytes, no
// whitespace or control characters); anything else is rejected, without a
// request, with an error wrapping sink.ErrInvalidMessageID. The package
// keeps no state about messages.
//
// Config.HomeserverURL is the client-server base as given: https (http
// only with Options.AllowPlainHTTP), with an optional path prefix for a
// reverse proxy. There is no .well-known discovery, and redirects are never
// followed. The cloud reaches only public homeservers; a homeserver on a
// LAN (http, a private CA) is the relay's job.
//
// # Calls
//
// Every request is a PUT with "Authorization: Bearer <token>", a JSON body
// and User-Agent UserAgent. Room and event IDs are path-escaped.
//
//   - post:   PUT {hs}/_matrix/client/v3/rooms/{room}/send/m.room.message/{txn}
//   - edit:   PUT {hs}/_matrix/client/v3/rooms/{room}/send/m.room.message/{txn}
//   - delete: PUT {hs}/_matrix/client/v3/rooms/{room}/redact/{event}/{txn}
//
// {txn} is 18 random bytes (crypto/rand, base64url), new for every
// request. No request is retried within a call, so the homeserver's
// per-transaction idempotency is not used and no state is kept.
//
// A loud post is an m.text message; a silent one is an m.notice, which the
// default push rule .m.rule.suppress_notices keeps from notifying. A user
// who changed that rule gets notified for notices too.
//
// # Edits and redactions
//
// An edit is a new event with "m.relates_to": {"rel_type": "m.replace",
// "event_id": <original>}, the full new text in "m.new_content", and a
// "* "-prefixed fallback for clients without edit support. It always
// refers to the original event, never to an earlier edit, so the stored
// message ID never changes on an edit. Edits never notify (default push
// rule .m.rule.suppress_edits).
//
// The new content of every edit is an m.notice, even when the original was
// a loud m.text. The spec's validity rules for a replacement constrain the
// event type, room, sender and relation, not the msgtype, and clients
// render the edited message from m.new_content alike. Encoding the
// original msgtype in the message ID instead would make the stored ID
// carry state and tie every edit to it, for no visible gain.
//
// A resolve or withdrawal redacts the original event, without a reason (a
// withdrawal is not a resolve). The edit events are not tracked or
// redacted: the spec (v1.7+, "Redactions of the original event") has
// servers and clients hide the replacements of a redacted event, and
// Synapse and Element do. Synapse answers 200 for a redaction of an event
// that is already redacted. It generally accepts edits and redactions of event
// IDs it does not know, because federation may deliver the event later, so
// chat.ErrMessageGone is rare: a message a user redacted by hand is then
// edited invisibly until the issue resolves.
//
// Redacting the original does not redact its edit events: the spec only
// has clients hide them. Every edit's text therefore stays in the room's
// history on the homeserver (readable through the API or by a client that
// ignores the rule), after a resolve and after account deletion alike.
// Clients show nothing of it.
//
// # Limits
//
// An event is limited to 65 536 bytes. The JSON-encoded content is kept at
// or under MaxContentBytes (60 000), measured on the bytes sent; an edit
// carries the text twice (fallback and m.new_content), and the detail is
// cut to fit. Rate limits are per user on the homeserver. There is no local
// limiter: a 429 is returned as rate-limited with the homeserver's hold
// (Retry-After first, as of spec v1.10, else the deprecated
// retry_after_ms; capped at MaxRetryAfter), and the callers' per-sink hold
// honours it. Matrix has no age limit for edits or redactions, so Refresh
// never rotates.
//
// Events are sent unencrypted. In an end-to-end encrypted room they still
// arrive, but clients mark them as not encrypted; use an unencrypted room.
//
// # Errors
//
// A non-2xx answer is an *APIError (status, the errcode if it matches
// ^M_[A-Z_]{1,64}$, the 429 hold; the "error" text is dropped); a failed
// round trip is an unexported transport error. Both classify themselves
// for the shared helpers in package sink and for sink.ErrorKindOf:
//
//   - 429 (M_LIMIT_EXCEEDED): rate_limited, unavailable, with the hold.
//   - 5xx, 408, a 2xx reply without a valid event ID, transport failures:
//     unavailable.
//   - 401 (M_UNKNOWN_TOKEN, M_MISSING_TOKEN): auth_failed, target gone.
//   - 403 on a post (M_FORBIDDEN: not joined, banned, no power to send):
//     auth_failed, target gone.
//   - 404 M_NOT_FOUND on a post (unknown room): not_found, target gone.
//   - 403 on an edit or redaction (power levels forbid it for this event):
//     auth_failed, wraps chat.ErrRefused.
//   - 404 M_NOT_FOUND on an edit or redaction: not_found, wraps
//     chat.ErrMessageGone.
//   - Any other 3xx or 4xx (413 M_TOO_LARGE, 400 M_BAD_JSON,
//     M_NOT_JSON, M_INVALID_PARAM, ...): permanent; 404 not_found, the
//     rest rejected.
//
// No error contains the access token, the homeserver URL or the
// homeserver's error text.
//
// # Formatting
//
// Every event carries a plain body and an org.matrix.custom.html
// formatted_body. Every dynamic value is HTML-escaped (& < > " '), and the
// only markup is <b>, <br>, <code>, <del> and <a href> (http and https
// only, attribute-escaped). A message shows the severity marker and the
// title in bold, the detail, and a footer with the source ID, route tags,
// the first-seen time (UTC) and an "Open" link; the shared wording comes
// from package chat.
//
// Every event carries an empty "m.mentions": {}, so it mentions no one:
// since spec v1.7 the legacy push rules that match the body (@room, the
// user's display name or user name) do not apply to an event with
// m.mentions. For a server that still applies the legacy @room rule, a word
// joiner (U+2060) is inserted after the "@" of every "@room" in issue
// text, and a link holding "@room" is left out of the plain body.
package matrix
