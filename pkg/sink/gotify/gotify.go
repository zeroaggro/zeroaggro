// Package gotify implements sink.Sink as messages to a Gotify server's
// application.
//
// # Model
//
// The sink.MessageID is "gotify:" + the id the server gives the message.
// An application token can create messages but not delete them (DELETE
// /message/{id} needs a client token, which this sink never holds), so
// every lifecycle step is a new message:
//
//   - Open posts a message at the severity's priority. notify is ignored:
//     the priorities set the loudness.
//   - Update posts a new message if notify is set (an escalation) and
//     returns its ID; the old message stays. Any other update sends
//     nothing and returns msg.
//   - Refresh sends nothing and returns msg.
//   - Resolve posts a "Resolved" notice for a real resolve, at priority 2
//     or the sink's info priority if that is lower; a withdrawal
//     (sink.Withdrawn) sends nothing.
//   - SendTest posts one message at the info priority.
//
// Only Open and an escalation store the answer's id; the notice and the
// test message accept any 2xx.
//
// Update, Refresh and Resolve reject a msg that is not a well-formed
// "gotify:" ID with an error wrapping sink.ErrInvalidMessageID, before any
// request.
//
// # Transport and errors
//
// Requests go through the caller's *http.Client via push.Client: no
// redirects, a per-request timeout, at most MaxResponseBytes of each
// answer read: Gotify echoes the whole created message, so the bound is
// well above the largest message Limits allows (escaped JSON included),
// and a longer answer is refused as unexpected rather than half-decoded.
// The application token is sent only in the X-Gotify-Key header, never in
// the URL. Failures are *push.HTTPError, classified by status; Gotify's
// error JSON (errorDescription) is never put into an error text, since it
// can echo input. A 2xx without a usable message id, where one is needed,
// is a server_error. No error text contains the URL path or query, the
// token or a response body; a transport error may name the dialed host
// and port. Config and Sink print with the token redacted.
package gotify

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
	"github.com/zeroaggro/zeroaggro/pkg/sink/push"
)

// Priority bounds and defaults (Gotify: 0 silent .. 10 highest).
const (
	MinPriority = 0
	MaxPriority = 10
	// ResolvedPriority is the priority of a "Resolved" notice (low).
	ResolvedPriority = 2
)

// DefaultPriorities are the priorities of a new Gotify sink.
var DefaultPriorities = push.Priorities{Info: 2, Warn: 5, Critical: 8}

// MaxTokenBytes bounds an application token.
const MaxTokenBytes = 256

// Limits bound a message. Gotify sets no hard limit; these keep messages
// readable on phones.
var Limits = push.Limits{TitleRunes: 250, MessageRunes: 4096}

// MaxResponseBytes bounds how much of an answer is read. Gotify echoes the
// message: at most 4096 runes of 4 bytes, each escaped to at most 6 bytes,
// plus the title, fits.
const MaxResponseBytes = 64 << 10

// UserAgent is every request's User-Agent.
const UserAgent = "ZeroAggro-Gotify/1"

// Config is one Gotify target.
type Config struct {
	// ServerURL is the server's base URL (https; http only where allowed),
	// optionally with a path prefix.
	ServerURL string
	// AppToken is the application token.
	AppToken string
	// Priorities map severities to Gotify priorities, each 0 to 10.
	Priorities push.Priorities
}

// Validate checks c. allowPlainHTTP (nil = never) allows an http server
// URL for the hostnames it returns true for. Errors name the field, never
// its value.
func (c Config) Validate(allowPlainHTTP func(host string) bool) error {
	_, err := c.parse(allowPlainHTTP)
	return err
}

func (c Config) parse(allowPlainHTTP func(host string) bool) (string, error) {
	server, err := push.ParseServerURL(c.ServerURL, allowPlainHTTP)
	if err != nil {
		return "", fmt.Errorf("gotify: server_url %w", err)
	}
	if c.AppToken == "" || len(c.AppToken) > MaxTokenBytes ||
		strings.ContainsFunc(c.AppToken, func(r rune) bool { return r <= ' ' || r >= 0x7f }) {
		return "", fmt.Errorf("gotify: app_token must be 1 to %d printable ASCII characters without spaces", MaxTokenBytes)
	}
	if err := c.Priorities.Validate(MinPriority, MaxPriority); err != nil {
		return "", fmt.Errorf("gotify: %w", err)
	}
	return server, nil
}

// Options configures a Sink.
type Options struct {
	// Client sends the requests. Required. The sink uses a copy that never
	// follows redirects (push.NoRedirects).
	Client *http.Client
	// AllowPlainHTTP, if set, allows an http:// server URL whose hostname
	// it returns true for. nil = https only.
	AllowPlainHTTP func(host string) bool
	// Timeout bounds one request; 0 = push.RequestTimeout.
	Timeout time.Duration
	// Now returns the current time; time.Now if nil.
	Now func() time.Time
}

// Sink is a sink.Sink posting to one Gotify application. It is safe for
// concurrent use; it keeps no per-message state.
type Sink struct {
	server string
	token  string
	prio   push.Priorities
	client *push.Client
}

