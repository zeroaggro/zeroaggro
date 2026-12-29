package matrix

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/sink"
	"github.com/zeroaggro/zeroaggro/pkg/sink/chat"
)

const (
	// UserAgent is every request's User-Agent.
	UserAgent = "ZeroAggro-Matrix/1"
	// RequestTimeout bounds one request, response included.
	RequestTimeout = 10 * time.Second
)

// Message types.
const (
	msgTypeText   = "m.text"   // loud: notifies under the default push rules
	msgTypeNotice = "m.notice" // silent: .m.rule.suppress_notices
)

// txnBytes is the number of random bytes in a transaction ID.
const txnBytes = 18

// maxResponseBytes caps how much of a response is read.
const maxResponseBytes = 64 << 10

// Options configures a Sink.
type Options struct {
	// HTTPClient sends the requests. Required. The sink uses a shallow
	// copy whose CheckRedirect refuses every redirect; everything else
	// (the transport, its proxy, dialer and TLS roots) is the client's.
	HTTPClient *http.Client
	// AllowPlainHTTP accepts an http:// homeserver. The relay sets it (a
	// LAN homeserver); the cloud sets it only under its loopback test
	// hatch.
	AllowPlainHTTP bool
	// Timeout bounds one request; 0 = RequestTimeout.
	Timeout time.Duration
	// Now returns the current time (for an HTTP-date Retry-After);
	// time.Now if nil.
	Now func() time.Time
}

// New checks cfg and opts and returns a sink that shows issues in the
// room (see the package doc). It makes no request.
func New(cfg Config, opts Options) (*chat.Sink, error) {
	p, err := newPlatform(cfg, opts)
	if err != nil {
		return nil, err
	}
	return chat.New(p)
}

// platform is the chat.Platform of one room.
type platform struct {
	client  *http.Client
	timeout time.Duration
	now     func() time.Time
	// roomURL is {hs}/_matrix/client/v3/rooms/{room}, the room ID escaped.
	roomURL string
	// auth is the Authorization header.
	auth  string
	token string
}

var _ chat.Platform = (*platform)(nil)

func newPlatform(cfg Config, opts Options) (*platform, error) {
	if err := cfg.Validate(opts.AllowPlainHTTP); err != nil {
		return nil, err
	}
	if opts.HTTPClient == nil {
		return nil, errors.New("matrix: HTTP client is required")
	}
	if opts.Timeout < 0 {
		return nil, errors.New("matrix: timeout must not be negative")
	}
	base, err := parseHomeserverURL(cfg.HomeserverURL, opts.AllowPlainHTTP)
	if err != nil {
		return nil, err
	}
	client := *opts.HTTPClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	p := &platform{
		client:  &client,
		timeout: opts.Timeout,
		now:     opts.Now,
		roomURL: base + "/_matrix/client/v3/rooms/" + url.PathEscape(cfg.RoomID),
		auth:    "Bearer " + cfg.AccessToken,
		token:   cfg.AccessToken,
	}
	if p.timeout == 0 {
		p.timeout = RequestTimeout
	}
	if p.now == nil {
		p.now = time.Now
	}
	return p, nil
}

// mentions is an empty m.mentions: the event mentions no one, so no push
// rule based on its text applies (intentional mentions, spec v1.7).
type mentions struct{}

// textContent is an m.room.message event's content.
type textContent struct {
	MsgType       string   `json:"msgtype"`
	Body          string   `json:"body"`
	Format        string   `json:"format"`
	FormattedBody string   `json:"formatted_body"`
	Mentions      mentions `json:"m.mentions"`
}

// editContent is a replacement event's content (rel_type m.replace).
type editContent struct {
	MsgType       string      `json:"msgtype"`
	Body          string      `json:"body"`
	Format        string      `json:"format"`
	FormattedBody string      `json:"formatted_body"`
	NewContent    textContent `json:"m.new_content"`
	RelatesTo     relatesTo   `json:"m.relates_to"`
	Mentions      mentions    `json:"m.mentions"`
}

type relatesTo struct {
	RelType string `json:"rel_type"`
	EventID string `json:"event_id"`
}

// redactBody is a redaction request without a reason: a withdrawal is not
// a resolve, so no reason fits both.
type redactBody struct{}

// sendReply is the part of a send answer this package reads.
type sendReply struct {
	EventID string `json:"event_id"`
}

func newText(r rendering, msgType string) textContent {
	return textContent{MsgType: msgType, Body: r.plain, Format: formatHTML, FormattedBody: r.html}
}

