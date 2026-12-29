package slack

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"strings"
)

// WebhookHost is the only host an incoming webhook URL may name.
const WebhookHost = "hooks.slack.com"

// Length bounds of the IDs and secrets this package accepts.
const (
	maxTokenLen     = 255
	maxChannelIDLen = 32
	maxHookIDLen    = 32
	maxSecretLen    = 64
)

// botTokenPrefix starts every bot token.
const botTokenPrefix = "xoxb-"

// rotatingTokenPrefix starts a bot token with token rotation enabled. Slack
// documents it as a normal access token that expires after 12 hours and must
// be renewed with a refresh token; a Sink cannot renew it, so it is refused
// with its own error rather than accepted and dead by the next day.
const rotatingTokenPrefix = "xoxe.xoxb-"

// Config says where a Sink posts: exactly one of Bot and Webhook is set.
type Config struct {
	// Bot posts as a Slack app's bot user into one channel, on the
	// edit-in-place engine (package chat).
	Bot *Bot
	// Webhook posts through an incoming webhook, which can only post (see
	// "Incoming webhook" in the package doc).
	Webhook *WebhookPath
}

// Bot is a bot token and the channel it posts into. Its String hides the
// token, so printing a Bot never leaks it.
type Bot struct {
	// Token is the bot token ("xoxb-…"), sent as "Authorization: Bearer".
	Token string
	// ChannelID is the channel's ID (C…, G… or D…), never a "#name".
	ChannelID string
}

// WebhookPath is the path of an incoming webhook URL,
// /services/{Team}/{Hook}/{Secret}. Its String hides the secret.
type WebhookPath struct {
	// Team is the workspace ID ("T…").
	Team string
	// Hook is the webhook's ID ("B…").
	Hook string
	// Secret is the webhook's secret last segment.
	Secret string
}

func (b Bot) String() string           { return "slack bot in channel " + b.ChannelID }
func (b Bot) GoString() string         { return b.String() }
func (w WebhookPath) String() string   { return "slack webhook " + w.Team + "/" + w.Hook }
func (w WebhookPath) GoString() string { return w.String() }

// redacted replaces a secret in JSON and log output.
const redacted = "[redacted]"

// LogValue implements slog.LogValuer: the channel, never the token.
func (b Bot) LogValue() slog.Value {
	return slog.GroupValue(slog.String("channel_id", b.ChannelID), slog.String("token", redacted))
}

// MarshalJSON hides the token, so encoding a Bot (or a log line that does)
// never leaks it. A Bot is never stored through it: callers keep the token
// in their own types.
func (b Bot) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ChannelID string `json:"channel_id"`
		Token     string `json:"token"`
	}{b.ChannelID, redacted})
}

// LogValue implements slog.LogValuer: the team and hook IDs, never the
// secret.
func (w WebhookPath) LogValue() slog.Value {
	return slog.GroupValue(slog.String("team", w.Team), slog.String("hook", w.Hook), slog.String("secret", redacted))
}

// MarshalJSON hides the secret, like Bot's.
func (w WebhookPath) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Team   string `json:"team"`
		Hook   string `json:"hook"`
		Secret string `json:"secret"`
	}{w.Team, w.Hook, redacted})
}

// LogValue implements slog.LogValuer through the set target's LogValue.
func (cfg Config) LogValue() slog.Value {
	var as []slog.Attr
	if cfg.Bot != nil {
		as = append(as, slog.Any("bot", cfg.Bot.LogValue()))
	}
	if cfg.Webhook != nil {
		as = append(as, slog.Any("webhook", cfg.Webhook.LogValue()))
	}
	return slog.GroupValue(as...)
}

// Validate checks cfg. Its errors never contain a token, a secret or a
// webhook path.
func (cfg Config) Validate() error {
	switch {
	case cfg.Bot != nil && cfg.Webhook != nil:
		return errors.New("slack: set either a bot or a webhook, not both")
	case cfg.Bot != nil:
		if strings.HasPrefix(cfg.Bot.Token, rotatingTokenPrefix) {
			return errors.New(`slack: bot tokens with token rotation ("xoxe.xoxb-") expire after 12 hours and are not supported; turn token rotation off and use the "xoxb-" token`)
		}
		if !validBotToken(cfg.Bot.Token) {
			return errors.New(`slack: bot token is missing or malformed (it starts with "xoxb-")`)
		}
		if !validChannelID(cfg.Bot.ChannelID) {
			return errors.New("slack: channel ID must be a Slack channel ID such as C0123ABCD45, not a #name")
		}
	case cfg.Webhook != nil:
		if !cfg.Webhook.valid() {
			return errWebhookURL
		}
	default:
		return errors.New("slack: a bot or a webhook is required")
	}
	return nil
}

func (w WebhookPath) valid() bool {
	return validHookID(w.Team, 'T') && validHookID(w.Hook, 'B') && validSecret(w.Secret)
}

// errWebhookURL never quotes the URL or its path: the path holds the
// secret.
// Only hooks.slack.com is supported: GovSlack (hooks.slack-gov.com) is not.
var errWebhookURL = errors.New("slack: webhook URL must look like https://hooks.slack.com/services/T…/B…/<secret> (only hooks.slack.com is supported, not GovSlack)")

// ParseWebhookURL returns the path of an incoming webhook URL: https only;
// host hooks.slack.com, without port or user info; path
// /services/{T…}/{B…}/{secret}; no query or fragment. Requests never go to
// the URL's host (see Options.HooksBaseURL), so it only names the webhook.
// Errors never quote the URL, its path or the secret.
func ParseWebhookURL(raw string) (WebhookPath, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") ||
		!strings.EqualFold(u.Host, WebhookHost) || u.RawPath != "" {
		return WebhookPath{}, errWebhookURL
	}
	parts := strings.Split(u.Path, "/")
	// "", "services", team, hook, secret
	if len(parts) != 5 || parts[0] != "" || parts[1] != "services" {
		return WebhookPath{}, errWebhookURL
	}
	w := WebhookPath{Team: parts[2], Hook: parts[3], Secret: parts[4]}
	if !w.valid() {
		return WebhookPath{}, errWebhookURL
	}
	return w, nil
}

// validBotToken accepts "xoxb-" plus printable ASCII without spaces or
// control characters, so the token is a valid header value.
func validBotToken(s string) bool {
	if len(s) <= len(botTokenPrefix) || len(s) > maxTokenLen || !strings.HasPrefix(s, botTokenPrefix) {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] <= ' ' || s[i] > '~' {
			return false
		}
	}
	return true
}

// validChannelID accepts ^[CGD][A-Z0-9]{8,}$ (bounded).
func validChannelID(s string) bool {
	if len(s) < 9 || len(s) > maxChannelIDLen || (s[0] != 'C' && s[0] != 'G' && s[0] != 'D') {
		return false
	}
	return upperAlnum(s[1:])
}

// validHookID accepts prefix + [A-Z0-9]+ (bounded).
func validHookID(s string, prefix byte) bool {
	return len(s) >= 2 && len(s) <= maxHookIDLen && s[0] == prefix && upperAlnum(s[1:])
}

// validSecret accepts [A-Za-z0-9]{1,64}.
func validSecret(s string) bool {
	if len(s) < 1 || len(s) > maxSecretLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

func upperAlnum(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// validTS accepts a Slack message timestamp: ^\d{1,12}\.\d{1,9}$.
func validTS(s string) bool {
	sec, frac, ok := strings.Cut(s, ".")
	return ok && len(sec) >= 1 && len(sec) <= 12 && len(frac) >= 1 && len(frac) <= 9 &&
		allDigits(sec) && allDigits(frac)
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