var (
	_ sink.Sink   = (*Sink)(nil)
	_ sink.Tester = (*Sink)(nil)
)

// New checks cfg (see Config.Validate) and returns the Sink. It makes no
// request.
func New(cfg Config, opts Options) (*Sink, error) {
	server, err := cfg.parse(opts.AllowPlainHTTP)
	if err != nil {
		return nil, err
	}
	if opts.Client == nil {
		return nil, errors.New("gotify: client is required")
	}
	c, err := push.NewClient(opts.Client, push.ClientOptions{
		Service: "gotify", UserAgent: UserAgent, Timeout: opts.Timeout, Now: opts.Now, MaxResponseBytes: MaxResponseBytes,
	})
	if err != nil {
		return nil, err
	}
	return &Sink{server: server, token: cfg.AppToken, prio: cfg.Priorities, client: c}, nil
}

// message is Gotify's create-message body.
type message struct {
	Title    string `json:"title"`
	Message  string `json:"message"`
	Priority int    `json:"priority"`
}

// Open implements sink.Sink: it posts a message and returns its ID.
func (s *Sink) Open(ctx context.Context, issue protocol.Issue, _ bool) (sink.MessageID, error) {
	return s.post(ctx, "open", push.Format(push.Opened, issue, Limits), s.prio.For(issue.Severity), true)
}

// Update implements sink.Sink: an escalation (notify) posts a new message
// and returns its ID; any other update sends nothing and returns msg.
func (s *Sink) Update(ctx context.Context, msg sink.MessageID, issue protocol.Issue, notify bool) (sink.MessageID, error) {
	if err := checkMessageID(msg); err != nil {
		return "", err
	}
	if !notify {
		return msg, nil
	}
	return s.post(ctx, "escalate", push.Format(push.Escalated, issue, Limits), s.prio.For(issue.Severity), true)
}

// Refresh implements sink.Sink: messages do not age, so it returns msg and
// sends nothing.
func (s *Sink) Refresh(_ context.Context, msg sink.MessageID, _ time.Time, _ protocol.Issue) (sink.MessageID, error) {
	if err := checkMessageID(msg); err != nil {
		return "", err
	}
	return msg, nil
}

// Resolve implements sink.Sink: a real resolve posts a "Resolved" notice;
// a withdrawal sends nothing.
func (s *Sink) Resolve(ctx context.Context, msg sink.MessageID, issue protocol.Issue) error {
	if err := checkMessageID(msg); err != nil {
		return err
	}
	if sink.Withdrawn(issue) {
		return nil
	}
	_, err := s.post(ctx, "resolve", push.Format(push.Resolved, issue, Limits), min(ResolvedPriority, s.prio.Info), false)
	return err
}

// SendTest implements sink.Tester: one message at the info priority.
func (s *Sink) SendTest(ctx context.Context) error {
	_, err := s.post(ctx, "test", push.TestText(Limits), s.prio.Info, false)
	return err
}

// post creates one message. With needID it returns the message's ID and
// refuses an answer without one; otherwise any 2xx is a success.
func (s *Sink) post(ctx context.Context, op string, t push.Text, prio int, needID bool) (sink.MessageID, error) {
	resp, err := s.client.Do(ctx, op, push.Request{
		Method: http.MethodPost,
		URL:    s.server + "/message",
		Header: http.Header{"X-Gotify-Key": {s.token}},
		JSON:   message{Title: t.Title, Message: t.Message, Priority: prio},
	})
	if err != nil || !needID {
		return "", err
	}
	var created struct {
		ID int64 `json:"id"`
	}
	if err := s.client.DecodeJSON(op, resp, &created); err != nil {
		return "", err
	}
	if created.ID <= 0 {
		return "", s.client.Unexpected(op, resp.StatusCode)
	}
	return sink.MessageID(messageIDPrefix + strconv.FormatInt(created.ID, 10)), nil
}

const messageIDPrefix = "gotify:"

// checkMessageID accepts only "gotify:" + a positive decimal int64 without
// leading zeros.
func checkMessageID(msg sink.MessageID) error {
	d, ok := strings.CutPrefix(string(msg), messageIDPrefix)
	if n, err := strconv.ParseInt(d, 10, 64); !ok || err != nil || n <= 0 || strconv.FormatInt(n, 10) != d {
		return fmt.Errorf("gotify: %w", sink.ErrInvalidMessageID)
	}
	return nil
}

// String prints c with the application token redacted.
func (c Config) String() string {
	return fmt.Sprintf("gotify.Config{ServerURL:%q, AppToken:%s, Priorities:%+v}", c.ServerURL, push.Redacted(c.AppToken), c.Priorities)
}

// GoString prints c like String, for %#v.
func (c Config) GoString() string { return c.String() }

// String prints s with the application token redacted.
func (s *Sink) String() string {
	return fmt.Sprintf("gotify.Sink{ServerURL:%q, AppToken:%s, Priorities:%+v}", s.server, push.Redacted(s.token), s.prio)
}

// GoString prints s like String, for %#v.
func (s *Sink) GoString() string { return s.String() }
