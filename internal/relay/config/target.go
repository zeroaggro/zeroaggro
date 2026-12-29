package config

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"

	"github.com/zeroaggro/zeroaggro/pkg/sink/telegram"
)

// Target fingerprints identify where a sink's messages go, so the relay
// can forget a sink's delivery state when its target changes under the
// same ID (store.RetainSinks). A fingerprint is the hex SHA-256 of a
// canonical string that never contains a secret:
//
//   - telegram: API base URL (or the default), the bot ID (the token's
//     numeric part before ":", which is public) and the chat. A token
//     rotation for the same bot keeps the messages.
//   - webhook: the URL. A secret rotation keeps the state.
//   - email: the sender and the sorted, lower-cased recipients. The SMTP
//     server and credentials are left out: threading depends only on
//     sender and recipients.
//   - ntfy: the server URL (trailing slashes dropped) and the topic. A
//     token change keeps the state.
//   - gotify: the server URL and a domain-separated SHA-256 of the app
//     token. The token selects the application, and through it the user
//     who receives the messages, so another token is another target.
//   - pushover: a domain-separated SHA-256 of the user key, and the device.
//     An API token change keeps the state.
//   - home_assistant: the normalized WebSocket URL of the instance
//     (haclient.Settings.WebSocketURL). The notifications live in that
//     instance, so a token rotation, a switch between a collector
//     reference and the sink's own connection to the same URL, or a
//     changed notify_service keeps the state.
//
// A hashed secret enters the string only as its tagged digest
// (secretDigest), never itself.

// targetFingerprint hashes the parts of a target, joined by NUL.
func targetFingerprint(parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:])
}

// telegramTargetParts are the parts of one chat of the bot of token at
// apiBaseURL ("" = telegram.DefaultBaseURL). The URL is normalized as
// telegram.NewClient does (trailing slashes dropped), so spelling the same
// endpoint differently does not count as a new target.
func telegramTargetParts(token Secret, apiBaseURL string, chatID int64) []string {
	apiBaseURL = strings.TrimRight(apiBaseURL, "/")
	if apiBaseURL == "" {
		apiBaseURL = telegram.DefaultBaseURL
	}
	botID, _, ok := strings.Cut(token.Reveal(), ":")
	if !ok {
		botID = "" // never hash a token without the public bot ID part
	}
	return []string{"telegram", apiBaseURL, botID, strconv.FormatInt(chatID, 10)}
}

// Digest tags separate a target's secret digest from every other hash of
// the same secret. Changing one changes every fingerprint of its kind.
const (
	pushoverUserTag = "zeroaggro/pushover-user-key/v1"
	gotifyTokenTag  = "zeroaggro/gotify-app-token/v1"
)

// secretDigest is the hex SHA-256 of tag, NUL and the secret: it tells
// secrets apart without holding one. The secrets hashed here (Pushover
// user keys, Gotify app tokens) are random enough not to be guessed back.
func secretDigest(tag string, secret Secret) string {
	h := sha256.Sum256([]byte(tag + "\x00" + secret.Reveal()))
	return hex.EncodeToString(h[:])
}

// ChatTarget is the target fingerprint of the legacy block's sink for chat.
func (t *Telegram) ChatTarget(chat int64) string {
	return targetFingerprint(telegramTargetParts(t.BotToken, t.APIBaseURL, chat)...)
}

// Target is the sink's target fingerprint (see targetFingerprint).
func (s Sink) Target() string {
	parts := s.targetParts()
	if parts == nil {
		return "" // config.Parse guarantees one kind
	}
	return targetFingerprint(parts...)
}

// targetParts are the secret-free parts Target hashes, the kind first.
func (s Sink) targetParts() []string {
	switch {
	case s.Webhook != nil:
		return []string{string(SinkWebhook), s.Webhook.URL}
	case s.Email != nil:
		to := make([]string, len(s.Email.To))
		for i, r := range s.Email.To {
			to[i] = strings.ToLower(r)
		}
		slices.Sort(to)
		return append([]string{string(SinkEmail), s.Email.SMTP.From}, to...)
	case s.Telegram != nil:
		return telegramTargetParts(s.Telegram.BotToken, s.Telegram.APIBaseURL, s.Telegram.ChatID)
	case s.Ntfy != nil:
		return []string{string(SinkNtfy), strings.TrimRight(s.Ntfy.ServerURL, "/"), s.Ntfy.Topic}
	case s.Gotify != nil:
		return []string{string(SinkGotify), strings.TrimRight(s.Gotify.ServerURL, "/"), secretDigest(gotifyTokenTag, s.Gotify.AppToken)}
	case s.Pushover != nil:
		return []string{string(SinkPushover), secretDigest(pushoverUserTag, s.Pushover.UserKey), s.Pushover.Device}
	case s.HomeAssistant != nil:
		return []string{string(SinkHomeAssistant), s.HomeAssistant.Conn.WebSocketURL()}
	}
	return nil
}
