// Package pushover implements sink.Sink as Pushover messages
// (https://pushover.net/api).
//
// # Model
//
// The sink.MessageID is "pushover:m:" + the request id Pushover returns,
// "pushover:r:" + the receipt of an emergency (priority 2) message, or
// "pushover:x:" + a receipt already cancelled by a de-escalation.
// Pushover cannot edit or delete a message, so every lifecycle step that
// says something is a new message:
//
//   - Open posts at the severity's priority. A critical issue on a sink
//     with Emergency set is posted at priority 2, which repeats every
//     RetrySec until acknowledged or ExpireSec has passed. notify is
//     ignored: the priorities set the loudness.
//   - Update posts a new message if notify is set (an escalation) and
//     returns its ID, cancelling msg's emergency receipt first if it has
//     one. Any other update returns msg; it sends nothing, except that a
//     de-escalation (msg holds a live receipt, the issue is no longer
//     critical) cancels the receipt, so the emergency alert stops
//     repeating, and returns it as cancelled ("pushover:x:"), so later
//     updates send nothing.
//   - Refresh sends nothing and returns msg.
//   - Resolve cancels msg's emergency receipt, if any, then posts a quiet
//     "Resolved" notice for a real resolve, at -1 or the sink's info
//     priority if that is lower. A withdrawal (sink.Withdrawn) sends no
//     notice. A receipt Pushover refuses as such (404, or a 4xx naming the
//     receipt: expired, unknown, already cancelled) counts as cancelled, so
//     a retried Resolve is safe; any other failed cancel is returned and
//     the Resolve retried (see Sink.cancel).
//   - SendTest posts one message at priority 0, never emergency.
//
// Only Open and an escalation store the answer's request id or receipt;
// the notice and the test message accept any 2xx.
//
// Update, Refresh and Resolve reject a msg that is not a well-formed
// "pushover:" ID with an error wrapping sink.ErrInvalidMessageID, before
// any request.
//
// # Transport and errors
//
// Messages are JSON POSTs, receipt cancels form-encoded POSTs, to BaseURL
// through the caller's *http.Client via push.Client: no redirects, a
// per-request timeout, at most 4 KiB of each answer read (Pushover's
// answers are short; a cut one is refused as unexpected). The API token
// and user key travel only in the request body.
// Failures are *push.HTTPError: a 4xx whose body says the token or user is
// invalid is auth_failed; 429 (the monthly quota is used up) is
// rate_limited; 401 and 403 are auth_failed, 408 timeout, any other 4xx
// rejected; 5xx is server_error. No error text contains a key, the token,
// the URL path or query, the request or a response body; a transport
// error may name the dialed host and port. Config and Sink print with the
// key and token redacted.
package pushover

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
	"github.com/zeroaggro/zeroaggro/pkg/sink/push"
)

// BaseURL is Pushover's API.
const BaseURL = "https://api.pushover.net"

// Priorities. A sink's Priorities are each MinPriority..MaxPriority;
// EmergencyPriority is used only through Emergency.
const (
	MinPriority       = -2
	MaxPriority       = 1
	EmergencyPriority = 2
	// ResolvedPriority is the priority of a "Resolved" notice (quiet).
	ResolvedPriority = -1
	// TestPriority is the priority of the test message.
	TestPriority = 0
)

// DefaultPriorities are the priorities of a new Pushover sink.
var DefaultPriorities = push.Priorities{Info: -1, Warn: 0, Critical: 1}

// Emergency bounds (Pushover's).
const (
	MinRetrySec  = 30
	MaxRetrySec  = 3600
	MaxExpireSec = 10800
)

// Limits are Pushover's: a 250-character title, a 1024-character message.
var Limits = push.Limits{TitleRunes: 250, MessageRunes: 1024}

// UserAgent is every request's User-Agent.
const UserAgent = "ZeroAggro-Pushover/1"

