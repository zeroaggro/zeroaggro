// Package telegram implements sink.Sink on the Telegram Bot API.
//
// # Model
//
// A Client holds the bot token and the HTTP transport. A Sink sends to
// exactly one chat; a caller that routes issues to several chats creates one
// Sink per chat (ChatIDsFor maps an issue's route tags to chats, and
// SinkName gives each chat a stable sink ID such as "telegram:-1001234").
// A sink.MessageID is the decimal Telegram message_id within that chat. The
// package keeps no state about messages: the caller owns the mapping from
// issue to message (see sink.Sink).
//
// # Calls
//
//   - Open sends a message (HTML parse mode, link previews off) with
//     disable_notification = !notify.
//   - Update edits the message in place unless notify is set. Edits never
//     notify in Telegram, so an escalation sends a new loud message and then
//     removes the old one. "Message is not modified" counts as success; if
//     the message to edit is gone, a fresh silent message replaces it. If
//     Telegram permanently refuses the edit (e.g. "message can't be
//     edited"), the message is replaced silently as in a rotation.
//   - Refresh rotates a message once it is RotateAfter old (default 44h):
//     it sends a silent copy and removes the old one. Telegram refuses
//     deleteMessage for messages older than 48 hours, so rotating before
//     that keeps every message deletable. Younger messages cost no HTTP call.
//   - Resolve deletes the message. A message that is already gone counts as
//     deleted. If Telegram refuses the delete permanently (e.g. the message
//     is older than 48 hours), the message is edited to a "resolved"
//     rendering instead. Temporary failures (429, 5xx, network) are returned
//     so the caller retries later.
//
// Removing the old message after a re-post (Update with notify, Refresh)
// follows the Resolve rules, except that the fallback edit says the message
// moved to a newer one.
//
// # Rollback
//
// sink.Sink requires that a failed call leaves no new message live. If the
// old message cannot be removed because of a temporary error, the new
// message is deleted again and the error is returned, so the caller keeps
// the old ID and retries. The rollback runs even if ctx was cancelled. If
// that rollback delete fails too, the new ID is returned with a nil error:
// the old message is left untracked either way, but tracking the new one
// keeps a retry from posting (and, on escalation, loudly alerting) yet
// another copy. If removal fails permanently (Telegram refuses the delete
// and the fallback edit as well), the new ID is returned with a nil error
// too: retrying could never succeed.
//
// One case cannot be prevented: if Telegram accepts a sendMessage but its
// reply is lost (timeout, dropped connection), the call returns an error
// while the new message is live and untracked.
//
// # Errors
//
// Bot API failures are returned as *APIError; Temporary reports whether a
// retry may succeed (only a genuine Telegram refusal is permanent; an
// unreadable or proxy response is temporary). Receivers classify any
// returned error with the shared helpers in package sink, which this
// package's errors implement: sink.IsPermanent (a genuine refusal),
// sink.IsUnavailable (transport failures, timeouts, 429, 5xx, proxy
// replies), sink.IsRateLimited (429), sink.RetryAfter (Telegram's
// flood-control delay) and sink.IsTargetGone (401, 403, chat gone). A stored message ID that does not parse is rejected,
// without an API call, with an error wrapping sink.ErrInvalidMessageID.
// No error returned by this package contains the bot token or the request
// URL. The token is never logged.
//
// # Formatting
//
// Messages use HTML parse mode; every dynamic value is escaped. A message
// shows a severity marker and the bold title, the detail, and a footer with
// the source ID, route tags and an "Open" link. Telegram limits a message to
// 4096 characters (UTF-16 code units after entity parsing); this package
// measures the escaped HTML instead, which is never shorter, and truncates
// the detail to fit. Any issue that passes protocol validation fits.
package telegram
