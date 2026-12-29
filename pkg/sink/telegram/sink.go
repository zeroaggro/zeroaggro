package telegram

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

// DefaultRotateAfter is the default message age at which Refresh rotates a
// message. It leaves a 4-hour margin before Telegram's 48-hour delete limit.
const DefaultRotateAfter = 44 * time.Hour

// deleteLimit is the age after which Telegram refuses deleteMessage.
const deleteLimit = 48 * time.Hour

// rollbackTimeout bounds the rollback delete, which ignores the caller's
// cancellation so that a cancelled call still cleans up its new message.
const rollbackTimeout = 10 * time.Second

// Options configures a Sink.
type Options struct {
	// ChatID is the chat to send to. Required (non-zero).
	ChatID int64
	// RotateAfter is the message age at which Refresh rotates. Zero means
	// DefaultRotateAfter; otherwise it must be in (0, 48h).
	RotateAfter time.Duration
	// Now returns the current time; time.Now if nil.
	Now func() time.Time
}

// Sink is a sink.Sink that shows issues in one Telegram chat. It is safe for
// concurrent use; it keeps no per-message state.
type Sink struct {
	c      *Client
	chatID int64
	rotate time.Duration
	now    func() time.Time
}

var (
	_ sink.Sink   = (*Sink)(nil)
	_ sink.Tester = (*Sink)(nil)
)

// NewSink returns a Sink that sends to opts.ChatID through c.
func NewSink(c *Client, opts Options) (*Sink, error) {
	if c == nil {
		return nil, errors.New("telegram: client is required")
	}
	if opts.ChatID == 0 {
		return nil, errors.New("telegram: chat ID is required")
	}
	rotate := opts.RotateAfter
	if rotate == 0 {
		rotate = DefaultRotateAfter
	}
	if rotate < 0 || rotate >= deleteLimit {
		return nil, fmt.Errorf("telegram: RotateAfter must be in (0, %s)", deleteLimit)
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &Sink{c: c, chatID: opts.ChatID, rotate: rotate, now: now}, nil
}

// ChatID returns the chat the sink sends to.
func (s *Sink) ChatID() int64 { return s.chatID }

// Open implements sink.Sink: it sends a new message, loud if notify is set.
func (s *Sink) Open(ctx context.Context, issue protocol.Issue, notify bool) (sink.MessageID, error) {
	id, err := s.c.sendMessage(ctx, s.chatID, renderIssue(issue), !notify)
	if err != nil {
		return "", err
	}
	return formatMessageID(id), nil
}

// SendTest implements sink.Tester: it sends one test message to the chat,
// with a notification. The message is not tracked: it stays in the chat
// until someone deletes it.
func (s *Sink) SendTest(ctx context.Context) error {
	_, err := s.c.sendMessage(ctx, s.chatID, testText, false)
	return err
}

// Update implements sink.Sink. Without notify it edits msg in place: a
// missing message is replaced by a fresh silent one, and a message Telegram
// permanently refuses to edit is replaced silently like a rotation. With
// notify it sends a new loud message and removes msg, rolling the new message
// back if msg cannot be removed (see the package doc).
func (s *Sink) Update(ctx context.Context, msg sink.MessageID, issue protocol.Issue, notify bool) (sink.MessageID, error) {
	old, err := parseMessageID(msg)
	if err != nil {
		return "", err
	}
	if notify {
		return s.replace(ctx, old, issue, false)
	}
	text := renderIssue(issue)
	err = s.c.editMessageText(ctx, s.chatID, old, text)
	switch {
	case err == nil, hasDescription(err, descNotModified):
		return msg, nil
	case hasDescription(err, descEditNotFound):
		id, err := s.c.sendMessage(ctx, s.chatID, text, true)
		if err != nil {
			return "", err
		}
		return formatMessageID(id), nil
	case !temporary(err):
		// E.g. "message can't be edited": retrying the edit never helps.
		return s.replace(ctx, old, issue, true)
	default:
		return "", err
	}
}

// Refresh implements sink.Sink. A message younger than RotateAfter is kept
// without any HTTP call; an older one is replaced by a silent copy.
func (s *Sink) Refresh(ctx context.Context, msg sink.MessageID, postedAt time.Time, issue protocol.Issue) (sink.MessageID, error) {
	old, err := parseMessageID(msg)
	if err != nil {
		return "", err
	}
	if s.now().Sub(postedAt) < s.rotate {
		return msg, nil
	}
	return s.replace(ctx, old, issue, true)
}

// Resolve implements sink.Sink: it deletes msg, or edits it to a resolved
// rendering if Telegram refuses the delete permanently.
func (s *Sink) Resolve(ctx context.Context, msg sink.MessageID, issue protocol.Issue) error {
	id, err := parseMessageID(msg)
	if err != nil {
		return err
	}
	return s.remove(ctx, id, renderResolved(issue))
}

// replace sends issue as a new message and removes old. If old cannot be
// removed because of a temporary error, the new message is deleted again
// and the error returned; if that rollback fails, the new ID is returned
// with a nil error (see "Rollback" in the package doc).
func (s *Sink) replace(ctx context.Context, old int64, issue protocol.Issue, silent bool) (sink.MessageID, error) {
	id, err := s.c.sendMessage(ctx, s.chatID, renderIssue(issue), silent)
	if err != nil {
		return "", err
	}
	err = s.remove(ctx, old, renderSuperseded(issue))
	if err == nil || !temporary(err) {
		return formatMessageID(id), nil
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
	defer cancel()
	if rerr := s.c.deleteMessage(rctx, s.chatID, id); rerr != nil && !hasDescription(rerr, descDeleteNotFound) {
		return formatMessageID(id), nil
	}
	return "", err
}

// remove deletes msg. A message that is already gone counts as removed. A
// permanent refusal falls back to editing msg to fallback; temporary
// failures are returned without editing.
func (s *Sink) remove(ctx context.Context, msg int64, fallback string) error {
	err := s.c.deleteMessage(ctx, s.chatID, msg)
	if err == nil || hasDescription(err, descDeleteNotFound) {
		return nil
	}
	if temporary(err) {
		return err
	}
	err = s.c.editMessageText(ctx, s.chatID, msg, fallback)
	if err == nil || hasDescription(err, descNotModified) || hasDescription(err, descEditNotFound) {
		return nil
	}
	return err
}

// parseMessageID parses a sink.MessageID strictly: a positive decimal
// integer in canonical form. Anything else wraps sink.ErrInvalidMessageID.
func parseMessageID(msg sink.MessageID) (int64, error) {
	id, err := strconv.ParseInt(string(msg), 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != string(msg) {
		return 0, fmt.Errorf("telegram: %w %q", sink.ErrInvalidMessageID, string(msg))
	}
	return id, nil
}

func formatMessageID(id int64) sink.MessageID {
	return sink.MessageID(strconv.FormatInt(id, 10))
}
