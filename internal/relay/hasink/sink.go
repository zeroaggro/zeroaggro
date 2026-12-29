// Package hasink implements sink.Sink as Home Assistant persistent
// notifications, with an opt-in phone push through one notify service
// (issue #147). It is relay-only: the long-lived access token never leaves
// the relay, and cloud/ cannot import an internal relay package.
//
// # Model
//
// Every occurrence has its own notification_id ("zeroaggro_" + 22
// characters of [a-z2-7]), derived from the sink ID and the occurrence
// (project, source, stable key, first_seen_at) by a domain-separated
// SHA-256, so the raw key never reaches Home Assistant. The sink.MessageID
// is "ha:" + that ID. persistent_notification.create with an existing ID
// replaces the notification in place, so a retried Open replaces what an
// earlier attempt left, and a later occurrence of the same key gets a new
// notification.
//
//   - Open calls persistent_notification.create under the occurrence's ID.
//     If a notify service is configured and the open is loud (notify) and
//     critical, it then calls notify.<service> with the same text.
//   - Update calls create with msg's ID, and notify.<service> only on an
//     escalation (notify) to critical. It returns msg. A notification the
//     user dismissed therefore comes back at the issue's next update.
//   - The notification is the message; the push is secondary. Once the
//     create succeeded, a push that Home Assistant answered with an error
//     (any result code, an auth refusal) or that failed locally is logged
//     as a WARN (sink ID, op and kind only) and the call succeeds, keeping
//     the notification: retrying would hide it and push again. Only a
//     transport failure of the push (the connection dropped, the deadline
//     passed, nothing answered) fails the call, so the engine retries.
//   - If an Open fails after its create was sent and Home Assistant did
//     not answer the failure (a refused create left nothing), it dismisses
//     the notification on a new connection, detached from ctx's
//     cancellation and bounded by RollbackTimeout, so an error leaves no
//     new message live as far as Home Assistant is reachable (sink.Sink's
//     contract). If the rollback fails too, Open returns the message ID
//     with the error: the caller stores it, so a retry replaces the
//     notification and a resolve that comes first dismisses it.
//   - Resolve calls persistent_notification.dismiss, for a real resolve and
//     a withdrawal (sink.Withdrawn) alike: the message is removed. It never
//     pushes.
//   - Refresh re-creates a notification that a Home Assistant restart lost
//     (Lost), silently and under its own ID, so it never makes a duplicate.
//     For any other message it sends nothing. It returns msg either way.
//   - Watch follows Home Assistant's notifications to tell a lost one from
//     one the user dismissed (watch.go).
//   - SendTest calls create with the fixed ID "zeroaggro_test" (a repeat
//     replaces it) and, if configured, one notify.<service> test push, so
//     a mistyped service fails the test (SendTest returns push errors).
//
// Update, Refresh and Resolve reject a msg that is not a well-formed "ha:"
// ID with an error wrapping sink.ErrInvalidMessageID, before any call.
//
// # Transport and errors
//
// Each method opens one authenticated WebSocket connection through
// haclient.Client.Do (all its service calls on it), bounded by Timeout
// unless ctx is tighter. The sink can only call persistent_notification
// create/dismiss and the one configured notify service. Failures are
// *Error (see kindOf). A not_found (an unknown service; service_not_found
// is accepted as an alias) while Home Assistant is not RUNNING (get_config
// on the same connection) is unreachable, so it is retried. No error, log
// line or printed value holds the token or Home Assistant's message texts.
//
// # Templates
//
// Home Assistant renders a notify service's title and message as Jinja
// templates. Every text the sink sends has a zero-width space after each
// "{" that starts a delimiter ("{{", "{%", "{#"), so issue text is shown
// as written and never evaluated; the text is then clamped again.
package hasink

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/haclient"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
	"github.com/zeroaggro/zeroaggro/pkg/sink/push"
)

// RequestTimeout bounds one sink call (all its service calls).
const RequestTimeout = 10 * time.Second

// Limits bound a persistent notification's text.
var Limits = push.Limits{TitleRunes: 250, MessageBytes: 4096}

// PushLimits bound a notify push's text: mobile push payloads are small.
var PushLimits = push.Limits{TitleRunes: 100, MessageRunes: 500, MessageBytes: 1024}

// RollbackTimeout bounds the dismiss after a failed Open. It runs even
// after ctx is cancelled, so an engine shutdown during an Open's push may
// take up to this long more.
const RollbackTimeout = 5 * time.Second

// TestNotificationID is the notification_id of SendTest's notification.
const TestNotificationID = "zeroaggro_test"