// newEdit is the replacement event of the original event id showing r.
func newEdit(r rendering, id sink.MessageID) editContent {
	return editContent{
		MsgType:       msgTypeNotice,
		Body:          "* " + r.plain,
		Format:        formatHTML,
		FormattedBody: "* " + r.html,
		NewContent:    newText(r, msgTypeNotice),
		RelatesTo:     relatesTo{RelType: "m.replace", EventID: string(id)},
	}
}

// encodeJSON encodes v without json.Marshal's HTML escaping, which would
// turn every "<", ">" and "&" of the HTML body into six bytes and cut
// HTML-heavy cards well before the size limit. The body is JSON, never
// embedded in HTML, so the escaping buys nothing.
func encodeJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// Post implements chat.Platform: m.text when loud, m.notice when silent.
func (p *platform) Post(ctx context.Context, m chat.Message, loud bool) (sink.MessageID, error) {
	msgType := msgTypeNotice
	if loud {
		msgType = msgTypeText
	}
	body, err := fit(m, func(r rendering) ([]byte, error) { return encodeJSON(newText(r, msgType)) })
	if err != nil {
		return "", fmt.Errorf("matrix: %s: %w", OpPost, err)
	}
	var r sendReply
	if err := p.do(ctx, OpPost, p.sendURL(), body, &r); err != nil {
		return "", err
	}
	if !validEventID(r.EventID) {
		return "", &APIError{Op: OpPost, Status: http.StatusOK, Unreadable: true}
	}
	return sink.MessageID(r.EventID), nil
}

// Edit implements chat.Platform: a replacement event for the original
// event id. Its new content is always m.notice (see the package doc), and
// edits never notify (.m.rule.suppress_edits).
func (p *platform) Edit(ctx context.Context, id sink.MessageID, m chat.Message) error {
	if err := p.ParseID(id); err != nil {
		return err
	}
	body, err := fit(m, func(r rendering) ([]byte, error) { return encodeJSON(newEdit(r, id)) })
	if err != nil {
		return fmt.Errorf("matrix: %s: %w", OpEdit, err)
	}
	return p.do(ctx, OpEdit, p.sendURL(), body, nil)
}

// Delete implements chat.Platform: a redaction of event id.
func (p *platform) Delete(ctx context.Context, id sink.MessageID) error {
	if err := p.ParseID(id); err != nil {
		return err
	}
	body, err := json.Marshal(redactBody{})
	if err != nil {
		return fmt.Errorf("matrix: %s: encode request: %w", OpDelete, err)
	}
	u := p.roomURL + "/redact/" + url.PathEscape(string(id)) + "/" + newTxnID()
	return p.do(ctx, OpDelete, u, body, nil)
}

// ParseID implements chat.Platform: a message ID is an event ID ("$…", at
// most 255 bytes, no whitespace or control characters).
func (p *platform) ParseID(id sink.MessageID) error {
	if !validEventID(string(id)) {
		return fmt.Errorf("matrix: %w", sink.ErrInvalidMessageID)
	}
	return nil
}

// sendURL is a fresh send URL for one m.room.message event.
func (p *platform) sendURL() string {
	return p.roomURL + "/send/m.room.message/" + newTxnID()
}

// newTxnID returns a random transaction ID (18 bytes from crypto/rand,
// base64url). Every request gets a new one: a request is never retried
// within a call, so the homeserver's idempotency per transaction ID never
// applies, and the sink keeps no state.
func newTxnID() string {
	b := make([]byte, txnBytes)
	_, _ = rand.Read(b) // never fails (crypto/rand, Go 1.24+)
	return base64.RawURLEncoding.EncodeToString(b)
}

// do sends one PUT with the JSON body and decodes a 2xx reply into out (if
// not nil).
func (p *platform) do(ctx context.Context, op Op, u string, body []byte, out any) error {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u, bytes.NewReader(body))
	if err != nil {
		// The error would quote the URL.
		return fmt.Errorf("matrix: %s: build request failed", op)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Authorization", p.auth)
	resp, err := p.client.Do(req)
	if err != nil {
		return newTransportError(op, err, p.token)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return newTransportError(op, err, p.token)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return apiError(op, resp, raw, p.now())
	}
	if out != nil && json.Unmarshal(raw, out) != nil {
		return &APIError{Op: op, Status: resp.StatusCode, Unreadable: true}
	}
	return nil
}
