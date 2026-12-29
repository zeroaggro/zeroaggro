package slack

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

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
	"github.com/zeroaggro/zeroaggro/pkg/sink/chat"
)

const (
	// DefaultAPIBaseURL is the Web API every bot request goes to.
	DefaultAPIBaseURL = "https://slack.com/api"
	// DefaultHooksBaseURL is the host every incoming webhook post goes to.
	DefaultHooksBaseURL = "https://hooks.slack.com"
	// UserAgent is every request's User-Agent.
	UserAgent = "ZeroAggro (https://zeroaggro.com)"
	// RequestTimeout bounds one request, response included.
	RequestTimeout = 10 * time.Second
	// Posted is the message ID of every incoming webhook message: a
	// webhook returns no ID, and nothing can be done with a posted message
	// anyway.
	Posted sink.MessageID = "posted"
)

// maxResponseBytes caps how much of a response is read.
const maxResponseBytes = 64 << 10

// Sink is what New returns: a sink.Sink that can send a test message.
type Sink interface {
	sink.Sink
	sink.Tester
}

// Options configures a Sink.
type Options struct {
	// HTTPClient sends the requests. Required. The sink uses a shallow
	// copy whose CheckRedirect refuses every redirect; everything else
	// (the transport, its proxy and dialer) is the client's.
	HTTPClient *http.Client
	// APIBaseURL is the Web API bot requests go to; DefaultAPIBaseURL if
	// empty. Operators override it for a proxy; tests point it at a fake.
	APIBaseURL string
	// HooksBaseURL is where incoming webhook posts go; DefaultHooksBaseURL
	// if empty. The user's webhook URL only supplies the path, so the user
	// never chooses the host.
	HooksBaseURL string
	// Timeout bounds one request; 0 = RequestTimeout.
	Timeout time.Duration
	// Now returns the current time (for an HTTP-date Retry-After);
	// time.Now if nil.
	Now func() time.Time
}

// New checks cfg and opts and returns a sink for the bot's channel (on the
// chat engine) or the incoming webhook (see the package doc). It makes no
// request.
func New(cfg Config, opts Options) (Sink, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	c, err := newClient(opts)
	if err != nil {
		return nil, err
	}
	if w := cfg.Webhook; w != nil {
		hooks, err := baseURL(opts.HooksBaseURL, DefaultHooksBaseURL)
		if err != nil {
			return nil, err
		}
		c.secrets = []string{w.Secret}
		return &webhookSink{c: c, name: w.String(), url: hooks + "/services/" + w.Team + "/" + w.Hook + "/" + w.Secret}, nil
	}
	api, err := baseURL(opts.APIBaseURL, DefaultAPIBaseURL)
	if err != nil {
		return nil, err
	}
	c.secrets = []string{cfg.Bot.Token}
	return chat.New(&botPlatform{
		c: c, api: api, channel: cfg.Bot.ChannelID, auth: "Bearer " + cfg.Bot.Token, name: cfg.Bot.String(),
	})
}

// ValidateBaseURL returns an error unless s can serve as
// Options.APIBaseURL or Options.HooksBaseURL: an absolute http(s) URL with
// a host and an optional path, and no user info, query or fragment (the
// client appends method names and the webhook path to it). Configs check
// an override with it at load time.
func ValidateBaseURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(s, "#") {
		return errors.New("slack: base URL must be an absolute http(s) URL without user info, query or fragment")
	}
	return nil
}

func baseURL(s, def string) (string, error) {
	if s == "" {
		s = def
	}
	if err := ValidateBaseURL(s); err != nil {
		return "", err
	}
	return strings.TrimRight(s, "/"), nil
}

// TODO(#145): ValidateBaseURL, baseURL, newClient and httperr.go repeat
// package discord's; a later slice moves discord, slack and matrix onto
// package sink/push together.

// client sends one request at a time for one bot or webhook.
type client struct {
	http    *http.Client
	timeout time.Duration
	now     func() time.Time
	// secrets are redacted from transport errors.
	secrets []string
}

func newClient(opts Options) (*client, error) {
	if opts.HTTPClient == nil {
		return nil, errors.New("slack: HTTP client is required")
	}
	if opts.Timeout < 0 {
		return nil, errors.New("slack: timeout must not be negative")
	}
	hc := *opts.HTTPClient
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c := &client{http: &hc, timeout: opts.Timeout, now: opts.Now}
	if c.timeout == 0 {
		c.timeout = RequestTimeout
	}
	if c.now == nil {
		c.now = time.Now
	}
	return c, nil
}

