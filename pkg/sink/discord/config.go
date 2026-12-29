package discord

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
)

// webhookHosts are the hosts a Discord webhook URL may name.
var webhookHosts = []string{"discord.com", "discordapp.com", "ptb.discord.com", "canary.discord.com"}

// maxTokenLen bounds a webhook or bot token.
const maxTokenLen = 100

// maxBotTokenLen bounds a bot token (three base64url segments, about 72
// characters today).
const maxBotTokenLen = 200

// Config says where a Sink posts: exactly one of Webhook and Bot is set.
type Config struct {
	// Webhook posts through a channel webhook.
	Webhook *Webhook
	// Bot posts as a bot user into one channel.
	Bot *Bot
}

// Webhook is a channel webhook: the ID and token from its URL. Its String
// hides the token, so printing a Webhook never leaks it.
type Webhook struct {
	// ID is the webhook's snowflake.
	ID string
	// Token is the webhook's secret token.
	Token string
}

// Bot is a bot user posting into one channel. Its String hides the token.
type Bot struct {
	// Token is the bot token (sent as "Authorization: Bot <token>").
	Token string
	// ChannelID is the channel's snowflake.
	ChannelID string
}

func (w Webhook) String() string   { return "discord webhook " + w.ID }
func (w Webhook) GoString() string { return w.String() }
func (b Bot) String() string       { return "discord bot in channel " + b.ChannelID }
func (b Bot) GoString() string     { return b.String() }

// Validate checks cfg. Its errors never contain a token.
func (cfg Config) Validate() error {
	switch {
	case cfg.Webhook != nil && cfg.Bot != nil:
		return errors.New("discord: set either a webhook or a bot, not both")
	case cfg.Webhook != nil:
		if !validSnowflake(cfg.Webhook.ID) {
			return errors.New("discord: webhook ID must be a Discord snowflake")
		}
		if !validWebhookToken(cfg.Webhook.Token) {
			return errors.New("discord: webhook token is missing or malformed")
		}
	case cfg.Bot != nil:
		if !validBotToken(cfg.Bot.Token) {
			return errors.New("discord: bot token is missing or malformed")
		}
		if !validSnowflake(cfg.Bot.ChannelID) {
			return errors.New("discord: channel ID must be a Discord snowflake")
		}
	default:
		return errors.New("discord: a webhook or a bot is required")
	}
	return nil
}

// errWebhookURL never quotes the URL: its path holds the token.
var errWebhookURL = errors.New("discord: webhook URL must look like https://discord.com/api/webhooks/<id>/<token>")

// ParseWebhookURL returns the ID and token of a Discord webhook URL:
// https only; host discord.com, discordapp.com, ptb.discord.com or
// canary.discord.com, without port or user info; path
// /api/webhooks/{id}/{token} or /api/v{N}/webhooks/{id}/{token}; no query
// or fragment. Requests never go to the URL's host (see Options.BaseURL),
// so it only names the webhook. Errors never quote the URL or the token.
func ParseWebhookURL(raw string) (id, token string, err error) {
	u, perr := url.Parse(raw)
	if perr != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") ||
		u.Port() != "" || !knownHost(u.Host) || u.RawPath != "" {
		return "", "", errWebhookURL
	}
	parts := strings.Split(u.Path, "/")
	// "", "api", ["v10",] "webhooks", id, token
	if len(parts) == 6 && validAPIVersion(parts[2]) {
		parts = append(parts[:2], parts[3:]...)
	}
	if len(parts) != 5 || parts[0] != "" || parts[1] != "api" || parts[2] != "webhooks" ||
		!validSnowflake(parts[3]) || !validWebhookToken(parts[4]) {
		return "", "", errWebhookURL
	}
	return parts[3], parts[4], nil
}

func knownHost(h string) bool {
	for _, k := range webhookHosts {
		if strings.EqualFold(h, k) {
			return true
		}
	}
	return false
}

// validAPIVersion accepts "v" + 1 to 3 digits.
func validAPIVersion(s string) bool {
	n, ok := strings.CutPrefix(s, "v")
	return ok && len(n) >= 1 && len(n) <= 3 && allDigits(n)
}

// validSnowflake accepts a Discord snowflake in canonical decimal form: 1
// to 20 digits, no leading zero, within uint64.
func validSnowflake(s string) bool {
	if len(s) < 1 || len(s) > 20 || s[0] == '0' || !allDigits(s) {
		return false
	}
	_, err := strconv.ParseUint(s, 10, 64)
	return err == nil
}

// validWebhookToken accepts [A-Za-z0-9_-]{1,100}, so the token sits in a URL
// path without escaping.
func validWebhookToken(s string) bool {
	if len(s) < 1 || len(s) > maxTokenLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// validBotToken accepts printable ASCII without spaces, so the token is a
// valid header value.
func validBotToken(s string) bool {
	if len(s) < 1 || len(s) > maxBotTokenLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] <= ' ' || s[i] > '~' {
			return false
		}
	}
	return true
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
