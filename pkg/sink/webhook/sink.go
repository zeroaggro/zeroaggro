package webhook

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
	"github.com/zeroaggro/zeroaggro/pkg/sink/push"
)

// Request constants of schema v1.
const (
	// SchemaVersion is the payload's schema_version.
	SchemaVersion = 1
	// UserAgent is every request's User-Agent.
	UserAgent = "ZeroAggro-Webhook/1"
	// EventHeader carries the event name.
	EventHeader = "X-ZeroAggro-Event"
	// DeliveryHeader carries the delivery ID (also delivery_id in the body).
	DeliveryHeader = "X-ZeroAggro-Delivery"
	// RequestTimeout bounds one request, response included.
	RequestTimeout = 10 * time.Second
)

// maxDrainBytes bounds how much of a response body is read (and dropped).
const maxDrainBytes = 4 << 10

// Event is a payload's event name.
type Event string

// Events of schema v1.
const (
	EventOpened    Event = "issue.opened"
	EventUpdated   Event = "issue.updated"
	EventEscalated Event = "issue.escalated"
	EventResolved  Event = "issue.resolved"
	EventTest      Event = "sink.test"
)

// Payload is the JSON body of every request (schema v1). Receivers written
// in Go may decode into it.
type Payload struct {
	SchemaVersion int   `json:"schema_version"`
	Event         Event `json:"event"`
	// EventID identifies the event's content: EventIDFor(sink_id, event,
	// notify, issue). A retry of the same event carries the same event_id;
	// receivers deduplicate on it.
	EventID string `json:"event_id"`
	// DeliveryID is random per request (a retry gets a new one), for
	// correlating one request in logs.
	DeliveryID string `json:"delivery_id"`
	// SentAt is the request time, RFC 3339 UTC, whole seconds; equal to
	// the signature's t.
	SentAt time.Time `json:"sent_at"`
	// Notify is true if the event asks for a loud alert.
	Notify bool `json:"notify"`
	// SinkID is the sending sink's ID.
	SinkID string `json:"sink_id"`
	// Issue is the issue as of the event (a fixed synthetic one for
	// sink.test).
	Issue protocol.Issue `json:"issue"`
}

// Options configures a Sink.
type Options struct {
	// Client sends the requests. Required. The sink uses a shallow copy
	// whose CheckRedirect refuses every redirect; everything else (the
	// transport, its proxy and dialer) is the client's. Set the
	// transport's Proxy deliberately: a nil Transport means
	// http.DefaultTransport, which takes HTTP(S)_PROXY from the
	// environment.
	Client *http.Client
	// SinkID is the sink's ID, sent as sink_id. Required.
	SinkID string
	// AllowPlainHTTP, if set, allows an http:// URL whose hostname it
	// returns true for. nil = https only.
	AllowPlainHTTP func(host string) bool
	// Timeout bounds one request; 0 = RequestTimeout.
	Timeout time.Duration
	// Now returns the current time; time.Now if nil.
	Now func() time.Time
}

// Sink is a sink.Sink that posts every lifecycle event to one webhook URL.
// It is safe for concurrent use; it keeps no per-message state.
type Sink struct {
	url     string
	secret  string
	sinkID  string
	client  *http.Client
	timeout time.Duration
	now     func() time.Time
}

var (
	_ sink.Sink   = (*Sink)(nil)
	_ sink.Tester = (*Sink)(nil)
)

// New checks cfg (see Config.Validate, with opts.AllowPlainHTTP) and
// returns the Sink. It makes no request.
func New(cfg Config, opts Options) (*Sink, error) {
	if err := cfg.Validate(opts.AllowPlainHTTP); err != nil {
		return nil, err
	}
	if opts.Client == nil {
		return nil, errors.New("webhook: client is required")
	}
	if opts.SinkID == "" {
		return nil, errors.New("webhook: sink ID is required")
	}
	if opts.Timeout < 0 {
		return nil, errors.New("webhook: timeout must not be negative")
	}
	client := *opts.Client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = RequestTimeout
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &Sink{url: cfg.URL, secret: cfg.Secret, sinkID: opts.SinkID, client: &client, timeout: timeout, now: now}, nil
}

// Open implements sink.Sink: it posts issue.opened and returns the
// occurrence's "wh:" ID.
func (s *Sink) Open(ctx context.Context, issue protocol.Issue, notify bool) (sink.MessageID, error) {
	if err := s.post(ctx, EventOpened, notify, issue); err != nil {
		return "", err
	}
	return MessageIDFor(issue), nil
}

// Update implements sink.Sink: it posts issue.escalated (notify) or
// issue.updated and returns msg.
func (s *Sink) Update(ctx context.Context, msg sink.MessageID, issue protocol.Issue, notify bool) (sink.MessageID, error) {
	if err := checkMessageID(msg); err != nil {
		return "", err
	}
	ev := EventUpdated
	if notify {
		ev = EventEscalated
	}
	if err := s.post(ctx, ev, notify, issue); err != nil {
		return "", err
	}
	return msg, nil
}