const (
	pnDomain        = "persistent_notification"
	notifyDomain    = "notify"
	messageIDPrefix = "ha:"
	idPrefix        = "zeroaggro_"
	idRandLen       = 22
	idAlphabet      = "abcdefghijklmnopqrstuvwxyz234567"
	idHashDomain    = "zeroaggro/ha-notification/v1"
)

var notifyServiceRE = regexp.MustCompile(`^notify\.[a-z0-9_]{1,64}$`)

// ValidateNotifyService checks a notify_service value: "notify.<name>"
// with name 1 to 64 of [a-z0-9_], and not notify.persistent_notification
// (the sink already creates those). "" (none) is valid. The error never
// holds the value.
func ValidateNotifyService(s string) error {
	switch {
	case s == "":
		return nil
	case !notifyServiceRE.MatchString(s):
		return errors.New(`must be "notify.<service>" with 1 to 64 of a-z, 0-9 and _`)
	case s == notifyDomain+"."+pnDomain:
		return errors.New("must not be notify.persistent_notification; the sink always creates a persistent notification")
	}
	return nil
}

// Options configures a Sink.
type Options struct {
	// ID is the sink's ID; it is part of every notification_id, so two
	// sinks on one Home Assistant never share a notification. Required.
	ID string
	// Conn is the compiled connection (a collector's or the sink's own).
	// Required.
	Conn *haclient.Settings
	// NotifyService is the optional "notify.<service>" that pushes loud
	// critical alerts (ValidateNotifyService); "" = none.
	NotifyService string
	// Timeout bounds one sink call; 0 = RequestTimeout.
	Timeout time.Duration
	// ReconnectDelay is Watch's first delay before it reconnects, doubled up
	// to MaxReconnectDelay; 0 = DefaultReconnectDelay.
	ReconnectDelay time.Duration
	// Logger receives the WARN of a refused push; slog.Default() if nil.
	Logger *slog.Logger
}

// Sink is a sink.Sink of one Home Assistant instance. It is safe for
// concurrent use. The caller owns the messages; the sink only remembers,
// in memory, what Watch saw.
type Sink struct {
	id      string
	origin  string
	client  *haclient.Client
	notify  string // service name below the notify domain, "" = none
	timeout time.Duration
	log     *slog.Logger

	reconnect time.Duration
	seen      *observed
}

var (
	_ sink.Sink   = (*Sink)(nil)
	_ sink.Tester = (*Sink)(nil)
)

