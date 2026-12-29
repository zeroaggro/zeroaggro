package store

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/reconciler"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

// PendingAction is the coalesced delivery still owed to one sink for one
// occurrence.
type PendingAction string

// Pending actions. ActionNone means the sink is up to date.
//
// The pending_notify column holds a flag whose meaning depends on the
// action: on "open" and "update" it asks for a loud alert (Delivery.Notify);
// on "resolve" it marks a withdrawal (Delivery.Withdrawn): the sink stopped
// keeping the occurrence (a route change), so it is removed without a real
// resolve even if the issue resolves before the delivery.
const (
	ActionNone    PendingAction = ""
	ActionOpen    PendingAction = "open"
	ActionUpdate  PendingAction = "update"
	ActionResolve PendingAction = "resolve"
)

// DeliveryKey identifies the delivery state of one sink for one occurrence.
type DeliveryKey struct {
	SinkID      string
	IssueID     string
	FirstSeenAt time.Time
}

// Delivery is a pending delivery returned by PendingDeliveries.
type Delivery struct {
	Key    DeliveryKey
	Scope  reconciler.Scope
	Action PendingAction
	// Notify asks for a loud alert (open and update only).
	Notify bool
	// Withdrawn marks a resolve as a withdrawal (resolve only): the sink no
	// longer keeps the occurrence, which did not necessarily resolve.
	Withdrawn bool
	// MessageID is the stored message ("" if none was posted yet). A pending
	// open has one if a failed Open may have left it live (FailDelivery).
	MessageID sink.MessageID
	// Attempts counts failed attempts since the last success.
	Attempts int
	// Issue is the occurrence as stored now.
	Issue protocol.Issue
}

// setFlag stores the row's pending_notify flag in Notify or Withdrawn,
// by the pending action.
func (d *Delivery) setFlag(flag bool) {
	if d.Action == ActionResolve {
		d.Withdrawn = flag
	} else {
		d.Notify = flag
	}
}

// Event returns the reconciler event to pass to sink.Deliver together with
// MessageID. A withdrawal is delivered as a Resolve of the issue presented
// as still open (sink.Withdrawn), even if it has resolved since: the sink
// removes its message without announcing a resolve, like the cloud. A
// resolve of a still-open occurrence (a row from before withdrawals were
// marked) is a withdrawal by the same rule.
func (d Delivery) Event() reconciler.Event {
	is := d.Issue
	kind := reconciler.EventOpen
	switch d.Action {
	case ActionUpdate:
		kind = reconciler.EventUpdate
	case ActionResolve:
		kind = reconciler.EventResolve
		if d.Withdrawn {
			is.Status, is.ResolvedAt = protocol.StatusOpen, nil
		}
	}
	return reconciler.Event{Kind: kind, Issue: is, Notify: d.Notify && d.Action != ActionResolve}
}

// RefreshCandidate is an open occurrence with a live message and nothing
// pending, to be passed to sink.Sink.Refresh.
type RefreshCandidate struct {
	Key       DeliveryKey
	Scope     reconciler.Scope
	MessageID sink.MessageID
	PostedAt  time.Time
	Issue     protocol.Issue
}

// maxErrorLen bounds the stored last_error.
const maxErrorLen = 1000

// dueRow selects the sink_messages rows (alias m) that PendingDeliveries
// returns at the time bound to both parameters: a pending action that is
// due, not held back by an older occurrence of the same issue on the same
// sink that still has a pending action in backoff or a live message.
// DueScopes and PendingDeliveries share it so a scope is reported due
// exactly when it has a delivery to make.
const dueRow = `m.pending_action <> ''
			AND (m.next_attempt_at IS NULL OR m.next_attempt_at <= ?)
			AND NOT EXISTS (SELECT 1 FROM sink_messages o
				WHERE o.sink_id = m.sink_id AND o.issue_id = m.issue_id AND o.first_seen_at < m.first_seen_at
					AND (o.pending_action <> '' OR o.external_msg_id <> '')
					AND NOT (o.pending_action <> '' AND (o.next_attempt_at IS NULL OR o.next_attempt_at <= ?)))`

