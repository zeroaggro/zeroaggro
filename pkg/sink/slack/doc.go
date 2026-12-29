// Package slack implements sink.Sink and sink.Tester on Slack, as a bot
// user on the edit-in-place engine of package chat, or through an incoming
// webhook that can only post.
//
// # Model
//
// A Config names one target: a Bot (bot token and channel ID) or a
// WebhookPath (team, hook and secret, parsed from the webhook URL with
// ParseWebhookURL). New returns a Sink for either.
//
// Bot mode shows each standing issue as one message and removes it when
// the issue resolves; the edit, re-post, remove and rollback rules are the
// engine's (see package chat). A sink.MessageID is the message's ts
// (^\d{1,12}\.\d{1,9}$); anything else is rejected, without a request, with
// an error wrapping sink.ErrInvalidMessageID.
//
// Incoming webhook mode posts and nothing else (see "Incoming webhook").
//
// Bot requests go to Options.APIBaseURL (default https://slack.com/api),
// webhook posts to Options.HooksBaseURL (default https://hooks.slack.com).
// A webhook URL only supplies its path, so the user never chooses the host
// a request goes to. Redirects are never followed. The package keeps no
// state about messages.
//
// # Calls
//
// Bot mode, each a POST of JSON (Content-Type "application/json;
// charset=utf-8") with "Authorization: Bearer <token>":
//
//   - post:   {api}/chat.postMessage {channel, text, blocks, parse: "none", link_names: false, unfurl_links: false, unfurl_media: false}
//   - edit:   {api}/chat.update {channel, ts, text, blocks, parse: "none", link_names: false}
//   - delete: {api}/chat.delete {channel, ts}
//
// parse and link_names are always sent: chat.update resets an omitted
// parse to "client" (unlike chat.postMessage), and chat.postMessage links
// bare URLs unless parse is "none". An edit sends both text and blocks, so
// the old content is replaced in full.
//
// Slack cannot post silently: every post follows the channel's
// notification settings, so the engine's loud flag is ignored. Edits never
// notify, so an escalation still re-posts and deletes the old message (the
// engine's rule), and it surfaces as a new message.
//
// Every request sends User-Agent UserAgent.
//
// # Incoming webhook
//
// POST {hooks}/services/{T…}/{B…}/{secret} with JSON {text, blocks,
// unfurl_links: false, unfurl_media: false}. Slack documents only text,
// blocks and thread_ts for incoming webhooks, not parse or link_names, so
// neither is sent: the blocks are never parsed (see "Formatting"), and the
// fallback text is escaped. The unfurl flags are undocumented for webhooks
// but harmless if ignored; they keep previews off, as in bot mode. Slack answers
// "ok" as plain text. A webhook cannot edit or delete what it posted, and
// it returns no message ID, so this mode cannot mirror the standing set:
// the channel keeps its history, and every message stays. It is a feed:
//
//   - Open posts the issue and returns the constant ID Posted.
//   - Update makes no call, unless notify is set (an escalation): then it
//     posts the issue again, as a new message.
//   - Refresh makes no call.
//   - Resolve posts a short "resolved" notice for a real resolve, and makes
//     no call for a withdrawal (sink.Withdrawn): the issue did not resolve.
//   - SendTest posts the test message.
//
// Any ID other than Posted wraps sink.ErrInvalidMessageID.
//
// # Limits
//
// A message's text is limited to 4000 characters (msg_too_long); the
// detail is cut to fit. Slack does not say how it counts, so this package
// counts UTF-16 code units of the text as sent (see MaxTextLen), which is
// never less than any other count. The Block Kit reference documents no
// length limit for a rich_text block or its elements (only block_id, which
// is not sent, and 50 blocks per message; one is sent), so the block's
// characters are held to the same 4000 units, and its detail cut on its own.
//
// Slack allows chat.postMessage about 1 message per second per channel,
// with short bursts; chat.update and chat.delete are Tier 3 methods, about
// 50 calls per minute; an incoming webhook about 1 post per second. There
// is no local limiter: a 429 (or a rate-limit error string) is returned as
// rate-limited with Slack's Retry-After hold, and the callers' per-sink
// hold honours it. Slack documents no age limit for editing or deleting a
// bot's message (a workspace's edit window answers edit_window_closed,
// handled as a refusal), so Refresh never rotates.
//
// # Errors
//
// Slack answers most Web API refusals with HTTP 200 and {"ok": false,
// "error": "…"}. Every refusal or failure Slack answers is an *APIError
// (call, status, error string, 429 hold); a failed round trip is an
// unexported transport error. Both classify themselves for the shared
// helpers in package sink and for sink.ErrorKindOf.
//
// Bot mode, by error string, then status (the error tables of
// chat.postMessage, chat.update and chat.delete):
//
//   - invalid_auth, not_authed, account_inactive, token_revoked,
//     token_expired, missing_scope, no_permission, team_access_not_granted,
//     ekm_access_denied, not_in_channel, access_denied, accesslimited,
//     not_allowed_token_type, enterprise_is_restricted,
//     two_factor_setup_required, app_access_restricted,
//     messages_tab_disabled, restricted_action,
//     restricted_action_read_only_channel,
//     restricted_action_thread_only_channel: auth_failed, target gone.
//   - channel_not_found, is_archived, is_inactive, invalid_channel_id,
//     team_not_found: not_found, target gone.
//   - message_not_found (edit, delete): not_found, wraps
//     chat.ErrMessageGone.
//   - cant_update_message, edit_window_closed, cant_delete_message,
//     block_mismatch (edit, delete): rejected, wraps chat.ErrRefused.
//   - ratelimited, rate_limited, message_limit_exceeded, HTTP 429:
//     rate_limited, unavailable, with the Retry-After hold if Slack sent
//     one.
//   - internal_error, fatal_error, service_unavailable, request_timeout,
//     team_added_to_org, org_login_required (an Enterprise migration),
//     update_failed, external_channel_migrating, HTTP 5xx, and an
//     unreadable reply (not JSON, no "ok", or no valid ts on a post):
//     server_error, unavailable. HTTP 408: timeout, unavailable.
//   - msg_too_long, invalid_blocks, no_text, invalid_arguments, any other
//     error string, and any other status (a redirect, a wrong base path):
//     rejected, permanent.
//
// Incoming webhook mode, by Slack's plain-text error string first, then by
// status (Slack does not pin each string to a status):
//
//   - invalid_token, user_not_found (the hook's creator is gone),
//     team_disabled, action_prohibited, posting_to_general_channel_denied:
//     auth_failed, target gone.
//   - no_service, no_service_id, no_team, no_active_hooks,
//     channel_not_found, channel_is_archived: not_found, target gone.
//   - invalid_payload, too_many_attachments, no_text: rejected, permanent.
//   - Otherwise by status: 401, 403: auth_failed, target gone; 404, 410:
//     not_found, target gone; 429: rate_limited, unavailable, with the
//     hold; 5xx: server_error, unavailable; 408: timeout, unavailable; any
//     other 3xx or 4xx: rejected, permanent.
//
// An error keeps Slack's error string only if it matches ^[a-z_]{1,64}$.
// No error contains a token, the webhook URL, its path or secret, or any
// other response text.
//
// # Formatting
//
// A message is one rich_text block with one rich_text_section, plus the
// top-level text as its fallback. The block's text elements are literal:
// Slack parses no mrkdwn, mentions, links or entities in them, so issue
// text such as "<!channel>", "<@U1>", "*b*", "<https://evil|x>" or "@here"
// shows as typed, and copies as typed. The block shows:
//
//   - the severity marker and the title in bold (a short card strikes the
//     title through instead);
//   - the detail;
//   - a footer with the source ID, the route tags, a date element for the
//     first-seen time (every reader sees it in their own time zone, with
//     the absolute UTC time as its fallback), and an "Open" link element
//     (left out if the URL is over 500 characters).
//
// The fallback text is what notifications and clients without block
// support show: the same card as plain text, without the link, the time in
// UTC, and "&", "<" and ">" escaped as &amp;, &lt; and &gt; (Slack's only
// escapes), so no <!channel>, <!here>, <@U…>, <#C…> or <url|text> can form
// in it.
//
// Incoming webhooks accept the same blocks, so webhook posts and the
// resolved notice look the same.
//
// # Configs
//
// Bot and WebhookPath hide their secret from fmt (String, GoString), slog
// (LogValue) and encoding/json (MarshalJSON, "[redacted]"), and so does a
// Config holding them. Only bot tokens starting with "xoxb-" are accepted: a
// rotating token ("xoxe.xoxb-") expires after 12 hours and a Sink cannot
// renew it. Only hooks.slack.com webhooks are accepted, not GovSlack.
package slack