// Refresh implements sink.Sink: nothing ages at a webhook, so it returns
// msg without a request.
func (s *Sink) Refresh(_ context.Context, msg sink.MessageID, _ time.Time, _ protocol.Issue) (sink.MessageID, error) {
	if err := checkMessageID(msg); err != nil {
		return "", err
	}
	return msg, nil
}

// Resolve implements sink.Sink: it posts issue.resolved for a real
// resolve; a withdrawal (sink.Withdrawn) posts nothing.
func (s *Sink) Resolve(ctx context.Context, msg sink.MessageID, issue protocol.Issue) error {
	if err := checkMessageID(msg); err != nil {
		return err
	}
	if sink.Withdrawn(issue) {
		return nil
	}
	return s.post(ctx, EventResolved, false, issue)
}

// SendTest posts a sink.test event carrying TestIssue (no real issue
// data), so a user can check the endpoint and its signature check.
func (s *Sink) SendTest(ctx context.Context) error {
	return s.post(ctx, EventTest, false, TestIssue(s.now()))
}

// TestIssue is the fixed synthetic issue of a sink.test payload, first
// and last seen at now (UTC, whole seconds).
func TestIssue(now time.Time) protocol.Issue {
	at := now.UTC().Truncate(time.Second)
	return protocol.Issue{
		ID:          "zeroaggro:test:sink-test",
		ProjectID:   "zeroaggro",
		SourceID:    "test",
		StableKey:   "sink-test",
		Severity:    protocol.SeverityInfo,
		Title:       "ZeroAggro test event",
		Detail:      "This is a test delivery. It does not describe a real issue.",
		RouteTags:   []string{},
		Status:      protocol.StatusOpen,
		FirstSeenAt: at,
		LastSeenAt:  at,
	}
}

// MessageIDFor returns the deterministic "wh:" message ID of issue's
// occurrence: "wh:" + the first 32 hex digits of SHA-256(issue ID, NUL,
// first_seen_at in RFC 3339 UTC with nanoseconds).
func MessageIDFor(issue protocol.Issue) sink.MessageID {
	h := sha256.Sum256([]byte(issue.ID + "\x00" + issue.FirstSeenAt.UTC().Format(time.RFC3339Nano)))
	return sink.MessageID(messageIDPrefix + hex.EncodeToString(h[:])[:messageIDHexLen])
}

const (
	messageIDPrefix = "wh:"
	messageIDHexLen = 32
)

// checkMessageID accepts only "wh:" + 32 lowercase hex digits.
func checkMessageID(msg sink.MessageID) error {
	h, ok := strings.CutPrefix(string(msg), messageIDPrefix)
	if !ok || len(h) != messageIDHexLen || strings.ContainsFunc(h, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'f')
	}) {
		return fmt.Errorf("webhook: %w", sink.ErrInvalidMessageID)
	}
	return nil
}

// post sends one signed request for ev and classifies the answer.
func (s *Sink) post(ctx context.Context, ev Event, notify bool, issue protocol.Issue) error {
	deliveryID, err := newDeliveryID()
	if err != nil {
		return err
	}
	eventID, err := EventIDFor(s.sinkID, ev, notify, issue)
	if err != nil {
		return fmt.Errorf("webhook: %s: encode payload: %w", ev, err)
	}
	sentAt := s.now().UTC().Truncate(time.Second)
	body, err := json.Marshal(Payload{
		SchemaVersion: SchemaVersion,
		Event:         ev,
		EventID:       eventID,
		DeliveryID:    deliveryID,
		SentAt:        sentAt,
		Notify:        notify,
		SinkID:        s.sinkID,
		Issue:         issue,
	})
	if err != nil {
		return fmt.Errorf("webhook: %s: encode payload: %w", ev, err)
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("webhook: %s: build request failed", ev)
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set(EventHeader, string(ev))
	req.Header.Set(DeliveryHeader, deliveryID)
	req.Header.Set(SignatureHeader, signatureHeader(s.secret, sentAt.Unix(), body))
	resp, err := s.client.Do(req)
	if err != nil {
		return &Error{Event: ev, err: err}
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrainBytes))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	e := &Error{Event: ev, StatusCode: resp.StatusCode}
	if resp.StatusCode == http.StatusTooManyRequests {
		e.retryAfter = push.ParseRetryAfter(resp.Header.Get("Retry-After"), s.now())
	}
	return e
}

// EventIDFor returns the event_id of an event: the first 32 hex digits of
// SHA-256(sink ID, NUL, event, NUL, notify as "true"/"false", NUL, the
// issue's JSON): it identifies the content, not the attempt. A re-send of
// the same content (a cloud retry, whose outbox row keeps the event's
// issue) gets the same ID; any change to the issue (every new event
// changes last_seen_at or content) gives a new one. A caller that
// re-sends with a newer issue state (the relay delivers the issue as
// stored now) gets a new ID.
func EventIDFor(sinkID string, ev Event, notify bool, issue protocol.Issue) (string, error) {
	is, err := json.Marshal(issue)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%t\x00", sinkID, ev, notify)
	h.Write(is)
	return hex.EncodeToString(h.Sum(nil))[:32], nil
}

// newDeliveryID returns a random delivery ID: 32 lowercase hex digits.
func newDeliveryID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("webhook: delivery ID: %w", err)
	}
	return hex.EncodeToString(b), nil
}