// DueScopes returns the scopes for which PendingDeliveries at now returns
// at least one delivery, sorted.
func (s *Store) DueScopes(ctx context.Context, now time.Time) ([]reconciler.Scope, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT m.project_id, m.source_id FROM sink_messages m
		WHERE m.project_id = ? AND `+dueRow+`
		ORDER BY m.project_id, m.source_id`, string(s.project), fmtTime(now), fmtTime(now))
	if err != nil {
		return nil, fmt.Errorf("store: due scopes: %w", err)
	}
	defer rows.Close()
	out := []reconciler.Scope{}
	for rows.Next() {
		var p, src string
		if err := rows.Scan(&p, &src); err != nil {
			return nil, err
		}
		out = append(out, reconciler.Scope{Project: protocol.ProjectID(p), Source: protocol.SourceID(src)})
	}
	return out, rows.Err()
}

// PendingDeliveries returns the deliveries of scope due at now, ordered by
// issue id, then occurrence (oldest first), then sink: an older
// occurrence's resolve comes before a newer occurrence's open of the same
// issue on the same sink. Claim each with ClaimDelivery, deliver, and
// record the outcome on the lease (CommitDelivery, FailDelivery,
// ReleaseDelivery).
//
// A row is held back while an older occurrence of the same issue still has
// a row on the same sink with a pending action or a live message, even if
// that older row is in retry backoff and therefore not returned itself: a
// sink never shows the new occurrence before the old message is resolved.
// The returned list can still hold both rows of one (sink, issue) when both
// are due; the caller MUST stop processing a (sink, issue) for the rest of
// the pass once one of its deliveries fails.
func (s *Store) PendingDeliveries(ctx context.Context, scope reconciler.Scope, now time.Time) ([]Delivery, error) {
	if err := s.checkScope(scope); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+issueColsQ+`,
			m.sink_id, m.pending_action, m.pending_notify, m.external_msg_id, m.attempts
		FROM sink_messages m JOIN issues i ON i.id = m.issue_id AND i.first_seen_at = m.first_seen_at
		WHERE m.project_id = ? AND m.source_id = ? AND `+dueRow+`
		ORDER BY m.issue_id, m.first_seen_at, m.sink_id`,
		string(scope.Project), string(scope.Source), fmtTime(now), fmtTime(now))
	if err != nil {
		return nil, fmt.Errorf("store: pending deliveries: %w", err)
	}
	defer rows.Close()
	out := []Delivery{}
	for rows.Next() {
		var d Delivery
		var msg string
		var flag bool
		is, err := scanIssue(rows, &d.Key.SinkID, &d.Action, &flag, &msg, &d.Attempts)
		if err != nil {
			return nil, err
		}
		d.setFlag(flag)
		d.Key.IssueID, d.Key.FirstSeenAt = is.ID, is.FirstSeenAt
		d.Scope = scope
		d.MessageID = sink.MessageID(msg)
		d.Issue = is
		out = append(out, d)
	}
	return out, rows.Err()
}

// RefreshCandidates returns the open occurrences with a live message and no
// pending action, of scope or (scope nil) of every scope, ordered by scope,
// issue and sink. Refresh each through a refresh lease (ClaimRefresh,
// CommitRefresh).
func (s *Store) RefreshCandidates(ctx context.Context, scope *reconciler.Scope) ([]RefreshCandidate, error) {
	return s.liveMessages(ctx, scope, ActionNone)
}

// RotationCandidates returns the open occurrences whose live message has a
// pending "update" (e.g. an edit that keeps failing), of scope or (scope
// nil) of every scope, ordered like RefreshCandidates. RefreshCandidates
// leaves them out, but their message still ages towards Telegram's 48-hour
// delete limit, so the caller refreshes them too (through a refresh
// lease, ClaimRefresh and CommitRefresh). The pending update stays pending: a
// rotation re-posts the current content, and the next delivery then edits
// the new message (or re-posts it loudly on escalation).
func (s *Store) RotationCandidates(ctx context.Context, scope *reconciler.Scope) ([]RefreshCandidate, error) {
	return s.liveMessages(ctx, scope, ActionUpdate)
}

// liveMessages returns the open occurrences with a live message whose
// pending action is pending, of scope or (nil) of every scope.
func (s *Store) liveMessages(ctx context.Context, scope *reconciler.Scope, pending PendingAction) ([]RefreshCandidate, error) {
	query := `SELECT ` + issueColsQ + `, m.sink_id, m.external_msg_id, m.posted_at
		FROM sink_messages m JOIN issues i ON i.id = m.issue_id AND i.first_seen_at = m.first_seen_at
		WHERE m.project_id = ? AND i.status = 'open' AND m.pending_action = ? AND m.external_msg_id <> ''`
	args := []any{string(s.project), string(pending)}
	if scope != nil {
		if err := s.checkScope(*scope); err != nil {
			return nil, err
		}
		query += ` AND m.source_id = ?`
		args = append(args, string(scope.Source))
	}
	query += ` ORDER BY m.source_id, m.issue_id, m.sink_id`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: refresh candidates: %w", err)
	}
	defer rows.Close()
	out := []RefreshCandidate{}
	for rows.Next() {
		var c RefreshCandidate
		var msg, posted string
		is, err := scanIssue(rows, &c.Key.SinkID, &msg, &posted)
		if err != nil {
			return nil, err
		}
		if c.PostedAt, err = parseTime(posted); err != nil {
			return nil, err
		}
		c.Key.IssueID, c.Key.FirstSeenAt = is.ID, is.FirstSeenAt
		c.Scope = reconciler.Scope{Project: is.ProjectID, Source: is.SourceID}
		c.MessageID = sink.MessageID(msg)
		c.Issue = is
		out = append(out, c)
	}
	return out, rows.Err()
}

// SinkTarget is a configured sink with the fingerprint of its target (see
// RetainSinks).
type SinkTarget struct {
	// ID is the sink ID.
	ID string
	// Fingerprint identifies where the sink's messages go (a chat, a URL, a
	// sender and recipients), never a secret. Non-empty.
	Fingerprint string
}

// RetargetedSink is a sink whose target changed under the same ID.
type RetargetedSink struct {
	ID string
	// Rows is how many sink_messages rows were forgotten.
	Rows int64
}

// RetainResult is what RetainSinks deleted.
type RetainResult struct {
	// Removed counts the rows of sinks no longer configured.
	Removed int64
	// Retargeted are the configured sinks whose fingerprint changed, sorted
	// by ID.
	Retargeted []RetargetedSink
}

// RetainSinks reconciles the delivery state with the configured sinks, in
// one transaction:
//
//   - the rows (sink_messages, sink_targets and sink_status) of every sink
//     not in sinks (removed from the config) are deleted;
//   - a configured sink whose stored fingerprint differs from its current
//     one (same ID, new target) loses its sink_messages rows and its
//     delivery status, which was the old target's: the old
//     message IDs belong to the old target, where they cannot be reached or
//     would hit an unrelated message. Like a removed sink's, those messages
//     stay as they are, and Reroute opens the open occurrences on the new
//     target afresh;
//   - every configured sink's fingerprint is stored. A sink without a
//     stored fingerprint (the first start after the upgrade) keeps its rows.
//
// Call it at startup, before Reroute.
func (s *Store) RetainSinks(ctx context.Context, sinks []SinkTarget) (RetainResult, error) {
	var res RetainResult
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		want := map[string]string{}
		for _, t := range sinks {
			if t.ID == "" || t.Fingerprint == "" {
				return fmt.Errorf("sink target %+v is incomplete", t)
			}
			want[t.ID] = t.Fingerprint
		}
		stored := map[string]string{}
		rows, err := tx.QueryContext(ctx, `SELECT sink_id, fingerprint FROM sink_targets`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, fp string
			if err := rows.Scan(&id, &fp); err != nil {
				rows.Close()
				return err
			}
			stored[id] = fp
		}
		if err := rows.Close(); err != nil {
			return err
		}
		var withRows []string
		rows, err = tx.QueryContext(ctx, `SELECT DISTINCT sink_id FROM sink_messages`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			withRows = append(withRows, id)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		deleteMessages := func(id string) (int64, error) {
			r, err := tx.ExecContext(ctx, `DELETE FROM sink_messages WHERE sink_id = ?`, id)
			if err != nil {
				return 0, err
			}
			return r.RowsAffected()
		}
		for _, id := range withRows {
			if _, ok := want[id]; ok {
				continue
			}
			n, err := deleteMessages(id)
			if err != nil {
				return err
			}
			res.Removed += n
		}
		for id := range stored {
			if _, ok := want[id]; !ok {
				if err := deleteSinkStatus(ctx, tx, id); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `DELETE FROM sink_targets WHERE sink_id = ?`, id); err != nil {
					return err
				}
			}
		}
		for _, t := range sinks {
			if old, ok := stored[t.ID]; ok && old != t.Fingerprint {
				n, err := deleteMessages(t.ID)
				if err != nil {
					return err
				}
				if err := deleteSinkStatus(ctx, tx, t.ID); err != nil {
					return err
				}
				res.Retargeted = append(res.Retargeted, RetargetedSink{ID: t.ID, Rows: n})
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO sink_targets (sink_id, fingerprint) VALUES (?, ?)
				ON CONFLICT (sink_id) DO UPDATE SET fingerprint = excluded.fingerprint`, t.ID, t.Fingerprint); err != nil {
				return err
			}
		}
		slices.SortFunc(res.Retargeted, func(a, b RetargetedSink) int { return strings.Compare(a.ID, b.ID) })
		return nil
	})
	if err != nil {
		return RetainResult{}, fmt.Errorf("store: retain sinks: %w", err)
	}
	return res, nil
}
