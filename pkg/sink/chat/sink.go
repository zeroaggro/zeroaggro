package chat

import (
	"context"
	"errors"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

// Platform is one chat platform's message calls in one channel or room.
// See "Platform errors" in the package doc for the errors it returns.
type Platform interface {
	// Post posts m as a new message and returns its ID. loud asks for a
	// notification; a platform that cannot post silently ignores it.
	Post(ctx context.Context, m Message, loud bool) (sink.MessageID, error)
	// Edit replaces the content of message id with m, without notifying.
	Edit(ctx context.Context, id sink.MessageID, m Message) error
	// Delete removes message id.
	Delete(ctx context.Context, id sink.MessageID) error
	// ParseID checks that id is a message ID this platform can have
	// issued. It makes no call; an invalid id yields an error wrapping
	// sink.ErrInvalidMessageID.
	ParseID(id sink.MessageID) error
}

// ErrMessageGone is wrapped by a Platform error when the message to edit or
// delete does not exist.
var ErrMessageGone = errors.New("chat: message is gone")

// ErrRefused is wrapped by a Platform error when the platform refuses this
// edit or delete of this message for good.
var ErrRefused = errors.New("chat: refused for this message")

// rollbackTimeout bounds the rollback delete, which ignores the caller's
// cancellation so that a cancelled call still cleans up its new message.
const rollbackTimeout = 10 * time.Second

// Sink is a sink.Sink and sink.Tester over a Platform. It is safe for
// concurrent use if the Platform is; it keeps no per-message state.
type Sink struct {
	p Platform
}

var (
	_ sink.Sink   = (*Sink)(nil)
	_ sink.Tester = (*Sink)(nil)
)

// New returns a Sink that shows issues through p.
func New(p Platform) (*Sink, error) {
	if p == nil {
		return nil, errors.New("chat: platform is required")
	}
	return &Sink{p: p}, nil
}

// Open implements sink.Sink: it posts a new message, loud if notify is set.
func (s *Sink) Open(ctx context.Context, issue protocol.Issue, notify bool) (sink.MessageID, error) {
	return s.p.Post(ctx, FromIssue(issue, StateOpen), notify)
}

// SendTest implements sink.Tester: it posts one loud test message. The
// message is not tracked: it stays until someone deletes it.
func (s *Sink) SendTest(ctx context.Context) error {
	_, err := s.p.Post(ctx, TestMessage(), true)
	return err
}

// Update implements sink.Sink. Without notify it edits msg in place: a
// missing message is replaced by a fresh silent one, and a message the
// platform refuses to edit for good is replaced silently. With notify it
// posts a new loud message and removes msg, rolling the new message back if
// msg cannot be removed (see the package doc).
func (s *Sink) Update(ctx context.Context, msg sink.MessageID, issue protocol.Issue, notify bool) (sink.MessageID, error) {
	if err := s.p.ParseID(msg); err != nil {
		return "", err
	}
	if notify {
		return s.replace(ctx, msg, issue, true)
	}
	m := FromIssue(issue, StateOpen)
	err := s.p.Edit(ctx, msg, m)
	switch {
	case err == nil:
		return msg, nil
	case errors.Is(err, ErrMessageGone):
		return s.p.Post(ctx, m, false)
	case refusedForMessage(err):
		// E.g. no permission on this message, or an edit window that
		// closed: retrying the edit never helps, but a new message can
		// still be posted and the old one removed.
		return s.replace(ctx, msg, issue, false)
	default:
		// A temporary failure, or a refusal of the whole target (a revoked
		// token, a deleted channel): a replacement would fail the same
		// way, and the caller must see the error.
		return "", err
	}
}

// Refresh implements sink.Sink: no supported platform limits a message's
// age for edits or deletes, so it returns msg without a call.
func (s *Sink) Refresh(_ context.Context, msg sink.MessageID, _ time.Time, _ protocol.Issue) (sink.MessageID, error) {
	if err := s.p.ParseID(msg); err != nil {
		return "", err
	}
	return msg, nil
}

// Resolve implements sink.Sink: it deletes msg, for a real resolve and a
// withdrawal alike, or edits it to a resolved rendering if the platform
// refuses the delete for good.
func (s *Sink) Resolve(ctx context.Context, msg sink.MessageID, issue protocol.Issue) error {
	if err := s.p.ParseID(msg); err != nil {
		return err
	}
	return s.remove(ctx, msg, FromIssue(issue, StateResolved))
}

// replace posts issue as a new message and removes old. If old cannot be
// removed because of a temporary error, the new message is deleted again
// and the error returned; if that rollback fails, the new ID is returned
// with a nil error (see "Rollback" in the package doc).
func (s *Sink) replace(ctx context.Context, old sink.MessageID, issue protocol.Issue, loud bool) (sink.MessageID, error) {
	id, err := s.p.Post(ctx, FromIssue(issue, StateOpen), loud)
	if err != nil {
		return "", err
	}
	err = s.remove(ctx, old, FromIssue(issue, StateSuperseded))
	if err == nil || permanent(err) {
		// Removed, or never removable: track the new message.
		return id, nil
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
	defer cancel()
	if rerr := s.p.Delete(rctx, id); rerr != nil && !errors.Is(rerr, ErrMessageGone) {
		return id, nil
	}
	return "", err
}

// remove deletes msg. A message that is already gone counts as removed. A
// refusal for this message falls back to editing msg to fallback; temporary
// failures and refusals of the whole target are returned without editing.
func (s *Sink) remove(ctx context.Context, msg sink.MessageID, fallback Message) error {
	err := s.p.Delete(ctx, msg)
	if err == nil || errors.Is(err, ErrMessageGone) {
		return nil
	}
	if !refusedForMessage(err) {
		return err
	}
	err = s.p.Edit(ctx, msg, fallback)
	if err == nil || errors.Is(err, ErrMessageGone) {
		return nil
	}
	return err
}

// refusedForMessage reports whether err refuses a call for this message for
// good, while the target as a whole still works: ErrRefused, or any other
// permanent error that is not a refusal of the whole target.
func refusedForMessage(err error) bool {
	return permanent(err) && !sink.IsTargetGone(err)
}

// permanent reports whether retrying the failed call never helps:
// ErrRefused (even from a platform that forgot to classify it) or
// sink.IsPermanent.
func permanent(err error) bool {
	return errors.Is(err, ErrRefused) || sink.IsPermanent(err)
}