// do POSTs body as JSON to u and returns the status, the headers and up to
// maxResponseBytes of the reply. A failed round trip is a transportError.
func (c *client) do(ctx context.Context, op Op, u, auth string, body any) (*http.Response, []byte, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, nil, fmt.Errorf("slack: %s: encode request: %w", op, err)
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(b))
	if err != nil {
		// The error would quote the URL, which may hold the secret.
		return nil, nil, fmt.Errorf("slack: %s: build request failed", op)
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", UserAgent)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, nil, newTransportError(op, err, c.secrets...)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, nil, newTransportError(op, err, c.secrets...)
	}
	return resp, raw, nil
}

// statusError builds the *APIError of a non-2xx answer.
func (c *client) statusError(op Op, resp *http.Response, code string) *APIError {
	e := &APIError{Op: op, Status: resp.StatusCode, Code: cleanCode(code)}
	if resp.StatusCode == http.StatusTooManyRequests {
		e.RetryAfter = parseRetryAfter(resp.Header.Get("Retry-After"), c.now())
	}
	return e
}

// botPlatform is the chat.Platform of one bot in one channel.
type botPlatform struct {
	c       *client
	api     string
	channel string
	auth    string
	name    string
}

var _ chat.Platform = (*botPlatform)(nil)

// String and GoString hide the token.
func (p *botPlatform) String() string   { return p.name }
func (p *botPlatform) GoString() string { return p.name }

// parseNone is the "parse" mode of every post and edit: no automatic
// linking of URLs, channel names or user names. chat.update would otherwise
// reset the message to "client" (its default, unlike chat.postMessage's).
const parseNone = "none"

// content is the message content of a post or an edit. Parse and LinkNames
// are always sent, so neither call depends on Slack's defaults; the blocks
// replace the old content on an edit, and the text is the notification
// fallback (see "Formatting" in the package doc).
type content struct {
	Text      string     `json:"text"`
	Blocks    []richText `json:"blocks"`
	Parse     string     `json:"parse"`
	LinkNames bool       `json:"link_names"`
}

func contentOf(m chat.Message) content {
	r := render(m)
	return content{Text: r.Text, Blocks: r.Blocks, Parse: parseNone, LinkNames: false}
}

// postBody is a chat.postMessage request.
type postBody struct {
	Channel string `json:"channel"`
	content
	UnfurlLinks bool `json:"unfurl_links"`
	UnfurlMedia bool `json:"unfurl_media"`
}

// updateBody is a chat.update request.
type updateBody struct {
	Channel string `json:"channel"`
	TS      string `json:"ts"`
	content
}

// deleteBody is a chat.delete request.
type deleteBody struct {
	Channel string `json:"channel"`
	TS      string `json:"ts"`
}

// apiReply is the part of a Web API answer this package reads.
type apiReply struct {
	OK    *bool  `json:"ok"`
	Error string `json:"error"`
	TS    string `json:"ts"`
}

// Post implements chat.Platform. Slack cannot post silently, so loud is
// ignored: every post follows the channel's notification settings.
func (p *botPlatform) Post(ctx context.Context, m chat.Message, _ bool) (sink.MessageID, error) {
	r, err := p.call(ctx, OpPost, postBody{Channel: p.channel, content: contentOf(m)})
	if err != nil {
		return "", err
	}
	if !validTS(r.TS) {
		return "", &APIError{Op: OpPost, Status: http.StatusOK, Unreadable: true}
	}
	return sink.MessageID(r.TS), nil
}

// Edit implements chat.Platform. Edits never notify in Slack.
func (p *botPlatform) Edit(ctx context.Context, id sink.MessageID, m chat.Message) error {
	if err := p.ParseID(id); err != nil {
		return err
	}
	_, err := p.call(ctx, OpUpdate, updateBody{Channel: p.channel, TS: string(id), content: contentOf(m)})
	return err
}

// Delete implements chat.Platform.
func (p *botPlatform) Delete(ctx context.Context, id sink.MessageID) error {
	if err := p.ParseID(id); err != nil {
		return err
	}
	_, err := p.call(ctx, OpDelete, deleteBody{Channel: p.channel, TS: string(id)})
	return err
}

// ParseID implements chat.Platform: a message ID is a message's ts,
// ^\d{1,12}\.\d{1,9}$.
func (p *botPlatform) ParseID(id sink.MessageID) error {
	if !validTS(string(id)) {
		return fmt.Errorf("slack: %w", sink.ErrInvalidMessageID)
	}
	return nil
}

