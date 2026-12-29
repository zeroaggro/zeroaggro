// Package sink defines how standing-issue events reach a notification
// channel (Telegram, webhook, ...). Real sinks live in later packages;
// sinktest provides a fake.
package sink

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/reconciler"
)

// MessageID is the sink's ID of the message that shows an issue (stored as
// sink_messages.external_msg_id). "" means there is no message.
type MessageID string

// ErrInvalidMessageID is returned (wrapped) by a Sink method whose msg
// argument is not a message ID this sink can have issued, e.g. a corrupted
// stored value. The sink made no call for it, and retrying never helps: the
// stored ID is useless. Deliver and Refresh treat it as "no message" and
// post a fresh one instead of failing forever.
var ErrInvalidMessageID = errors.New("sink: invalid message ID")

// Sink shows each standing issue as one message and removes it when the issue
// resolves.
//
// Message ownership: the caller is the single owner of the mapping from
// (sink, issue) to message (stored as sink_messages.external_msg_id and
// posted_at). Sinks keep no such state. Whenever a method returns an ID that
// differs from the one passed in, the caller stores the new ID with
// posted_at = now; the old message is already gone or superseded.
//
// Errors: a method that returns an error leaves no new message live (a sink
// that posted a replacement and then failed deletes the replacement before
// returning), so the caller keeps the stored ID and retries later. The one
// exception is an Open that cannot tell or undo whether its message is live
// (its clean-up failed too): it returns that message's ID together with the
// error, and the caller stores it, so that a later Resolve still removes it.
// A msg argument the sink cannot parse yields an error wrapping
// ErrInvalidMessageID.
//
// Concurrency: the caller never runs two calls for the same issue on the
// same sink at once, Refresh included (e.g. a per-scope lock, or a per-row
// lease that reconcile rounds merge with at commit), so a rotation can
// never race a resolve.
//
// Route-tag routing (which sinks receive which issue) is not part of this
// interface; the caller decides which sinks to call.
type Sink interface {
	// Open posts a message for a new issue. notify asks for a loud alert.
	// With an error, the ID is "" unless the message may still be live (see
	// Errors above).
	Open(ctx context.Context, issue protocol.Issue, notify bool) (MessageID, error)
	// Update changes the message msg to show issue. It MAY return a different
	// ID than msg: Telegram edits never notify, so an escalation (notify) is
	// re-posted as a new message and the old one deleted.
	Update(ctx context.Context, msg MessageID, issue protocol.Issue, notify bool) (MessageID, error)
	// Refresh keeps a standing issue's message alive without a content
	// change. The caller calls it periodically (e.g. hourly) for the stored
	// message of every OPEN occurrence, passing the posted_at it stored, and
	// stores a returned new ID only if the row still holds msg. Messages of
	// resolved issues (e.g. after a failed Resolve) are retried with Resolve,
	// never refreshed. A sink with an age limit replaces old messages
	// silently, e.g. Telegram's 44-hour rotation (deleteMessage is refused
	// after 48 hours), and returns the new ID. Sinks without such a limit
	// return msg unchanged. Callers use the package-level Refresh, which
	// also handles ErrInvalidMessageID.
	Refresh(ctx context.Context, msg MessageID, postedAt time.Time, issue protocol.Issue) (MessageID, error)
	// Resolve removes (or marks resolved) the message msg.
	//
	// Withdrawal: callers also call Resolve when the issue is still open but
	// this sink no longer receives it (its route tags no longer match, or the
	// sink was disabled; a severity threshold never withdraws an occurrence
	// the sink already holds). Such a Resolve passes the
	// current, still-open issue; a real resolve passes Status resolved. Use
	// Withdrawn to tell them apart. A sink that removes its message (e.g.
	// Telegram) treats both alike; a sink that announces resolves (email,
	// webhook) announces only a real one and stays silent on a withdrawal,
	// because the issue did not resolve.
	Resolve(ctx context.Context, msg MessageID, issue protocol.Issue) error
}

// Tester is a Sink that can send a test message: one message that shows
// the sink works, tied to no issue and leaving no state behind (no message
// ID to track, no thread). Every sink kind implements it; the sinks API's
// test endpoint calls it on a saved sink built exactly like a delivery's,
// so the same address checks and timeouts apply.
type Tester interface {
	SendTest(ctx context.Context) error
}

