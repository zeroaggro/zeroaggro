package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/reconciler"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

// Delivery leases let the engine call a sink without holding the scope
// lock. A caller claims a row (ClaimDelivery, ClaimRefresh), makes the sink
// call, and then commits the outcome or releases the lease. While a lease
// is out:
//
//   - no other lease is granted on any row of the same (sink, issue), so a
//     delivery and a refresh never touch the same message at once, and a
//     newer occurrence is never posted while an older one's call is in
//     flight;
//   - reconcile rounds still change the row (Commit, Reroute): a sink that
//     is no longer routed keeps a leased row that has no message yet as a
//     pending "resolve" instead of deleting it, so a message that lands
//     late is still removed;
//   - every change of the row's pending action or notify flag bumps its
//     revision, and the commit merges the call's outcome with the row as
//     it is now (see CommitDelivery).
//
// Leases live only in memory: a restart drops them and the row, still
// pending, is simply delivered again (at-least-once).

// ErrInvalidLease is returned when a lease is used that this store did not
// grant or that was already committed, failed or released.
var ErrInvalidLease = errors.New("store: invalid or expired lease")

type leaseKind int

const (
	leaseDelivery leaseKind = iota + 1
	leaseRefresh
)

// leaseKey identifies a sink_messages row in the lease table.
type leaseKey struct{ sink, issue, first string }

func keyOf(k DeliveryKey) leaseKey { return leaseKey{k.SinkID, k.IssueID, fmtTime(k.FirstSeenAt)} }

// activeLease is one granted lease. Its address is the lease's token: a
// DeliveryLease or RefreshLease is valid while the table maps its row to
// the very same activeLease.
type activeLease struct{ kind leaseKind }

// DeliveryLease is a claimed pending delivery: the row as it was when
// claimed. Pass Event() and MessageID to sink.Deliver, then end the lease
// with exactly one of CommitDelivery, FailDelivery or ReleaseDelivery.
type DeliveryLease struct {
	Delivery
	revision int64
	lease    *activeLease
}

// RefreshLease is a claimed live message. Pass it to sink.Refresh, then end
// the lease with CommitRefresh or ReleaseRefresh.
type RefreshLease struct {
	RefreshCandidate
	lease *activeLease
}

// CommitResult is what CommitDelivery left behind.
type CommitResult struct {
	// Pending reports that the row changed while the lease was out and
	// still owes a delivery, due now: run another delivery pass.
	Pending bool
}

// RefreshResult is what CommitRefresh did.
type RefreshResult struct {
	// Swapped reports that the new message ID was stored.
	Swapped bool
	// Pending reports that the row has a pending action due now (one that
	// a delivery pass skipped while the refresh held the row).
	Pending bool
}

// reserve grants a lease of kind on k unless a row of the same (sink,
// issue) is leased already. It does no I/O: leaseMu is never held across
// a database call, because Commit's transaction takes it (see leased).
func (s *Store) reserve(k leaseKey, kind leaseKind) *activeLease {
	s.leaseMu.Lock()
	defer s.leaseMu.Unlock()
	for o := range s.leases {
		if o.sink == k.sink && o.issue == k.issue {
			return nil
		}
	}
	a := &activeLease{kind: kind}
	s.leases[k] = a
	return a
}

// leased reports whether row k is leased.
func (s *Store) leased(k leaseKey) bool {
	s.leaseMu.Lock()
	defer s.leaseMu.Unlock()
	return s.leases[k] != nil
}

// holds reports whether a is the live lease of kind on k.
func (s *Store) holds(k leaseKey, a *activeLease, kind leaseKind) bool {
	s.leaseMu.Lock()
	defer s.leaseMu.Unlock()
	return a != nil && a.kind == kind && s.leases[k] == a
}

// drop ends lease a on k (a no-op if it is no longer k's lease).
func (s *Store) drop(k leaseKey, a *activeLease) {
	s.leaseMu.Lock()
	defer s.leaseMu.Unlock()
	if s.leases[k] == a {
		delete(s.leases, k)
	}
}

