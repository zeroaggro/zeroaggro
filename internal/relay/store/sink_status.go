package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
)

// StatusRefresh is how stale a sink status stamp may get: an outcome that
// changes nothing a reader sees (a success after a success, the same kind
// of failure again) is written only once its stamp is this old. The cloud's
// store uses the same rule.
const StatusRefresh = time.Minute

// SinkOutcome is the outcome of one call to a sink.
type SinkOutcome struct {
	// At is when the call ended.
	At time.Time
	// Kind is api.SinkOK for a success, else the failure's kind
	// (sink.ErrorKindOf). Never the error's text.
	Kind api.SinkErrorKind
	// HeldUntil, if not zero, is the end of the hold the target asked for
	// (a 429).
	HeldUntil time.Time
}

// sinkStatus is a sink_status row; zero times are unset.
type sinkStatus struct {
	deliveredAt, errorAt, heldUntil time.Time
	errorKind                       api.SinkErrorKind
}

// apply returns the status after o, and whether that is worth a write (see
// StatusRefresh). Stamps never move backwards.
//
//   - A success is written at once if it is the first, follows a failure or
//     ends a hold (it came after the failure that set it).
//   - A failure is written at once if it is the first, of another kind, or
//     follows a success.
//   - A hold only moves forward.
func (s sinkStatus) apply(o SinkOutcome) (sinkStatus, bool) {
	next, write := s, false
	stale := func(stamp time.Time) bool { return !stamp.After(o.At.Add(-StatusRefresh)) }
	if o.Kind == api.SinkOK {
		clearsHold := !s.heldUntil.IsZero() && s.errorAt.Before(o.At)
		if o.At.After(s.deliveredAt) && (stale(s.deliveredAt) || !s.deliveredAt.After(s.errorAt)) {
			next.deliveredAt, write = o.At, true
		}
		if clearsHold {
			next.heldUntil, write = time.Time{}, true
		}
	} else if !o.At.Before(s.errorAt) && (o.Kind != s.errorKind || stale(s.errorAt) || !s.errorAt.After(s.deliveredAt)) {
		next.errorAt, next.errorKind, write = o.At, o.Kind, true
	}
	if o.HeldUntil.After(next.heldUntil) {
		next.heldUntil, write = o.HeldUntil, true
	}
	return next, write
}

// view is the status as the API shows it at now: a hold only while it
// lasts, and a stored kind this build does not know as unreachable.
func (s sinkStatus) view(now time.Time) api.SinkStatus {
	var out api.SinkStatus
	if !s.deliveredAt.IsZero() {
		out.LastDeliveredAt = &s.deliveredAt
	}
	if !s.errorAt.IsZero() {
		kind := s.errorKind
		if !kind.Valid() || kind == api.SinkOK {
			kind = api.SinkUnreachable
		}
		out.LastError = &api.SinkLastError{At: s.errorAt, Kind: kind}
	}
	if s.heldUntil.After(now) {
		out.HeldUntil = &s.heldUntil
	}
	return out
}

// RecordSinkOutcome records the outcome of a call to sink id in its
// delivery status.
func (s *Store) RecordSinkOutcome(ctx context.Context, id string, o SinkOutcome) error {
	if !o.Kind.Valid() {
		return fmt.Errorf("store: invalid sink outcome kind %q", o.Kind)
	}
	o.At = o.At.UTC().Truncate(time.Microsecond)
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanSinkStatus(tx.QueryRowContext(ctx, `SELECT `+sinkStatusCols+` FROM sink_status WHERE sink_id = ?`, id))
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		next, write := cur.apply(o)
		if !write {
			return nil
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO sink_status (sink_id, `+sinkStatusCols+`) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (sink_id) DO UPDATE SET last_delivered_at = excluded.last_delivered_at,
				last_error_at = excluded.last_error_at, last_error_kind = excluded.last_error_kind,
				held_until = excluded.held_until`,
			id, stampOrNull(next.deliveredAt), stampOrNull(next.errorAt), string(next.errorKind), stampOrNull(next.heldUntil))
		return err
	})
	if err != nil {
		return fmt.Errorf("store: record sink outcome: %w", err)
	}
	return nil
}

// SinkStatuses returns the delivery status at now of every sink that has
// one, by sink ID.
func (s *Store) SinkStatuses(ctx context.Context, now time.Time) (map[string]api.SinkStatus, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+sinkStatusCols+`, sink_id FROM sink_status`)
	if err != nil {
		return nil, fmt.Errorf("store: sink statuses: %w", err)
	}
	defer rows.Close()
	out := map[string]api.SinkStatus{}
	for rows.Next() {
		var id string
		st, err := scanSinkStatus(rows, &id)
		if err != nil {
			return nil, fmt.Errorf("store: sink statuses: %w", err)
		}
		out[id] = st.view(now)
	}
	return out, rows.Err()
}

const sinkStatusCols = `last_delivered_at, last_error_at, last_error_kind, held_until`

func scanSinkStatus(row interface{ Scan(...any) error }, extra ...any) (sinkStatus, error) {
	var st sinkStatus
	var delivered, failed, held sql.NullString
	if err := row.Scan(append([]any{&delivered, &failed, &st.errorKind, &held}, extra...)...); err != nil {
		return sinkStatus{}, err
	}
	for _, c := range []struct {
		from sql.NullString
		to   *time.Time
	}{{delivered, &st.deliveredAt}, {failed, &st.errorAt}, {held, &st.heldUntil}} {
		if !c.from.Valid {
			continue
		}
		t, err := parseTime(c.from.String)
		if err != nil {
			return sinkStatus{}, err
		}
		*c.to = t
	}
	return st, nil
}

// stampOrNull is t as stored, NULL if zero.
func stampOrNull(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return fmtTime(t)
}

func deleteSinkStatus(ctx context.Context, tx *sql.Tx, id string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM sink_status WHERE sink_id = ?`, id)
	return err
}
