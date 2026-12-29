package email

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/mail"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

// Options configures a Sink.
type Options struct {
	// Mailer sends the mails. Required.
	Mailer mail.Mailer
	// Recipients returns the addresses to mail, asked once per send (so
	// the cloud can resolve project members' current verified addresses;
	// a fixed list returns itself). Required. It must return at most
	// mail.MaxRecipients distinct bare addresses (ValidateRecipients);
	// anything else fails the send with a permanent *Error wrapping
	// ErrInvalidRecipients that names the rule. No address fails the send
	// with ErrNoRecipients.
	Recipients func(ctx context.Context) ([]string, error)
	// SinkID is the sink's ID; it keys the thread IDs. Required.
	SinkID string
	// MessageIDDomain is the right side of every Message-ID (usually the
	// sender's domain): dot-atom text, e.g. "example.com". Required.
	MessageIDDomain string
	// IssueURL, if set, returns a link to the issue in ZeroAggro for the
	// mail body ("" = no link).
	IssueURL func(protocol.Issue) string
}

// Sink is a sink.Sink that mails one thread per issue occurrence. It is
// safe for concurrent use if Mailer and Recipients are; it keeps no
// per-message state.
type Sink struct {
	mailer     mail.Mailer
	recipients func(ctx context.Context) ([]string, error)
	sinkID     string
	domain     string
	issueURL   func(protocol.Issue) string
}

var (
	_ sink.Sink   = (*Sink)(nil)
	_ sink.Tester = (*Sink)(nil)
)

// New checks opts and returns the Sink. It sends nothing.
func New(opts Options) (*Sink, error) {
	switch {
	case opts.Mailer == nil:
		return nil, errors.New("email: mailer is required")
	case opts.Recipients == nil:
		return nil, errors.New("email: recipients func is required")
	case opts.SinkID == "":
		return nil, errors.New("email: sink ID is required")
	}
	// Check a full-length root ID, so a domain that fits a short ID but not
	// a real one is refused here rather than failing every Open.
	longest := "<" + idPrefix + strings.Repeat("0", idHexLen) + "." + strings.Repeat("0", idRandHexLen) + "@" + opts.MessageIDDomain + ">"
	if err := mail.ValidateMessageID(longest); err != nil {
		return nil, fmt.Errorf("email: message ID domain must be dot-atom text: %w", err)
	}
	return &Sink{
		mailer:     opts.Mailer,
		recipients: opts.Recipients,
		sinkID:     opts.SinkID,
		domain:     opts.MessageIDDomain,
		issueURL:   opts.IssueURL,
	}, nil
}

// Open implements sink.Sink: it sends the thread's root mail and returns
// its Message-ID. notify does not change the mail: every Open is one mail.
// Every Open gets a new Message-ID (an occurrence re-opened on this sink,
// e.g. after a withdrawal, must not reuse one: mail clients drop a mail
// whose Message-ID they already have); References names the occurrence's
// fixed thread anchor, so all its mails thread together.
func (s *Sink) Open(ctx context.Context, issue protocol.Issue, _ bool) (sink.MessageID, error) {
	anchor := s.threadKey(issue)
	root, err := rootID(anchor, s.domain)
	if err != nil {
		return "", err
	}
	m := s.message(issue, kindOpened)
	m.MessageID, m.References = root, []string{anchorID(anchor, s.domain)}
	if err := s.send(ctx, "open", m); err != nil {
		return "", err
	}
	return sink.MessageID(root), nil
}

// Update implements sink.Sink: an escalation (notify) is mailed as a reply
// to msg; any other update sends nothing. It returns msg.
func (s *Sink) Update(ctx context.Context, msg sink.MessageID, issue protocol.Issue, notify bool) (sink.MessageID, error) {
	if err := checkMessageID(msg); err != nil {
		return "", err
	}
	if !notify {
		return msg, nil
	}
	if err := s.send(ctx, "escalate", reply(msg, s.message(issue, kindEscalated))); err != nil {
		return "", err
	}
	return msg, nil
}

// Refresh implements sink.Sink: mail does not age, so it returns msg and
// sends nothing.
func (s *Sink) Refresh(_ context.Context, msg sink.MessageID, _ time.Time, _ protocol.Issue) (sink.MessageID, error) {
	if err := checkMessageID(msg); err != nil {
		return "", err
	}
	return msg, nil
}

// Resolve implements sink.Sink: a real resolve is mailed as a reply to
// msg; a withdrawal (sink.Withdrawn) sends nothing.
func (s *Sink) Resolve(ctx context.Context, msg sink.MessageID, issue protocol.Issue) error {
	if err := checkMessageID(msg); err != nil {
		return err
	}
	if sink.Withdrawn(issue) {
		return nil
	}
	return s.send(ctx, "resolve", reply(msg, s.message(issue, kindResolved)))
}