// New checks o and returns the Sink. It makes no call.
func New(o Options) (*Sink, error) {
	if o.Conn == nil {
		return nil, errors.New("home_assistant: connection is required")
	}
	if o.ID == "" {
		return nil, errors.New("home_assistant: sink ID is required")
	}
	if err := ValidateNotifyService(o.NotifyService); err != nil {
		return nil, fmt.Errorf("home_assistant: notify_service %w", err)
	}
	s := &Sink{
		id:      o.ID,
		origin:  o.Conn.Origin(),
		client:  haclient.New(o.Conn),
		notify:  strings.TrimPrefix(o.NotifyService, notifyDomain+"."),
		timeout: o.Timeout,
		log:     o.Logger,

		reconnect: o.ReconnectDelay,
		seen:      &observed{},
	}
	if s.reconnect <= 0 {
		s.reconnect = DefaultReconnectDelay
	}
	if s.timeout <= 0 {
		s.timeout = RequestTimeout
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	return s, nil
}

// createData is persistent_notification.create's service data.
type createData struct {
	NotificationID string `json:"notification_id"`
	Title          string `json:"title"`
	Message        string `json:"message"`
}

// dismissData is persistent_notification.dismiss's service data.
type dismissData struct {
	NotificationID string `json:"notification_id"`
}

// notifyData is a notify service's data.
type notifyData struct {
	Title   string `json:"title"`
	Message string `json:"message"`
}

// Open implements sink.Sink. With an error it returns the notification's ID
// if the notification may still be there (its rollback failed).
func (s *Sink) Open(ctx context.Context, issue protocol.Issue, notify bool) (sink.MessageID, error) {
	id := s.notificationID(issue)
	loud := s.pushes(notify, issue)
	sent := false
	err := s.call(ctx, "open", func(ctx context.Context, c *haclient.Conn) error {
		sent = true
		if err := s.create(ctx, c, id, text(issue, false, Limits)); err != nil {
			return err
		}
		if !loud {
			return nil
		}
		return s.pushOrWarn(ctx, c, "open", text(issue, false, PushLimits))
	})
	if err != nil {
		if sent && !answered(err) && !s.rollback(ctx, id) {
			return messageID(id), err
		}
		return "", err
	}
	return messageID(id), nil
}

// Update implements sink.Sink: it replaces the notification msg, and on
// an escalation (notify) to critical also pushes. It returns msg.
func (s *Sink) Update(ctx context.Context, msg sink.MessageID, issue protocol.Issue, notify bool) (sink.MessageID, error) {
	id, err := checkMessageID(msg)
	if err != nil {
		return "", err
	}
	err = s.call(ctx, "update", func(ctx context.Context, c *haclient.Conn) error {
		if err := s.create(ctx, c, id, text(issue, notify, Limits)); err != nil {
			return err
		}
		if s.pushes(notify, issue) {
			// A transient failure is retried: the notification is already
			// replaced in place, and the retry replaces it again.
			return s.pushOrWarn(ctx, c, "update", text(issue, true, PushLimits))
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return msg, nil
}

// Refresh implements sink.Sink: it re-creates the notification msg if a
// Home Assistant restart lost it, without a push, and otherwise sends
// nothing. It returns msg.
func (s *Sink) Refresh(ctx context.Context, msg sink.MessageID, _ time.Time, issue protocol.Issue) (sink.MessageID, error) {
	id, err := checkMessageID(msg)
	if err != nil {
		return "", err
	}
	if !s.seen.isLost(id) {
		return msg, nil
	}
	err = s.call(ctx, "refresh", func(ctx context.Context, c *haclient.Conn) error {
		return s.create(ctx, c, id, text(issue, false, Limits))
	})
	if err != nil {
		return "", err
	}
	return msg, nil
}

// Resolve implements sink.Sink: it dismisses the notification, for a real
// resolve and a withdrawal alike.
func (s *Sink) Resolve(ctx context.Context, msg sink.MessageID, _ protocol.Issue) error {
	id, err := checkMessageID(msg)
	if err != nil {
		return err
	}
	err = s.call(ctx, "resolve", func(ctx context.Context, c *haclient.Conn) error {
		return c.CallService(ctx, pnDomain, "dismiss", dismissData{NotificationID: id})
	})
	if err == nil {
		s.seen.resolved(id)
	}
	return err
}

// SendTest implements sink.Tester.
func (s *Sink) SendTest(ctx context.Context) error {
	return s.call(ctx, "test", func(ctx context.Context, c *haclient.Conn) error {
		if err := s.create(ctx, c, TestNotificationID, plain(push.TestText(Limits), Limits)); err != nil {
			return err
		}
		if s.notify == "" {
			return nil
		}
		return s.push(ctx, c, plain(push.TestText(PushLimits), PushLimits))
	})
}

// call runs fn on one connection, bounded by s.timeout, and wraps its
// error. A not_found while Home Assistant has not started (its services
// load late) is reported as CheckRunning's unreachable instead, so the
// call is retried.
func (s *Sink) call(ctx context.Context, op string, fn func(context.Context, *haclient.Conn) error) error {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	err := s.client.Do(ctx, func(c *haclient.Conn) error {
		return notStarted(ctx, c, fn(ctx, c))
	})
	return wrap(op, err)
}

// notStarted returns CheckRunning's unreachable or timeout error in place
// of a not_found err while Home Assistant has not started, and err
// otherwise.
func notStarted(ctx context.Context, c *haclient.Conn, err error) error {
	var he *haclient.Error
	if errors.As(err, &he) && he.Kind == haclient.KindNotFound {
		var re *haclient.Error
		if cr := c.CheckRunning(ctx); errors.As(cr, &re) && (re.Kind == haclient.KindUnreachable || re.Kind == haclient.KindTimeout) {
			return re
		}
	}
	return err
}

// pushOrWarn pushes t. A failure Home Assistant answered (or a local
// one) is logged as a WARN (sink ID, op and kind only) and dropped, so
// the notification stays; a transport failure is returned.
func (s *Sink) pushOrWarn(ctx context.Context, c *haclient.Conn, op string, t push.Text) error {
	err := s.push(ctx, c, t)
	if err == nil {
		return nil
	}
	if w := wrap(op, err); answered(w) {
		s.log.Warn("home_assistant: notify service refused the push; the notification stays",
			"sink", s.id, "op", op, "kind", string(kindName(w)))
		return nil
	}
	return err
}

// rollback dismisses the notification id after a failed Open, on a new
// connection (the old one may be gone with ctx's deadline) and detached
// from ctx's cancellation, bounded by RollbackTimeout. It reports whether
// Home Assistant confirmed the dismiss.
func (s *Sink) rollback(ctx context.Context, id string) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), RollbackTimeout)
	defer cancel()
	err := s.client.Do(ctx, func(c *haclient.Conn) error {
		return c.CallService(ctx, pnDomain, "dismiss", dismissData{NotificationID: id})
	})
	if err != nil {
		s.log.Warn("home_assistant: could not dismiss the notification of a failed open; a retry replaces it, a resolve dismisses it",
			"sink", s.id, "kind", string(kindName(wrap("rollback", err))))
	}
	return err == nil
}

// pushes reports whether a loud (notify) event for issue also pushes:
// only with a notify service, and only for a critical issue.
func (s *Sink) pushes(notify bool, issue protocol.Issue) bool {
	return s.notify != "" && notify && issue.Severity == protocol.SeverityCritical
}

func (s *Sink) create(ctx context.Context, c *haclient.Conn, id string, t push.Text) error {
	s.seen.creating(id)
	err := c.CallService(ctx, pnDomain, "create", createData{NotificationID: id, Title: t.Title, Message: t.Message})
	if err == nil {
		s.seen.created(id)
	}
	return err
}

func (s *Sink) push(ctx context.Context, c *haclient.Conn, t push.Text) error {
	return c.CallService(ctx, notifyDomain, s.notify, notifyData{Title: t.Title, Message: t.Message})
}

// text renders issue's text within lim: an escalation's (escalated) or
// the plain current state's.
func text(issue protocol.Issue, escalated bool, lim push.Limits) push.Text {
	ev := push.Opened
	if escalated {
		ev = push.Escalated
	}
	return plain(push.Format(ev, issue, lim), lim)
}

// plain makes t inert as a Home Assistant template and clamps it to lim
// again. The notify services render title and message as Jinja templates,
// and issue text comes from outside (a mail subject, an HTTP body), so
// "{{ states('lock.front') }}" in a title would read Home Assistant's
// state into the push, or fail it. untemplate breaks every delimiter.
func plain(t push.Text, lim push.Limits) push.Text {
	return lim.Clamp(push.Text{Title: untemplate(t.Title), Message: untemplate(t.Message)})
}

// templateBreak goes between the two characters of a Jinja delimiter. It
// is invisible where the text is shown.
const templateBreak = "\u200b"

// untemplate puts templateBreak after every "{" followed by "{", "%" or
// "#", so s holds no "{{", "{%" or "{#". Cutting the result afterwards
// cannot form one again.
func untemplate(s string) string {
	if !strings.Contains(s, "{") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	for i := 0; i < len(s); i++ {
		b.WriteByte(s[i])
		if s[i] == '{' && i+1 < len(s) && strings.IndexByte("{%#", s[i+1]) >= 0 {
			b.WriteString(templateBreak)
		}
	}
	return b.String()
}

// notificationID returns the occurrence's notification_id: "zeroaggro_"
// + the first 22 characters of the lower-case base32 SHA-256 of the sink
// ID and the occurrence (project, source, stable key, first_seen_at in
// RFC 3339 UTC with nanoseconds), each part NUL-terminated after a domain
// tag.
func (s *Sink) notificationID(issue protocol.Issue) string {
	h := sha256.New()
	for _, part := range []string{
		idHashDomain, s.id, string(issue.ProjectID), string(issue.SourceID), string(issue.StableKey),
		issue.FirstSeenAt.UTC().Format(time.RFC3339Nano),
	} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	enc := base32.NewEncoding(idAlphabet).WithPadding(base32.NoPadding).EncodeToString(h.Sum(nil))
	return idPrefix + enc[:idRandLen]
}

// messageID is the sink.MessageID of the notification id.
func messageID(id string) sink.MessageID { return sink.MessageID(messageIDPrefix + id) }

// checkMessageID returns the notification_id of a well-formed "ha:" ID.
func checkMessageID(msg sink.MessageID) (string, error) {
	id, ok := strings.CutPrefix(string(msg), messageIDPrefix)
	rnd, pre := strings.CutPrefix(id, idPrefix)
	if !ok || !pre || len(rnd) != idRandLen || strings.ContainsFunc(rnd, func(r rune) bool { return !strings.ContainsRune(idAlphabet, r) }) {
		return "", fmt.Errorf("home_assistant: %w", sink.ErrInvalidMessageID)
	}
	return id, nil
}

// String, GoString, Format and LogValue print only the origin and the
// notify service; the client holds the token.
func (s *Sink) String() string {
	n := "none"
	if s.notify != "" {
		n = notifyDomain + "." + s.notify
	}
	return "hasink.Sink{" + s.origin + ", notify:" + n + "}"
}
func (s *Sink) GoString() string { return s.String() }
func (s *Sink) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, s.String())
}
func (s *Sink) LogValue() slog.Value { return slog.StringValue(s.String()) }
