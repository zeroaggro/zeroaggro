// Package ntfy implements sink.Sink as push notifications through an ntfy
// server (https://ntfy.sh or a self-hosted one).
//
// # Model
//
// Every occurrence gets a random sequence ID ("za" + 22 base32
// characters); the sink.MessageID is "ntfy:" + that ID. Publishing again
// with the same sequence ID replaces the notification on ntfy clients, and
// deleting it removes it.
//
//   - Open publishes at the severity's priority. notify is ignored: the
//     priorities set the loudness.
//   - Update republishes under the same sequence ID at the new severity's
//     priority if notify is set (an escalation), and sends nothing
//     otherwise. It returns msg.
//   - Refresh sends nothing and returns msg.
//   - Resolve sends DELETE <server>/<topic>/<sequence ID>. A server too old
//     for that answers 404, 405 or 400: a real resolve then publishes a
//     "Resolved" notice under the same sequence ID, at priority 2 (low) or
//     the sink's info priority if that is lower, and a withdrawal
//     (sink.Withdrawn) does nothing.
//   - SendTest publishes one notification without a sequence ID at the
//     info priority.
//
// Update, Refresh and Resolve reject a msg that is not a well-formed
// "ntfy:" ID with an error wrapping sink.ErrInvalidMessageID, before any
// request.
//
// # Transport and errors
//
// Requests go through the caller's *http.Client via push.Client: no
// redirects, a per-request timeout, at most 4 KiB of each answer read
// (ntfy echoes the message, but the sink never decodes the answer, so a cut
// one does not matter). The token, if any, is sent only as "Authorization:
// Bearer". Failures are *push.HTTPError; no error text contains the URL
// path or query, the topic, the token or a response body; a transport
// error may name the dialed host and port. Config and Sink print with the
// topic and token redacted (on a public server the topic is the secret).
package ntfy

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
	"github.com/zeroaggro/zeroaggro/pkg/sink/push"
)

// Priority bounds and defaults (ntfy: 1 min, 3 default, 5 max/urgent).
const (
	MinPriority = 1
	MaxPriority = 5
	// ResolvedPriority is the priority of an old server's "Resolved"
	// notice (low).
	ResolvedPriority = 2
)

// DefaultPriorities are the priorities of a new ntfy sink.
var DefaultPriorities = push.Priorities{Info: 3, Warn: 4, Critical: 5}

// MaxTokenBytes bounds an access token.
const MaxTokenBytes = 256

// Limits bound a notification: ntfy turns a message over 4096 bytes into
// an attachment, so the message stays below that.
var Limits = push.Limits{TitleRunes: 250, MessageBytes: 4096}

// UserAgent is every request's User-Agent.
const UserAgent = "ZeroAggro-ntfy/1"

var topicRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Config is one ntfy target.
type Config struct {
	// ServerURL is the server's base URL (https; http only where allowed),
	// optionally with a path prefix.
	ServerURL string
	// Topic is the topic to publish to: 1 to 64 of [A-Za-z0-9_-].
	Topic string
	// Token is the optional access token, sent as a Bearer token.
	Token string
	// Priorities map severities to ntfy priorities, each 1 to 5.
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
		return "", fmt.Errorf("ntfy: server_url %w", err)
	}
	if !topicRE.MatchString(c.Topic) {
		return "", errors.New("ntfy: topic must be 1 to 64 of A-Z, a-z, 0-9, _ and -")
	}
	if c.Token != "" && !validToken(c.Token) {
		return "", fmt.Errorf("ntfy: token must be at most %d printable ASCII characters without spaces", MaxTokenBytes)
	}
	if err := c.Priorities.Validate(MinPriority, MaxPriority); err != nil {
		return "", fmt.Errorf("ntfy: %w", err)
	}
	return server, nil
}

func validToken(s string) bool {
	return len(s) <= MaxTokenBytes && !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r >= 0x7f })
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

// Sink is a sink.Sink publishing to one ntfy topic. It is safe for
// concurrent use; it keeps no per-message state.
type Sink struct {
	server   string
	topic    string
	token    string
	prio     push.Priorities
	client   *push.Client
	randRead func([]byte) (int, error)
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
		return nil, errors.New("ntfy: client is required")
	}
	c, err := push.NewClient(opts.Client, push.ClientOptions{Service: "ntfy", UserAgent: UserAgent, Timeout: opts.Timeout, Now: opts.Now})
	if err != nil {
		return nil, err
	}
	return &Sink{server: server, topic: cfg.Topic, token: cfg.Token, prio: cfg.Priorities, client: c, randRead: rand.Read}, nil
}

// message is ntfy's JSON publish body.
type message struct {
	Topic      string   `json:"topic"`
	Title      string   `json:"title"`
	Message    string   `json:"message"`
	Priority   int      `json:"priority"`
	Tags       []string `json:"tags,omitempty"`
	SequenceID string   `json:"sequence_id,omitempty"`
}

// Open implements sink.Sink: it publishes under a new sequence ID and
// returns it as the message ID.
func (s *Sink) Open(ctx context.Context, issue protocol.Issue, _ bool) (sink.MessageID, error) {
	seq, err := s.newSequenceID()
	if err != nil {
		return "", err
	}
	if err := s.publish(ctx, "open", push.Opened, issue, seq); err != nil {
		return "", err
	}
	return sink.MessageID(messageIDPrefix + seq), nil
}