// ClaimDelivery leases the delivery of key if it is still pending and due
// at now (the PendingDeliveries rules, re-checked against the row as it is
// now) and no row of the same (sink, issue) is leased. ok is false if
// there is nothing to claim. The lease holds the row's current state, so
// a caller that listed PendingDeliveries earlier delivers fresh content.
//
// A pending "resolve" without a message (left by a retire while an Open
// was in flight that then never posted) has nothing to remove: ClaimDelivery
// deletes it and returns ok false.
func (s *Store) ClaimDelivery(ctx context.Context, key DeliveryKey, now time.Time) (DeliveryLease, bool, error) {
	k := keyOf(key)
	// Reserve before reading: a Commit that runs after the read sees the
	// lease and keeps the row (see occurrenceRows.retire).
	a := s.reserve(k, leaseDelivery)
	if a == nil {
		return DeliveryLease{}, false, nil
	}
	var l DeliveryLease
	found := false
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var msg string
		var flag bool
		is, err := scanIssue(tx.QueryRowContext(ctx, `SELECT `+issueColsQ+`,
				m.pending_action, m.pending_notify, m.external_msg_id, m.attempts, m.revision
			FROM sink_messages m JOIN issues i ON i.id = m.issue_id AND i.first_seen_at = m.first_seen_at
			WHERE m.sink_id = ? AND m.issue_id = ? AND m.first_seen_at = ? AND `+dueRow,
			k.sink, k.issue, k.first, fmtTime(now), fmtTime(now)),
			&l.Action, &flag, &msg, &l.Attempts, &l.revision)
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		if l.Action == ActionResolve && msg == "" {
			return deleteRow(ctx, tx, key)
		}
		l.setFlag(flag)
		l.Key = DeliveryKey{SinkID: key.SinkID, IssueID: is.ID, FirstSeenAt: is.FirstSeenAt}
		l.Scope = reconciler.Scope{Project: is.ProjectID, Source: is.SourceID}
		l.MessageID = sink.MessageID(msg)
		l.Issue = is
		found = true
		return nil
	})
	if err != nil || !found {
		s.drop(k, a)
		if err != nil {
			return DeliveryLease{}, false, fmt.Errorf("store: claim delivery: %w", err)
		}
		return DeliveryLease{}, false, nil
	}
	l.lease = a
	return l, true, nil
}

// rowState is a sink_messages row as a lease commit sees it.
type rowState struct {
	pending  PendingAction
	notify   bool
	msg      string
	revision int64
	severity protocol.Severity
}

func readRow(ctx context.Context, tx *sql.Tx, key DeliveryKey) (rowState, error) {
	var r rowState
	var sev string
	err := tx.QueryRowContext(ctx, `SELECT m.pending_action, m.pending_notify, m.external_msg_id, m.revision, i.severity
		FROM sink_messages m JOIN issues i ON i.id = m.issue_id AND i.first_seen_at = m.first_seen_at
		WHERE m.sink_id = ? AND m.issue_id = ? AND m.first_seen_at = ?`,
		key.SinkID, key.IssueID, fmtTime(key.FirstSeenAt)).Scan(&r.pending, &r.notify, &r.msg, &r.revision, &sev)
	if err == sql.ErrNoRows {
		return r, ErrNotFound
	}
	r.severity = protocol.Severity(sev)
	return r, err
}