// SendTest implements sink.Tester: it mails one test message (TestSubject)
// to the recipients, as an automatic mail like every other. It names no
// issue and starts no thread: the mailer gives it a random Message-ID,
// with no In-Reply-To or References.
func (s *Sink) SendTest(ctx context.Context) error {
	return s.send(ctx, "test", mail.Message{Subject: TestSubject, Text: testBody, HTML: testHTML})
}

// message is the k mail about issue: its subject, text and HTML.
func (s *Sink) message(issue protocol.Issue, k kind) mail.Message {
	link := s.link(issue)
	return mail.Message{Subject: kindSubject(issue, k), Text: body(issue, k, link), HTML: bodyHTML(issue, k, link)}
}

// reply makes m a reply to the root mail root (a valid ID, see
// checkMessageID): In-Reply-To the root, References the thread anchor and
// the root.
func reply(root sink.MessageID, m mail.Message) mail.Message {
	key, domain := splitMessageID(root)
	m.InReplyTo = string(root)
	m.References = []string{anchorID(key, domain), string(root)}
	return m
}

// send resolves the recipients and sends m as an automatic mail.
func (s *Sink) send(ctx context.Context, op string, m mail.Message) error {
	to, err := s.recipients(ctx)
	if err != nil {
		return fmt.Errorf("email: %s: recipients: %w", op, err)
	}
	if len(to) == 0 {
		return &Error{Op: op, err: ErrNoRecipients}
	}
	if err := ValidateRecipients(to); err != nil {
		return &Error{Op: op, err: err}
	}
	m.To = to
	m.AutoSubmitted = mail.AutoGenerated
	if err := s.mailer.Send(ctx, m); err != nil {
		return &Error{Op: op, err: err}
	}
	return nil
}

func (s *Sink) link(issue protocol.Issue) string {
	if s.issueURL == nil {
		return ""
	}
	return s.issueURL(issue)
}

const (
	idPrefix     = "za-"
	idHexLen     = 32 // the thread key
	idRandHexLen = 16 // a root's random suffix
)

// threadKey is the occurrence's thread key on this sink: the first 32 hex
// digits of SHA-256(sink ID, NUL, issue ID, NUL, first_seen_at in RFC 3339
// UTC with nanoseconds). It is stable per occurrence, differs per sink and
// carries no personal data.
func (s *Sink) threadKey(issue protocol.Issue) string {
	h := sha256.Sum256([]byte(s.sinkID + "\x00" + issue.ID + "\x00" + issue.FirstSeenAt.UTC().Format(time.RFC3339Nano)))
	return hex.EncodeToString(h[:])[:idHexLen]
}

// anchorID is the thread anchor "<za-KEY@domain>": named in References by
// every mail of the occurrence, never sent as a Message-ID itself.
func anchorID(key, domain string) string {
	return "<" + idPrefix + key + "@" + domain + ">"
}

// rootID returns a new root Message-ID "<za-KEY.RAND@domain>", RAND being
// 16 random hex digits.
func rootID(key, domain string) (string, error) {
	var b [idRandHexLen / 2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("email: message ID: %w", err)
	}
	return "<" + idPrefix + key + "." + hex.EncodeToString(b[:]) + "@" + domain + ">", nil
}

// splitMessageID returns the thread key and domain of a root ID that
// passed checkMessageID.
func splitMessageID(msg sink.MessageID) (key, domain string) {
	left, domain, _ := strings.Cut(strings.TrimSuffix(strings.TrimPrefix(string(msg), "<"), ">"), "@")
	key, _, _ = strings.Cut(strings.TrimPrefix(left, idPrefix), ".")
	return key, domain
}

// checkMessageID accepts only a valid root ID "<za-KEY.RAND@domain>": 32
// and 16 lowercase hex digits.
func checkMessageID(msg sink.MessageID) error {
	invalid := fmt.Errorf("email: %w", sink.ErrInvalidMessageID)
	if mail.ValidateMessageID(string(msg)) != nil {
		return invalid
	}
	left, _, _ := strings.Cut(strings.TrimPrefix(string(msg), "<"), "@")
	rest, ok := strings.CutPrefix(left, idPrefix)
	key, rnd, dot := strings.Cut(rest, ".")
	if !ok || !dot || !isLowerHex(key, idHexLen) || !isLowerHex(rnd, idRandHexLen) {
		return invalid
	}
	return nil
}

func isLowerHex(s string, n int) bool {
	return len(s) == n && !strings.ContainsFunc(s, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'f')
	})
}