var (
	keyRE    = regexp.MustCompile(`^[A-Za-z0-9]{30}$`)
	deviceRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,25}$`)
)

// Emergency turns critical issues into emergency (priority 2) messages.
type Emergency struct {
	// RetrySec is how often Pushover repeats the alert: 30 to 3600.
	RetrySec int
	// ExpireSec is when it stops repeating: RetrySec to 10800.
	ExpireSec int
}

// Config is one Pushover target.
type Config struct {
	// UserKey is the user or group key: 30 of [A-Za-z0-9].
	UserKey string
	// APIToken is the application's API token: 30 of [A-Za-z0-9].
	APIToken string
	// Device optionally limits delivery to one device: up to 25 of
	// [A-Za-z0-9_-]; "" = all devices.
	Device string
	// Priorities map severities to priorities, each -2 to 1.
	Priorities push.Priorities
	// Emergency, if set, sends critical issues at priority 2.
	Emergency *Emergency
}

// Validate checks c. Errors name the field, never its value.
func (c Config) Validate() error {
	switch {
	case !keyRE.MatchString(c.UserKey):
		return errors.New("pushover: user_key must be 30 of A-Z, a-z and 0-9")
	case !keyRE.MatchString(c.APIToken):
		return errors.New("pushover: api_token must be 30 of A-Z, a-z and 0-9")
	case c.Device != "" && !deviceRE.MatchString(c.Device):
		return errors.New("pushover: device must be at most 25 of A-Z, a-z, 0-9, _ and -")
	}
	if err := c.Priorities.Validate(MinPriority, MaxPriority); err != nil {
		return fmt.Errorf("pushover: %w", err)
	}
	if e := c.Emergency; e != nil {
		if e.RetrySec < MinRetrySec || e.RetrySec > MaxRetrySec {
			return fmt.Errorf("pushover: emergency.retry_sec must be between %d and %d", MinRetrySec, MaxRetrySec)
		}
		if e.ExpireSec < e.RetrySec || e.ExpireSec > MaxExpireSec {
			return fmt.Errorf("pushover: emergency.expire_sec must be between retry_sec and %d", MaxExpireSec)
		}
	}
	return nil
}

// Options configures a Sink.
type Options struct {
	// Client sends the requests. Required. The sink uses a copy that never
	// follows redirects (push.NoRedirects).
	Client *http.Client
	// BaseURL replaces BaseURL, for tests against a fake; "" = BaseURL.
	BaseURL string
	// AllowPlainHTTP, if set, allows an http:// BaseURL whose hostname it
	// returns true for. nil = https only.
	AllowPlainHTTP func(host string) bool
	// Timeout bounds one request; 0 = push.RequestTimeout.
	Timeout time.Duration
	// Now returns the current time; time.Now if nil.
	Now func() time.Time
}

// Sink is a sink.Sink posting to one Pushover user or group. It is safe
// for concurrent use; it keeps no per-message state.
type Sink struct {
	base   string
	cfg    Config
	client *push.Client
}

var (
	_ sink.Sink   = (*Sink)(nil)
	_ sink.Tester = (*Sink)(nil)
)

// New checks cfg and opts and returns the Sink. It makes no request.
func New(cfg Config, opts Options) (*Sink, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	raw := opts.BaseURL
	if raw == "" {
		raw = BaseURL
	}
	base, err := push.ParseServerURL(raw, opts.AllowPlainHTTP)
	if err != nil {
		return nil, fmt.Errorf("pushover: base URL %w", err)
	}
	if opts.Client == nil {
		return nil, errors.New("pushover: client is required")
	}
	c, err := push.NewClient(opts.Client, push.ClientOptions{Service: "pushover", UserAgent: UserAgent, Timeout: opts.Timeout, Now: opts.Now})
	if err != nil {
		return nil, err
	}
	if cfg.Emergency != nil {
		e := *cfg.Emergency
		cfg.Emergency = &e // the caller's value may change later
	}
	return &Sink{base: base, cfg: cfg, client: c}, nil
}

// message is the messages.json body.
type message struct {
	Token    string `json:"token"`
	User     string `json:"user"`
	Title    string `json:"title"`
	Message  string `json:"message"`
	Priority int    `json:"priority"`
	Device   string `json:"device,omitempty"`
	Retry    int    `json:"retry,omitempty"`
	Expire   int    `json:"expire,omitempty"`
}

// answer is Pushover's reply, success or failure.
type answer struct {
	Status  int    `json:"status"`
	Request string `json:"request"`
	Receipt string `json:"receipt"`
	User    string `json:"user"`
	Token   string `json:"token"`
}

// Open implements sink.Sink: it posts a message and returns its ID.
func (s *Sink) Open(ctx context.Context, issue protocol.Issue, _ bool) (sink.MessageID, error) {
	return s.postIssue(ctx, "open", push.Opened, issue)
}

// Update implements sink.Sink: an escalation (notify) cancels msg's
// emergency receipt, if any, then posts a new message and returns its ID;
// any other update sends nothing and returns msg.
func (s *Sink) Update(ctx context.Context, msg sink.MessageID, issue protocol.Issue, notify bool) (sink.MessageID, error) {
	receipt, err := checkMessageID(msg)
	if err != nil {
		return "", err
	}
	if !notify {
		// A de-escalation stops the emergency alert from repeating for an
		// issue that is no longer critical, and marks the receipt
		// cancelled so later updates don't cancel it again.
		if receipt != "" && issue.Severity != protocol.SeverityCritical {
			if err := s.cancel(ctx, receipt); err != nil {
				return "", err
			}
			return sink.MessageID(cancelledPrefix + receipt), nil
		}
		return msg, nil
	}
	if err := s.cancel(ctx, receipt); err != nil {
		return "", err
	}
	return s.postIssue(ctx, "escalate", push.Escalated, issue)
}

// Refresh implements sink.Sink: it returns msg and sends nothing.
func (s *Sink) Refresh(_ context.Context, msg sink.MessageID, _ time.Time, _ protocol.Issue) (sink.MessageID, error) {
	if _, err := checkMessageID(msg); err != nil {
		return "", err
	}
	return msg, nil
}

// Resolve implements sink.Sink: it cancels msg's emergency receipt, if
// any, then posts a quiet "Resolved" notice for a real resolve.
func (s *Sink) Resolve(ctx context.Context, msg sink.MessageID, issue protocol.Issue) error {
	receipt, err := checkMessageID(msg)
	if err != nil {
		return err
	}
	if err := s.cancel(ctx, receipt); err != nil {
		return err
	}
	if sink.Withdrawn(issue) {
		return nil
	}
	_, err = s.post(ctx, "resolve", push.Format(push.Resolved, issue, Limits), min(ResolvedPriority, s.cfg.Priorities.Info), false)
	return err
}

// SendTest implements sink.Tester: one message at priority 0.
func (s *Sink) SendTest(ctx context.Context) error {
	_, err := s.post(ctx, "test", push.TestText(Limits), TestPriority, false)
	return err
}

func (s *Sink) postIssue(ctx context.Context, op string, ev push.Event, issue protocol.Issue) (sink.MessageID, error) {
	prio := s.cfg.Priorities.For(issue.Severity)
	if issue.Severity == protocol.SeverityCritical && s.cfg.Emergency != nil {
		prio = EmergencyPriority
	}
	return s.post(ctx, op, push.Format(ev, issue, Limits), prio, true)
}

// post sends one message. With needID it returns the message's ID and
// refuses an answer without one; otherwise any 2xx is a success.
func (s *Sink) post(ctx context.Context, op string, t push.Text, prio int, needID bool) (sink.MessageID, error) {
	m := message{Token: s.cfg.APIToken, User: s.cfg.UserKey, Title: t.Title, Message: t.Message, Priority: prio, Device: s.cfg.Device}
	if prio == EmergencyPriority {
		m.Retry, m.Expire = s.cfg.Emergency.RetrySec, s.cfg.Emergency.ExpireSec
	}
	resp, err := s.client.Do(ctx, op, push.Request{Method: http.MethodPost, URL: s.base + "/1/messages.json", JSON: m})
	if err != nil {
		return "", classify(resp, err)
	}
	if !needID {
		return "", nil
	}
	var a answer
	if err := s.client.DecodeJSON(op, resp, &a); err != nil {
		return "", err
	}
	if a.Status != 1 {
		return "", s.client.Unexpected(op, resp.StatusCode)
	}
	if prio == EmergencyPriority {
		if !receiptRE.MatchString(a.Receipt) {
			return "", s.client.Unexpected(op, resp.StatusCode)
		}
		return sink.MessageID(receiptPrefix + a.Receipt), nil
	}
	if !requestRE.MatchString(a.Request) {
		return "", s.client.Unexpected(op, resp.StatusCode)
	}
	return sink.MessageID(requestPrefix + a.Request), nil
}

// cancel cancels an emergency receipt ("" = none), form-encoded as the
// receipts API documents. It counts as done when Pushover accepts it, or
// refuses the receipt itself: a 404, or a 4xx whose JSON names the receipt
// ("receipt": "not found"/"invalid", for an expired, unknown or already
// cancelled one). Every other answer is an error, so the caller retries:
// a transport failure or a temporary status (408, 425, 429, 5xx), and
// also any other refusal (an invalid token, a malformed request), which
// is permanent and shows in the sink's status instead of being hidden.
func (s *Sink) cancel(ctx context.Context, receipt string) error {
	if receipt == "" {
		return nil
	}
	resp, err := s.client.Do(ctx, "cancel", push.Request{
		Method: http.MethodPost,
		URL:    s.base + "/1/receipts/" + url.PathEscape(receipt) + "/cancel.json",
		Form:   url.Values{"token": {s.cfg.APIToken}},
	})
	if err == nil || receiptRefused(resp, err) {
		return nil
	}
	return classify(resp, err)
}

// receiptRefused reports a cancel refused because of the receipt.
func receiptRefused(resp *push.Response, err error) bool {
	var he *push.HTTPError
	if resp == nil || !errors.As(err, &he) || he.StatusCode < 400 || he.StatusCode >= 500 {
		return false
	}
	if he.StatusCode == http.StatusNotFound {
		return true
	}
	var a answer
	return !resp.Truncated && json.Unmarshal(resp.Body, &a) == nil && a.Status == 0 && a.Receipt != ""
}

// classify sets the kind of a failed answer: a body naming the token or
// user invalid is auth_failed; any other 4xx but 401, 403, 408, 425 and
// 429 is rejected.
func classify(resp *push.Response, err error) error {
	var he *push.HTTPError
	if resp == nil || !errors.As(err, &he) || he.StatusCode < 400 || he.StatusCode >= 500 {
		return err
	}
	var a answer
	if !resp.Truncated && json.Unmarshal(resp.Body, &a) == nil && (a.Token == "invalid" || a.User == "invalid") {
		he.Kind = api.SinkAuthFailed
		return err
	}
	switch he.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusRequestTimeout, http.StatusTooEarly, http.StatusTooManyRequests:
	default:
		he.Kind = api.SinkRejected
	}
	return err
}

const (
	requestPrefix = "pushover:m:"
	receiptPrefix = "pushover:r:"
	// cancelledPrefix marks a receipt a de-escalation cancelled: well
	// formed, with nothing left to cancel.
	cancelledPrefix = "pushover:x:"
)

var (
	requestRE = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
	receiptRE = regexp.MustCompile(`^[A-Za-z0-9]{1,64}$`)
)

// checkMessageID returns the receipt of a well-formed emergency ID, ""
// for a well-formed plain or cancelled one.
func checkMessageID(msg sink.MessageID) (receipt string, err error) {
	if r, ok := strings.CutPrefix(string(msg), receiptPrefix); ok && receiptRE.MatchString(r) {
		return r, nil
	}
	if r, ok := strings.CutPrefix(string(msg), cancelledPrefix); ok && receiptRE.MatchString(r) {
		return "", nil
	}
	if r, ok := strings.CutPrefix(string(msg), requestPrefix); ok && requestRE.MatchString(r) {
		return "", nil
	}
	return "", fmt.Errorf("pushover: %w", sink.ErrInvalidMessageID)
}

// String prints c with the user key and API token redacted.
func (c Config) String() string {
	em := "nil"
	if c.Emergency != nil {
		em = fmt.Sprintf("&%+v", *c.Emergency)
	}
	return fmt.Sprintf("pushover.Config{UserKey:%s, APIToken:%s, Device:%q, Priorities:%+v, Emergency:%s}",
		push.Redacted(c.UserKey), push.Redacted(c.APIToken), c.Device, c.Priorities, em)
}

// GoString prints c like String, for %#v.
func (c Config) GoString() string { return c.String() }

// String prints s with the user key and API token redacted.
func (s *Sink) String() string {
	return "pushover.Sink{BaseURL:" + fmt.Sprintf("%q", s.base) + ", Config:" + s.cfg.String() + "}"
}

// GoString prints s like String, for %#v.
func (s *Sink) GoString() string { return s.String() }