func deleteRow(ctx context.Context, tx *sql.Tx, key DeliveryKey) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM sink_messages WHERE sink_id = ? AND issue_id = ? AND first_seen_at = ?`,
		key.SinkID, key.IssueID, fmtTime(key.FirstSeenAt))
	return err
}

// setDelivered stores msg as the row's message (posted_at = now for a new
// ID, kept for the stored one, NULL without a message), sets the pending
// action and clears the retry state.
func setDelivered(ctx context.Context, tx *sql.Tx, key DeliveryKey, stored string, msg sink.MessageID,
	pending PendingAction, notify bool, now time.Time) error {
	var postedAt any // NULL without a message
	if msg != "" {
		postedAt = fmtTime(now)
	}
	keep := msg != "" && string(msg) == stored
	_, err := tx.ExecContext(ctx, `UPDATE sink_messages SET
			posted_at = CASE WHEN ? THEN posted_at ELSE ? END,
			external_msg_id = ?,
			pending_action = ?, pending_notify = ?, revision = revision + 1,
			attempts = 0, next_attempt_at = NULL, last_error = ''
		WHERE sink_id = ? AND issue_id = ? AND first_seen_at = ?`,
		boolInt(keep), postedAt, string(msg), string(pending), boolInt(notify),
		key.SinkID, key.IssueID, fmtTime(key.FirstSeenAt))
	return err
}

// CommitDelivery records that the call of lease l succeeded and ends the
// lease. msg is the ID sink.Deliver returned.
//
// If the row did not change while the lease was out (same revision): after
// a resolve the row is deleted; otherwise the pending action and retry
// state are cleared, and a new msg is stored with posted_at = now.
//
// If it changed, the outcome is merged with the row as it is now:
//
//	leased        now                     result
//	open/update   open/update             msg stored; pending update (the newer content),
//	                                      notify = now.notify && !leased.notify
//	open/update   resolve                 msg stored, resolve (and its withdrawal flag) kept;
//	                                      deleted if msg is ""
//	resolve       resolve                 row deleted
//	resolve       open/update (re-routed) message cleared; pending open, notify iff critical
//
// A merged row that still owes a delivery is due at once (retry state
// cleared) and reported as Pending. It returns ErrInvalidLease for a lease
// that is not live and ErrNotFound if the row is gone.
func (s *Store) CommitDelivery(ctx context.Context, l DeliveryLease, msg sink.MessageID, now time.Time) (CommitResult, error) {
	k := keyOf(l.Key)
	if !s.holds(k, l.lease, leaseDelivery) {
		return CommitResult{}, ErrInvalidLease
	}
	// Drop only after the transaction: until then a concurrent retire must
	// keep the row.
	defer s.drop(k, l.lease)
	var res CommitResult
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		cur, err := readRow(ctx, tx, l.Key)
		if err != nil {
			return err
		}
		if cur.revision == l.revision || cur.pending == ActionNone {
			if cur.pending == ActionResolve {
				return deleteRow(ctx, tx, l.Key)
			}
			return setDelivered(ctx, tx, l.Key, cur.msg, msg, ActionNone, false, now)
		}
		var pending PendingAction
		var notify bool
		switch {
		case l.Action == ActionResolve && cur.pending == ActionResolve:
			return deleteRow(ctx, tx, l.Key)
		case l.Action == ActionResolve:
			// Re-routed while the message was being removed: post it again.
			msg, pending, notify = "", ActionOpen, cur.severity == protocol.SeverityCritical
		case cur.pending == ActionResolve:
			if msg == "" {
				return deleteRow(ctx, tx, l.Key)
			}
			pending, notify = ActionResolve, cur.notify // a withdrawal stays one
		case msg == "":
			// sink.Deliver posts on open/update; without an ID the
			// newer content is still owed as it stands.
			pending, notify = cur.pending, cur.notify
		default:
			pending, notify = ActionUpdate, cur.notify && !l.Notify
		}
		res.Pending = true
		return setDelivered(ctx, tx, l.Key, cur.msg, msg, pending, notify, now)
	})
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return CommitResult{}, err
		}
		return CommitResult{}, fmt.Errorf("store: commit delivery: %w", err)
	}
	return res, nil
}

// FailDelivery records a failed call of lease l and ends the lease:
// attempts + 1, retry not before nextAttempt, and errMsg (truncated) as
// last_error; the pending action is kept. msg is the ID sink.Deliver
// returned: a new one names a message the failed call may have left live, so
// it is stored (posted_at = now) and a later resolve removes it. If the row
// is meanwhile a pending "resolve" without a message (the occurrence
// resolved while its Open was in flight), there is nothing to remove and
// the row is deleted.
// It returns ErrInvalidLease for a lease that is not live and ErrNotFound
// if the row is gone.
func (s *Store) FailDelivery(ctx context.Context, l DeliveryLease, msg sink.MessageID, now, nextAttempt time.Time, errMsg string) error {
	k := keyOf(l.Key)
	if !s.holds(k, l.lease, leaseDelivery) {
		return ErrInvalidLease
	}
	defer s.drop(k, l.lease)
	if len(errMsg) > maxErrorLen {
		errMsg = errMsg[:maxErrorLen]
		for !utf8.ValidString(errMsg) {
			errMsg = errMsg[:len(errMsg)-1]
		}
	}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		gone, err := settleUndelivered(ctx, tx, l, msg, now)
		if err != nil || gone {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE sink_messages SET attempts = attempts + 1, next_attempt_at = ?, last_error = ?
			WHERE sink_id = ? AND issue_id = ? AND first_seen_at = ?`,
			fmtTime(nextAttempt), errMsg, l.Key.SinkID, l.Key.IssueID, fmtTime(l.Key.FirstSeenAt))
		return err
	})
	if err != nil && !errors.Is(err, ErrNotFound) {
		return fmt.Errorf("store: fail delivery: %w", err)
	}
	return err
}

// settleUndelivered applies what a call of l that did not succeed says
// about the row's message: a new msg may be live and is stored; without any
// message, a row that is a pending "resolve" by now is deleted (gone).
func settleUndelivered(ctx context.Context, tx *sql.Tx, l DeliveryLease, msg sink.MessageID, now time.Time) (gone bool, err error) {
	cur, err := readRow(ctx, tx, l.Key)
	if err != nil {
		return false, err
	}
	if msg != "" && msg != l.MessageID {
		_, err := tx.ExecContext(ctx, `UPDATE sink_messages SET external_msg_id = ?, posted_at = ?
			WHERE sink_id = ? AND issue_id = ? AND first_seen_at = ?`,
			string(msg), fmtTime(now), l.Key.SinkID, l.Key.IssueID, fmtTime(l.Key.FirstSeenAt))
		return false, err
	}
	if cur.pending == ActionResolve && cur.msg == "" {
		return true, deleteRow(ctx, tx, l.Key)
	}
	return false, nil
}

