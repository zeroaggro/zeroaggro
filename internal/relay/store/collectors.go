package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// CollectorState returns the stored state of collectorID and whether there
// is one.
func (s *Store) CollectorState(ctx context.Context, collectorID string) (json.RawMessage, bool, error) {
	var state string
	err := s.db.QueryRowContext(ctx, `SELECT state FROM collector_state WHERE collector_id = ?`, collectorID).Scan(&state)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("store: collector state %s: %w", collectorID, err)
	}
	return json.RawMessage(state), true, nil
}

// SaveCollectorState stores state (valid JSON) as collectorID's state at
// now, replacing any previous one.
func (s *Store) SaveCollectorState(ctx context.Context, collectorID string, state json.RawMessage, now time.Time) error {
	if collectorID == "" {
		return fmt.Errorf("store: save collector state: empty collector ID")
	}
	if !json.Valid(state) {
		return fmt.Errorf("store: save collector state %s: not valid JSON", collectorID)
	}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO collector_state (collector_id, state, updated_at) VALUES (?, ?, ?)
			ON CONFLICT (collector_id) DO UPDATE SET state = excluded.state, updated_at = excluded.updated_at`,
			collectorID, string(state), fmtTime(now))
		return err
	})
	if err != nil {
		return fmt.Errorf("store: save collector state %s: %w", collectorID, err)
	}
	return nil
}

// CollectorStateUpdatedAt returns when collectorID's state was last
// written, and whether there is one.
func (s *Store) CollectorStateUpdatedAt(ctx context.Context, collectorID string) (time.Time, bool, error) {
	var at string
	err := s.db.QueryRowContext(ctx, `SELECT updated_at FROM collector_state WHERE collector_id = ?`, collectorID).Scan(&at)
	if err == sql.ErrNoRows {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("store: collector state %s: %w", collectorID, err)
	}
	t, err := parseTime(at)
	return t, err == nil, err
}

// RetainCollectorStates deletes the state of every collector not in ids
// (the configured collectors) and returns how many it deleted.
func (s *Store) RetainCollectorStates(ctx context.Context, ids []string) (int, error) {
	keep := make(map[string]bool, len(ids))
	for _, id := range ids {
		keep[id] = true
	}
	var n int
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT collector_id FROM collector_state ORDER BY collector_id`)
		if err != nil {
			return err
		}
		var drop []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			if !keep[id] {
				drop = append(drop, id)
			}
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, id := range drop {
			if _, err := tx.ExecContext(ctx, `DELETE FROM collector_state WHERE collector_id = ?`, id); err != nil {
				return err
			}
		}
		n = len(drop)
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("store: retain collector states: %w", err)
	}
	return n, nil
}
