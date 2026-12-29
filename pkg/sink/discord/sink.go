package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/sink"
	"github.com/zeroaggro/zeroaggro/pkg/sink/chat"
)

const (
	// DefaultBaseURL is the Discord REST API every request goes to.
	DefaultBaseURL = "https://discord.com/api/v10"
	// UserAgent is every request's User-Agent, in the form Discord asks
	// bots for: "DiscordBot ($url, $version)".
	UserAgent = "DiscordBot (https://zeroaggro.com, 1)"
	// RequestTimeout bounds one request, response included.
	RequestTimeout = 10 * time.Second
)

// Message flags.
const (
	flagSuppressEmbeds        = 1 << 2  // no link previews
	flagSuppressNotifications = 1 << 12 // "@silent": no push or desktop alert
)

// maxResponseBytes caps how much of a response is read.
const maxResponseBytes = 64 << 10

// Options configures a Sink.
type Options struct {
	// HTTPClient sends the requests. Required. The sink uses a shallow
	// copy whose CheckRedirect refuses every redirect; everything else
	// (the transport, its proxy and dialer) is the client's.
	HTTPClient *http.Client
	// BaseURL is the API every request goes to; DefaultBaseURL if empty.
	// The user's webhook URL only supplies the webhook ID and token, so
	// the user never chooses the host. Operators override it for a proxy;
	// tests point it at a fake.
	BaseURL string
	// Timeout bounds one request; 0 = RequestTimeout.
	Timeout time.Duration
	// Now returns the current time (for an HTTP-date Retry-After);
	// time.Now if nil.
	Now func() time.Time
}

// New checks cfg and opts and returns a sink that shows issues in the
// webhook's or the bot's channel (see the package doc). It makes no
// request.
func New(cfg Config, opts Options) (*chat.Sink, error) {
	p, err := newPlatform(cfg, opts)
	if err != nil {
		return nil, err
	}
	return chat.New(p)
}

// ValidateBaseURL returns an error unless s can serve as Options.BaseURL:
// an absolute http(s) URL with a host and an optional path, and no user
// info, query or fragment (the client appends paths holding the webhook
// token to it). Configs check an override with it at load time.
func ValidateBaseURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(s, "#") {
		return errors.New("discord: base URL must be an absolute http(s) URL without user info, query or fragment")
	}
	return nil
}

// platform is the chat.Platform of one webhook or one bot channel.
type platform struct {
	client  *http.Client
	timeout time.Duration
	now     func() time.Time
	// postURL is the URL of new messages; msgURL + "/" + id names one.
	postURL string
	msgURL  string
	// auth is the Authorization header (bot mode), "" for a webhook.
	auth string
	// secrets are redacted from transport errors.
	secrets []string
}

var _ chat.Platform = (*platform)(nil)

func newPlatform(cfg Config, opts Options) (*platform, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if opts.HTTPClient == nil {
		return nil, errors.New("discord: HTTP client is required")
	}
	if opts.Timeout < 0 {
		return nil, errors.New("discord: timeout must not be negative")
	}
	base := opts.BaseURL
	if base == "" {
		base = DefaultBaseURL
	}
	if err := ValidateBaseURL(base); err != nil {
		return nil, err
	}
	base = strings.TrimRight(base, "/")
	client := *opts.HTTPClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	p := &platform{client: &client, timeout: opts.Timeout, now: opts.Now}
	if p.timeout == 0 {
		p.timeout = RequestTimeout
	}
	if p.now == nil {
		p.now = time.Now
	}
	if w := cfg.Webhook; w != nil {
		hook := base + "/webhooks/" + w.ID + "/" + w.Token
		p.postURL = hook + "?wait=true"
		p.msgURL = hook + "/messages"
		p.secrets = []string{w.Token}
	} else {
		ch := base + "/channels/" + cfg.Bot.ChannelID + "/messages"
		p.postURL, p.msgURL = ch, ch
		p.auth = "Bot " + cfg.Bot.Token
		p.secrets = []string{cfg.Bot.Token}
	}
	return p, nil
}

// messageBody is a create or edit message request.
type messageBody struct {
	Content         string          `json:"content"`
	AllowedMentions allowedMentions `json:"allowed_mentions"`
	Flags           int             `json:"flags"`
}

// allowedMentions with an empty Parse lets no mention ping anyone, even
// one that slipped through escaping.
type allowedMentions struct {
	Parse []string `json:"parse"`
}

// messageReply is the part of a message object this package reads.
type messageReply struct {
	ID string `json:"id"`
}

func newBody(m chat.Message, flags int) messageBody {
	return messageBody{Content: render(m), AllowedMentions: allowedMentions{Parse: []string{}}, Flags: flags}
}

// Post implements chat.Platform. A silent post carries the
// SUPPRESS_NOTIFICATIONS flag.
func (p *platform) Post(ctx context.Context, m chat.Message, loud bool) (sink.MessageID, error) {
	flags := flagSuppressEmbeds
	if !loud {
		flags |= flagSuppressNotifications
	}
	var r messageReply
	if err := p.do(ctx, OpPost, http.MethodPost, p.postURL, newBody(m, flags), &r); err != nil {
		return "", err
	}
	if !validSnowflake(r.ID) {
		return "", &APIError{Op: OpPost, Status: http.StatusOK, Unreadable: true}
	}
	return sink.MessageID(r.ID), nil
}

// Edit implements chat.Platform. Edits never notify in Discord.
func (p *platform) Edit(ctx context.Context, id sink.MessageID, m chat.Message) error {
	if err := p.ParseID(id); err != nil {
		return err
	}
	return p.do(ctx, OpEdit, http.MethodPatch, p.msgURL+"/"+string(id), newBody(m, flagSuppressEmbeds), nil)
}

// Delete implements chat.Platform.
func (p *platform) Delete(ctx context.Context, id sink.MessageID) error {
	if err := p.ParseID(id); err != nil {
		return err
	}
	return p.do(ctx, OpDelete, http.MethodDelete, p.msgURL+"/"+string(id), nil, nil)
}

// ParseID implements chat.Platform: a message ID is a snowflake in
// canonical decimal form.
func (p *platform) ParseID(id sink.MessageID) error {
	if !validSnowflake(string(id)) {
		return fmt.Errorf("discord: %w", sink.ErrInvalidMessageID)
	}
	return nil
}

// do sends one request and decodes a 2xx reply into out (if not nil).
func (p *platform) do(ctx context.Context, op Op, method, u string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("discord: %s: encode request: %w", op, err)
		}
		rd = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		// The error would quote the URL, which holds the token.
		return fmt.Errorf("discord: %s: build request failed", op)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("User-Agent", UserAgent)
	if p.auth != "" {
		req.Header.Set("Authorization", p.auth)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return newTransportError(op, err, p.secrets...)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return newTransportError(op, err, p.secrets...)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return apiError(op, resp, raw, p.now())
	}
	if out != nil && json.Unmarshal(raw, out) != nil {
		return &APIError{Op: op, Status: resp.StatusCode, Unreadable: true}
	}
	return nil
}