// ReleaseDelivery ends lease l without an outcome (the call was cancelled,
// e.g. on shutdown): the row stays pending as it is, without a new
// attempt counted. msg is the ID sink.Deliver returned, and a pending
// "resolve" without a message is deleted (see FailDelivery for both). It
// returns ErrInvalidLease for a lease that is not live.
func (s *Store) ReleaseDelivery(ctx context.Context, l DeliveryLease, msg sink.MessageID, now time.Time) error {
	k := keyOf(l.Key)
	if !s.holds(k, l.lease, leaseDelivery) {
		return ErrInvalidLease
	}
	defer s.drop(k, l.lease)
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		_, err := settleUndelivered(ctx, tx, l, msg, now)
		return err
	})
	if err != nil && !errors.Is(err, ErrNotFound) {
		return fmt.Errorf("store: release delivery: %w", err)
	}
	return nil
}

// ClaimRefresh leases the live message of key for sink.Refresh if the
// occurrence is still open with a live message and nothing or an update
// pending (RefreshCandidates, RotationCandidates), and no row of the same
// (sink, issue) is leased. ok is false otherwise. The lease holds the row's
// current message and the occurrence's current content.
func (s *Store) ClaimRefresh(ctx context.Context, key DeliveryKey) (RefreshLease, bool, error) {
	k := keyOf(key)
	a := s.reserve(k, leaseRefresh)
	if a == nil {
		return RefreshLease{}, false, nil
	}
	var l RefreshLease
	var msg, posted string
	is, err := scanIssue(s.db.QueryRowContext(ctx, `SELECT `+issueColsQ+`, m.external_msg_id, m.posted_at
		FROM sink_messages m JOIN issues i ON i.id = m.issue_id AND i.first_seen_at = m.first_seen_at
		WHERE m.sink_id = ? AND m.issue_id = ? AND m.first_seen_at = ?
			AND i.status = 'open' AND m.external_msg_id <> '' AND m.pending_action IN ('', 'update')`,
		k.sink, k.issue, k.first), &msg, &posted)
	if err == nil {
		l.PostedAt, err = parseTime(posted)
	}
	if err != nil {
		s.drop(k, a)
		if err == sql.ErrNoRows {
			return RefreshLease{}, false, nil
		}
		return RefreshLease{}, false, fmt.Errorf("store: claim refresh: %w", err)
	}
	l.Key = DeliveryKey{SinkID: key.SinkID, IssueID: is.ID, FirstSeenAt: is.FirstSeenAt}
	l.Scope = reconciler.Scope{Project: is.ProjectID, Source: is.SourceID}
	l.MessageID = sink.MessageID(msg)
	l.Issue = is
	l.lease = a
	return l, true, nil
}

// CommitRefresh records the ID sink.Refresh returned for lease l and ends
// the lease. A new, non-empty newID replaces the stored message (posted_at
// = now), but only if the row still holds the leased message
// (compare-and-swap; Swapped reports it). The pending action is left as it
// is: a rotation re-posts the current content, and a pending update then
// edits the new message. Pending reports a pending action due at now. It
// returns ErrInvalidLease for a lease that is not live.
func (s *Store) CommitRefresh(ctx context.Context, l RefreshLease, newID sink.MessageID, now time.Time) (RefreshResult, error) {
	k := keyOf(l.Key)
	if !s.holds(k, l.lease, leaseRefresh) {
		return RefreshResult{}, ErrInvalidLease
	}
	defer s.drop(k, l.lease)
	var res RefreshResult
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if newID != "" && newID != l.MessageID {
			r, err := tx.ExecContext(ctx, `UPDATE sink_messages SET external_msg_id = ?, posted_at = ?
				WHERE sink_id = ? AND issue_id = ? AND first_seen_at = ? AND external_msg_id = ?`,
				string(newID), fmtTime(now), k.sink, k.issue, k.first, string(l.MessageID))
			if err != nil {
				return err
			}
			n, err := r.RowsAffected()
			if err != nil {
				return err
			}
			res.Swapped = n == 1
		}
		err := tx.QueryRowContext(ctx, `SELECT COUNT(*) > 0 FROM sink_messages
			WHERE sink_id = ? AND issue_id = ? AND first_seen_at = ?
				AND pending_action <> '' AND (next_attempt_at IS NULL OR next_attempt_at <= ?)`,
			k.sink, k.issue, k.first, fmtTime(now)).Scan(&res.Pending)
		return err
	})
	if err != nil {
		return RefreshResult{}, fmt.Errorf("store: commit refresh: %w", err)
	}
	return res, nil
}

// ReleaseRefresh ends lease l without storing anything (the refresh failed
// or was cancelled). It returns ErrInvalidLease for a lease that is not
// live.
func (s *Store) ReleaseRefresh(l RefreshLease) error {
	k := keyOf(l.Key)
	if !s.holds(k, l.lease, leaseRefresh) {
		return ErrInvalidLease
	}
	s.drop(k, l.lease)
	return nil
}
