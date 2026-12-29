// Package discord implements sink.Sink on Discord, through a channel
// webhook or as a bot user, on the edit-in-place engine of package chat.
//
// # Model
//
// A Config names one channel: a Webhook (ID and token, parsed from the
// webhook URL with ParseWebhookURL) or a Bot (bot token and channel ID).
// New returns a *chat.Sink; the edit, re-post, remove and rollback rules
// are the engine's (see package chat). A sink.MessageID is the message's
// snowflake in canonical decimal form; anything else is rejected, without a
// request, with an error wrapping sink.ErrInvalidMessageID. The package
// keeps no state about messages.
//
// Every request goes to Options.BaseURL (default
// https://discord.com/api/v10). A webhook URL only supplies the webhook ID
// and token, so the user never chooses the host a request goes to.
// Redirects are never followed.
//
// # Calls
//
// Webhook mode:
//
//   - post:   POST   {base}/webhooks/{id}/{token}?wait=true
//   - edit:   PATCH  {base}/webhooks/{id}/{token}/messages/{message}
//   - delete: DELETE {base}/webhooks/{id}/{token}/messages/{message}
//
// Bot mode, with "Authorization: Bot <token>":
//
//   - post:   POST   {base}/channels/{channel}/messages
//   - edit:   PATCH  {base}/channels/{channel}/messages/{message}
//   - delete: DELETE {base}/channels/{channel}/messages/{message}
//
// Every request sends User-Agent UserAgent. A silent post carries the
// SUPPRESS_NOTIFICATIONS flag (Discord's "@silent"); a loud one does not.
// Edits never notify. Every post and edit carries SUPPRESS_EMBEDS (no link
// previews) and allowed_mentions {"parse": []}, so no text in an issue can
// ping a user, a role, @everyone or @here.
//
// # Limits
//
// Message content is limited to 2000 characters; the detail is cut to fit.
// Discord limits a webhook to about 5 requests per 2 seconds and a channel
// to about 30 messages per minute. There is no local limiter: a 429 is
// returned as rate-limited with Discord's hold (the JSON retry_after, or
// the Retry-After header), and the callers' per-sink hold honours it.
// Discord has no age limit for editing or deleting a single message (the
// 14-day limit applies to bulk deletes only), so Refresh never rotates.
//
// # Errors
//
// A non-2xx answer is an *APIError (status, Discord's JSON code, the 429
// hold); a failed round trip is an unexported transport error. Both
// classify themselves for the shared helpers in package sink and for
// sink.ErrorKindOf:
//
//   - 429: rate_limited, unavailable, with the hold.
//   - 5xx (a proxy's 502 included), 408, a 2xx reply that is not a
//     message, transport failures: unavailable.
//   - 401; 403 with code 50001 (missing access) or 50013 (missing
//     permissions): auth_failed, target gone.
//   - 404 with code 10015 (unknown webhook) or 10003 (unknown channel):
//     not_found, target gone.
//   - 404 with code 10008 (unknown message): not_found, wraps
//     chat.ErrMessageGone.
//   - Any other 403 on an edit or delete (e.g. a message by another
//     author): auth_failed, wraps chat.ErrRefused.
//   - Any other 3xx or 4xx: rejected, permanent.
//
// No error contains a token, the webhook URL or its path, or Discord's
// response text: an *APIError keeps only numbers.
//
// # Formatting
//
// Content is Discord markdown. Every dynamic value is backslash-escaped
// (markdown, "@", "<" and ":"), so it shows as typed and forms no mention,
// link or timestamp. A message shows the severity marker and the title in
// bold, the detail, and a footer with the source ID, route tags, a
// relative first-seen time and an "Open" link. The issue's link is left
// out if it is too long to fit (over 500 characters) rather than cut.
package discord