// Update implements sink.Sink: an escalation (notify) republishes under
// msg's sequence ID, replacing the notification; any other update sends
// nothing. It returns msg.
func (s *Sink) Update(ctx context.Context, msg sink.MessageID, issue protocol.Issue, notify bool) (sink.MessageID, error) {
	seq, err := checkMessageID(msg)
	if err != nil {
		return "", err
	}
	if !notify {
		return msg, nil
	}
	if err := s.publish(ctx, "escalate", push.Escalated, issue, seq); err != nil {
		return "", err
	}
	return msg, nil
}

// Refresh implements sink.Sink: notifications do not age, so it returns
// msg and sends nothing.
func (s *Sink) Refresh(_ context.Context, msg sink.MessageID, _ time.Time, _ protocol.Issue) (sink.MessageID, error) {
	if _, err := checkMessageID(msg); err != nil {
		return "", err
	}
	return msg, nil
}

// Resolve implements sink.Sink: it deletes the notification. A server
// without sequence-ID delete (404, 405, 400) gets a "Resolved" notice
// under the same sequence ID for a real resolve, and nothing for a
// withdrawal.
func (s *Sink) Resolve(ctx context.Context, msg sink.MessageID, issue protocol.Issue) error {
	seq, err := checkMessageID(msg)
	if err != nil {
		return err
	}
	_, err = s.client.Do(ctx, "delete", push.Request{
		Method: http.MethodDelete,
		URL:    s.server + "/" + url.PathEscape(s.topic) + "/" + url.PathEscape(seq),
		Header: s.auth(),
	})
	var he *push.HTTPError
	if err == nil || !errors.As(err, &he) || !oldServer(he.StatusCode) {
		return err
	}
	if sink.Withdrawn(issue) {
		return nil
	}
	t := push.Format(push.Resolved, issue, Limits)
	return s.send(ctx, "resolve", message{
		Topic: s.topic, Title: t.Title, Message: t.Message, Priority: min(ResolvedPriority, s.prio.Info),
		Tags: []string{"white_check_mark"}, SequenceID: seq,
	})
}

// oldServer reports the statuses of a server without sequence-ID delete.
func oldServer(code int) bool {
	return code == http.StatusNotFound || code == http.StatusMethodNotAllowed || code == http.StatusBadRequest
}

// SendTest implements sink.Tester: one notification at the info priority,
// without a sequence ID.
func (s *Sink) SendTest(ctx context.Context) error {
	t := push.TestText(Limits)
	return s.send(ctx, "test", message{
		Topic: s.topic, Title: t.Title, Message: t.Message, Priority: s.prio.Info, Tags: []string{"test_tube"},
	})
}

func (s *Sink) publish(ctx context.Context, op string, ev push.Event, issue protocol.Issue, seq string) error {
	t := push.Format(ev, issue, Limits)
	return s.send(ctx, op, message{
		Topic: s.topic, Title: t.Title, Message: t.Message, Priority: s.prio.For(issue.Severity),
		Tags: []string{severityTag(issue.Severity)}, SequenceID: seq,
	})
}

func (s *Sink) send(ctx context.Context, op string, m message) error {
	_, err := s.client.Do(ctx, op, push.Request{Method: http.MethodPost, URL: s.server + "/", Header: s.auth(), JSON: m})
	return err
}

func (s *Sink) auth() http.Header {
	if s.token == "" {
		return nil
	}
	return http.Header{"Authorization": {"Bearer " + s.token}}
}

// severityTag is the emoji tag ntfy clients show for a severity.
func severityTag(sev protocol.Severity) string {
	switch sev {
	case protocol.SeverityCritical:
		return "rotating_light"
	case protocol.SeverityWarn:
		return "warning"
	}
	return "information_source"
}

const (
	messageIDPrefix = "ntfy:"
	seqPrefix       = "za"
	seqRandLen      = 22
	seqAlphabet     = "abcdefghijklmnopqrstuvwxyz234567"
)

// newSequenceID returns "za" + 22 random characters of seqAlphabet.
func (s *Sink) newSequenceID() (string, error) {
	b := make([]byte, seqRandLen)
	if _, err := s.randRead(b); err != nil {
		return "", fmt.Errorf("ntfy: sequence ID: %w", err)
	}
	for i := range b {
		b[i] = seqAlphabet[b[i]&31]
	}
	return seqPrefix + string(b), nil
}

// checkMessageID returns the sequence ID of a well-formed "ntfy:" ID.
func checkMessageID(msg sink.MessageID) (string, error) {
	seq, ok := strings.CutPrefix(string(msg), messageIDPrefix)
	rnd, za := strings.CutPrefix(seq, seqPrefix)
	if !ok || !za || len(rnd) != seqRandLen || strings.ContainsFunc(rnd, func(r rune) bool { return !strings.ContainsRune(seqAlphabet, r) }) {
		return "", fmt.Errorf("ntfy: %w", sink.ErrInvalidMessageID)
	}
	return seq, nil
}

// String prints c with the topic and the token redacted.
func (c Config) String() string {
	return fmt.Sprintf("ntfy.Config{ServerURL:%q, Topic:%s, Token:%s, Priorities:%+v}",
		c.ServerURL, push.Redacted(c.Topic), push.Redacted(c.Token), c.Priorities)
}

// GoString prints c like String, for %#v.
func (c Config) GoString() string { return c.String() }

// String prints s with the topic and the token redacted.
func (s *Sink) String() string {
	return fmt.Sprintf("ntfy.Sink{ServerURL:%q, Topic:%s, Token:%s, Priorities:%+v}",
		s.server, push.Redacted(s.topic), push.Redacted(s.token), s.prio)
}

// GoString prints s like String, for %#v.
func (s *Sink) GoString() string { return s.String() }
