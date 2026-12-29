// Package chat implements sink.Sink and sink.Tester for chat platforms that
// can post, edit and delete a message (Discord, Slack, Matrix). It owns the
// edit-in-place rules; a platform package supplies only the four calls of
// Platform and renders a Message in its own markup.
//
// # Model
//
// A Sink shows each standing issue as one message in one channel or room
// and removes it when the issue resolves. A sink.MessageID is the
// platform's message ID, which the platform parses strictly (ParseID). The
// package keeps no state about messages: the caller owns the mapping from
// issue to message (see sink.Sink).
//
// # Calls
//
//   - Open posts a message, loud if notify is set.
//   - Update edits the message in place unless notify is set. No supported
//     platform notifies on an edit, so an escalation posts a new loud
//     message and then removes the old one. If the message to edit is gone
//     (ErrMessageGone), a fresh silent message replaces it. If the platform
//     refuses the edit for good (ErrRefused, or any other permanent error
//     that is not a refusal of the whole target), the message is replaced
//     silently. A refusal of the whole target (sink.IsTargetGone: revoked
//     token, no access, deleted channel) is returned as is: a replacement
//     would be refused the same way, and the caller must learn that the
//     target is gone.
//   - Refresh makes no call. Discord, Slack and Matrix have no age limit on
//     editing or deleting a single message (Discord's 14-day limit applies
//     to bulk deletes only), so nothing ever needs rotating, unlike
//     Telegram's 48-hour delete limit.
//   - Resolve deletes the message, for a real resolve and a withdrawal
//     (sink.Withdrawn) alike: either way the issue no longer belongs in the
//     channel. A message that is already gone counts as deleted. If the
//     platform refuses the delete for good (ErrRefused, or a permanent error
//     that is not a refusal of the whole target), the message is edited to
//     a "resolved" rendering instead. If that edit is refused for good as
//     well, its permanent error is returned, so the caller gives up on the
//     message as on any other refusal (Telegram does the same). Temporary
//     failures (429, 5xx, network) and refusals of the whole target are
//     returned.
//   - SendTest posts a loud test message tied to no issue. It is not
//     tracked: it stays until someone deletes it.
//
// Removing the old message after a re-post (Update with notify, or a
// refused edit) follows the Resolve rules, except that the fallback edit
// says the message moved to a newer one.
//
// # Rollback
//
// sink.Sink requires that a failed call leaves no new message live. If the
// old message cannot be removed because of a temporary error, the new
// message is deleted again and the error is returned, so the caller keeps
// the old ID and retries. The rollback runs even if ctx was cancelled
// (bounded by 10 seconds). If that rollback delete fails too, the new ID is
// returned with a nil error: the old message is left untracked either way,
// but tracking the new one keeps a retry from posting (and, on escalation,
// loudly alerting) yet another copy. If removal fails permanently (the
// platform refuses the delete and the fallback edit as well), the new ID is
// returned with a nil error too: retrying could never succeed.
//
// One case cannot be prevented: if the platform accepts a post but its
// reply is lost (timeout, dropped connection), the call returns an error
// while the new message is live and untracked.
//
// # Platform errors
//
// A Platform reports two message-level outcomes by wrapping a sentinel in
// the error it returns, next to its own classification methods (the
// sink.IsPermanent family), so errors.Is finds the sentinel and the sink
// helpers still classify the error:
//
//   - ErrMessageGone: the message to edit or delete does not exist (deleted
//     by a user, or never existed). It must not report IsTargetGone.
//   - ErrRefused: the platform refuses this edit or delete of this message
//     for good (no permission on it, an edit window that closed). It must
//     report IsPermanent, so a caller that receives it stops retrying.
//
// A Platform that has a "not modified" answer for an edit returns nil for
// it. Every other error is returned to the caller as is.
//
// # Rendering
//
// Message is a platform-neutral card. The engine renders nothing; each
// platform renders a Message with its own escaping and length limits. The
// shared wording (severity markers, "resolved", "moved to a newer message",
// the test text) lives here, so platforms do not copy it. Every string in
// a Message, Label's result included, is untrusted text the platform must
// escape.
package chat