// Withdrawn reports whether a Resolve for issue is a withdrawal (see
// Sink.Resolve): the issue is not resolved, so the caller withdraws it from
// the sink without a real resolve. Only Status decides; ResolvedAt is
// informational (a neutral issue such as the cloud's account-deletion
// RemovedIssue has Status resolved without a ResolvedAt and counts as a
// real resolve).
func Withdrawn(issue protocol.Issue) bool {
	return issue.Status != protocol.StatusResolved
}

// Deliver sends ev to s and returns the message ID to store for the issue
// afterwards. prev is the currently stored ID ("" if none).
//
//   - Open calls s.Open. If prev is not "" (a message left over from an
//     earlier occurrence whose Resolve failed), it first resolves prev so
//     the old message is not orphaned.
//   - Update calls s.Update(prev). If prev is "" (e.g. the earlier Open
//     delivery failed), it falls back to s.Open so the issue still appears,
//     notifying if the event does or the issue is critical: the failed Open
//     never alerted, so a critical issue must alert now.
//   - Resolve calls s.Resolve(prev) and returns "". If prev is "", there is
//     nothing to remove and it is a no-op.
//
// A prev the sink rejects with ErrInvalidMessageID counts as "": Open skips
// the leftover resolve, Update falls back to Open (loud only if the event
// notifies: the stored ID shows the issue's Open was delivered and alerted),
// and Resolve is a no-op. The message prev was meant to name, if any, cannot
// be reached anymore.
//
// An unknown event kind is an error. On any other sink error the returned
// ID is the one to store before retrying: prev, or the ID of a message that
// a failed Open may have left live (see Sink).
func Deliver(ctx context.Context, s Sink, ev reconciler.Event, prev MessageID) (MessageID, error) {
	switch ev.Kind {
	case reconciler.EventOpen:
		if prev != "" {
			if err := s.Resolve(ctx, prev, ev.Issue); err != nil && !errors.Is(err, ErrInvalidMessageID) {
				return prev, err
			}
		}
		return open(ctx, s, ev.Issue, ev.Notify, prev)
	case reconciler.EventUpdate:
		if prev == "" {
			return open(ctx, s, ev.Issue, ev.Notify || ev.Issue.Severity == protocol.SeverityCritical, prev)
		}
		id, err := s.Update(ctx, prev, ev.Issue, ev.Notify)
		if errors.Is(err, ErrInvalidMessageID) {
			// The issue's Open was delivered (an ID was stored), so it
			// already alerted: re-post loud only if the event asks for it,
			// like Refresh's silent re-post.
			return open(ctx, s, ev.Issue, ev.Notify, prev)
		}
		if err != nil {
			return prev, err
		}
		return id, nil
	case reconciler.EventResolve:
		if prev == "" {
			return "", nil
		}
		if err := s.Resolve(ctx, prev, ev.Issue); err != nil && !errors.Is(err, ErrInvalidMessageID) {
			return prev, err
		}
		return "", nil
	default:
		return prev, fmt.Errorf("sink: unknown event kind %q", ev.Kind)
	}
}

// open calls s.Open for Deliver. On an error without the ID of a message
// that may be live, the ID to keep is prev.
func open(ctx context.Context, s Sink, issue protocol.Issue, notify bool, prev MessageID) (MessageID, error) {
	id, err := s.Open(ctx, issue, notify)
	if err != nil && id == "" {
		id = prev
	}
	return id, err
}

// Refresh calls s.Refresh for the stored message msg of an open issue and
// returns the ID to store afterwards (see Sink.Refresh). If s rejects msg
// with ErrInvalidMessageID, the issue is re-posted silently with s.Open and
// the new ID returned, so the open issue is shown again instead of failing
// forever. On any other error the returned ID is msg.
func Refresh(ctx context.Context, s Sink, msg MessageID, postedAt time.Time, issue protocol.Issue) (MessageID, error) {
	id, err := s.Refresh(ctx, msg, postedAt, issue)
	if errors.Is(err, ErrInvalidMessageID) {
		id, err = s.Open(ctx, issue, false)
	}
	if err != nil {
		return msg, err
	}
	return id, nil
}