// call calls Web API method op and returns its "ok": true answer.
func (p *botPlatform) call(ctx context.Context, op Op, body any) (apiReply, error) {
	resp, raw, err := p.c.do(ctx, op, p.api+"/"+string(op), p.auth, body)
	if err != nil {
		return apiReply{}, err
	}
	var r apiReply
	jsonOK := json.Unmarshal(raw, &r) == nil
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		code := ""
		if jsonOK {
			code = r.Error
		}
		return apiReply{}, p.c.statusError(op, resp, code)
	}
	if !jsonOK || r.OK == nil {
		return apiReply{}, &APIError{Op: op, Status: resp.StatusCode, Unreadable: true}
	}
	if !*r.OK {
		e := &APIError{Op: op, Status: resp.StatusCode, Code: cleanCode(r.Error)}
		if rateLimitCodes[e.Code] {
			e.RetryAfter = parseRetryAfter(resp.Header.Get("Retry-After"), p.c.now())
		}
		return apiReply{}, e
	}
	return r, nil
}

// webhookSink is the sink of one incoming webhook (see "Incoming webhook"
// in the package doc). It can only post.
type webhookSink struct {
	c    *client
	name string
	// url holds the secret.
	url string
}

var _ Sink = (*webhookSink)(nil)

// String and GoString hide the webhook URL, which holds the secret.
func (s *webhookSink) String() string   { return s.name }
func (s *webhookSink) GoString() string { return s.name }

// webhookBody is an incoming webhook post. Slack documents only text and
// blocks (and thread_ts) for incoming webhooks, not parse or link_names, so
// neither is sent: the blocks are rich_text, which Slack never parses, and
// the fallback text escapes "&", "<" and ">". unfurl_links and unfurl_media
// are not documented for webhooks either, but webhooks "conform to the same
// rules" as the other messaging APIs and an unknown field is ignored, so
// they are sent to keep link and media previews off, as in bot mode.
type webhookBody struct {
	Text        string     `json:"text"`
	Blocks      []richText `json:"blocks"`
	UnfurlLinks bool       `json:"unfurl_links"`
	UnfurlMedia bool       `json:"unfurl_media"`
}

// Open implements sink.Sink: it posts the issue and returns Posted. Slack
// cannot post silently, so notify is ignored.
func (s *webhookSink) Open(ctx context.Context, issue protocol.Issue, _ bool) (sink.MessageID, error) {
	if err := s.post(ctx, chat.FromIssue(issue, chat.StateOpen)); err != nil {
		return "", err
	}
	return Posted, nil
}

// Update implements sink.Sink. A webhook cannot edit, so only an
// escalation (notify) makes a call: it posts the issue again.
func (s *webhookSink) Update(ctx context.Context, msg sink.MessageID, issue protocol.Issue, notify bool) (sink.MessageID, error) {
	if err := parseWebhookID(msg); err != nil {
		return "", err
	}
	if !notify {
		return msg, nil
	}
	if err := s.post(ctx, chat.FromIssue(issue, chat.StateOpen)); err != nil {
		return "", err
	}
	return Posted, nil
}

// Refresh implements sink.Sink: it makes no call.
func (s *webhookSink) Refresh(_ context.Context, msg sink.MessageID, _ time.Time, _ protocol.Issue) (sink.MessageID, error) {
	if err := parseWebhookID(msg); err != nil {
		return "", err
	}
	return msg, nil
}

// Resolve implements sink.Sink: a real resolve posts a short "resolved"
// notice; a withdrawal (sink.Withdrawn) makes no call, because the issue
// did not resolve.
func (s *webhookSink) Resolve(ctx context.Context, msg sink.MessageID, issue protocol.Issue) error {
	if err := parseWebhookID(msg); err != nil {
		return err
	}
	if sink.Withdrawn(issue) {
		return nil
	}
	return s.post(ctx, chat.FromIssue(issue, chat.StateResolved))
}

// SendTest implements sink.Tester: it posts the test message.
func (s *webhookSink) SendTest(ctx context.Context) error {
	return s.post(ctx, chat.TestMessage())
}

// post posts m. Any 2xx answer is success: a webhook returns no ID, and
// Slack's "ok" text carries nothing else.
func (s *webhookSink) post(ctx context.Context, m chat.Message) error {
	resp, raw, err := s.c.do(ctx, OpWebhook, s.url, "", webhookBodyOf(m))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return s.c.statusError(OpWebhook, resp, strings.TrimSpace(string(raw)))
	}
	return nil
}

func webhookBodyOf(m chat.Message) webhookBody {
	r := render(m)
	return webhookBody{Text: r.Text, Blocks: r.Blocks, UnfurlLinks: false, UnfurlMedia: false}
}

// parseWebhookID accepts only Posted.
func parseWebhookID(id sink.MessageID) error {
	if id != Posted {
		return fmt.Errorf("slack: %w", sink.ErrInvalidMessageID)
	}
	return nil
}
