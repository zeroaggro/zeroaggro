package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Claim errors. A *ClaimError matches exactly one of them via errors.Is.
var (
	// ErrReservedSource: the batch names a receiver-owned source.
	ErrReservedSource = errors.New("store: reserved source")
	// ErrForeignSource: the batch names a source bound to another agent.
	ErrForeignSource = errors.New("store: source bound to another agent")
	// ErrSourceCap: the batch would exceed protocol.MaxAutoSourcesPerAgent.
	ErrSourceCap = errors.New("store: source cap exceeded")
)

// ClaimError is why ClaimSources rejected a batch. Nothing was claimed.
type ClaimError struct {
	// Kind is ErrReservedSource, ErrForeignSource or ErrSourceCap.
	Kind error
	// Source is the offending source ID ("" for ErrSourceCap).
	Source protocol.SourceID
	// Bound and New are the agent's bound sources and the new IDs of the
	// batch (ErrSourceCap only).
	Bound, New int
}

func (e *ClaimError) Error() string {
	switch e.Kind {
	case ErrSourceCap:
		return fmt.Sprintf("store: agent has %d sources and the batch adds %d, above the cap of %d",
			e.Bound, e.New, protocol.MaxAutoSourcesPerAgent)
	case ErrForeignSource:
		return fmt.Sprintf("store: source %q is bound to another agent", e.Source)
	}
	return fmt.Sprintf("store: source %q is reserved for the receiver", e.Source)
}

// Is matches e.Kind.
func (e *ClaimError) Is(target error) bool { return target == e.Kind }

// Code is the read-API error code to answer with (all are HTTP 403).
func (e *ClaimError) Code() api.ErrorCode {
	switch e.Kind {
	case ErrSourceCap:
		return api.CodeSourceCapExceeded
	case ErrForeignSource:
		return api.CodeForbiddenSource
	}
	return api.CodeReservedSource
}

// Claim is the result of a successful ClaimSources.
type Claim struct {
	// Disabled are the batch's sources that are disabled, sorted; drop
	// their snapshots and metrics.
	Disabled []protocol.SourceID
	// Claimed are the sources newly bound to the agent, sorted.
	Claimed []protocol.SourceID
}

// IsDisabled reports whether id is in c.Disabled.
func (c Claim) IsDisabled(id protocol.SourceID) bool {
	_, ok := slices.BinarySearch(c.Disabled, id)
	return ok
}

// ClaimSources authorizes every source a batch names (snapshots and metrics)
// for agentID, and binds the unknown ones to it, in one transaction (see the
// protocol package's trust boundary):
//
//   - a reserved ID fails with ErrReservedSource;
//   - an ID bound to another agent fails with ErrForeignSource;
//   - new IDs that would raise the agent's claimed sources (disabled ones
//     included, receiver-owned ones not) above
//     protocol.MaxAutoSourcesPerAgent fail with ErrSourceCap.
//
// On any error nothing is inserted. New IDs listed in
// Options.DisabledSources are created disabled. ids may repeat; each must be
// a valid SourceID.
func (s *Store) ClaimSources(ctx context.Context, agentID protocol.AgentID, ids []protocol.SourceID, now time.Time) (Claim, error) {
	if err := agentID.Validate(); err != nil {
		return Claim{}, fmt.Errorf("store: claim: %w", err)
	}
	uniq := slices.Clone(ids)
	slices.Sort(uniq)
	uniq = slices.Compact(uniq)
	for _, id := range uniq {
		if err := id.Validate(); err != nil {
			return Claim{}, fmt.Errorf("store: claim: %w", err)
		}
		if protocol.IsReservedSourceID(id) {
			return Claim{}, &ClaimError{Kind: ErrReservedSource, Source: id}
		}
	}
	claim := Claim{Disabled: []protocol.SourceID{}, Claimed: []protocol.SourceID{}}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `SELECT agent_id, enabled FROM sources WHERE project_id = ? AND id = ?`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		var fresh []protocol.SourceID
		for _, id := range uniq {
			var owner protocol.AgentID
			var enabled bool
			err := stmt.QueryRowContext(ctx, string(s.project), string(id)).Scan(&owner, &enabled)
			switch {
			case err == sql.ErrNoRows:
				fresh = append(fresh, id)
			case err != nil:
				return err
			case owner != agentID:
				return &ClaimError{Kind: ErrForeignSource, Source: id}
			case !enabled:
				claim.Disabled = append(claim.Disabled, id)
			}
		}
		if len(fresh) == 0 {
			return nil
		}
		var bound int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sources
			WHERE project_id = ? AND agent_id = ? AND receiver_owned = 0`, string(s.project), string(agentID)).Scan(&bound); err != nil {
			return err
		}
		if bound+len(fresh) > protocol.MaxAutoSourcesPerAgent {
			return &ClaimError{Kind: ErrSourceCap, Bound: bound, New: len(fresh)}
		}
		for _, id := range fresh {
			enabled := !s.isConfigDisabled(id)
			if _, err := tx.ExecContext(ctx, `INSERT INTO sources (project_id, id, agent_id, enabled, receiver_owned, created_at)
				VALUES (?, ?, ?, ?, 0, ?)`, string(s.project), string(id), string(agentID), boolInt(enabled), fmtTime(now)); err != nil {
				return err
			}
			claim.Claimed = append(claim.Claimed, id)
			if !enabled {
				claim.Disabled = append(claim.Disabled, id)
			}
		}
		return nil
	})
	if err != nil {
		var ce *ClaimError
		if errors.As(err, &ce) {
			return Claim{}, ce
		}
		return Claim{}, fmt.Errorf("store: claim sources: %w", err)
	}
	slices.Sort(claim.Disabled)
	return claim, nil
}

// EnsureReceiverSource creates the receiver-owned source id (e.g.
// protocol.DeadMansSwitchSourceID(agentID)) for agentID if it does not exist.
// id must be reserved; an existing id bound to another agent or not
// receiver-owned is an error.
func (s *Store) EnsureReceiverSource(ctx context.Context, id protocol.SourceID, agentID protocol.AgentID, now time.Time) error {
	if err := id.Validate(); err != nil {
		return fmt.Errorf("store: %w", err)
	}
	if !protocol.IsReservedSourceID(id) {
		return fmt.Errorf("store: receiver source %q must be reserved", id)
	}
	if err := agentID.Validate(); err != nil {
		return fmt.Errorf("store: receiver source %q: %w", id, err)
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var owner protocol.AgentID
		var receiverOwned bool
		err := tx.QueryRowContext(ctx, `SELECT agent_id, receiver_owned FROM sources WHERE project_id = ? AND id = ?`,
			string(s.project), string(id)).Scan(&owner, &receiverOwned)
		switch {
		case err == sql.ErrNoRows:
			_, err := tx.ExecContext(ctx, `INSERT INTO sources (project_id, id, agent_id, enabled, receiver_owned, created_at)
				VALUES (?, ?, ?, 1, 1, ?)`, string(s.project), string(id), string(agentID), fmtTime(now))
			return err
		case err != nil:
			return err
		case owner != agentID || !receiverOwned:
			return fmt.Errorf("store: source %q exists with another owner", id)
		}
		return nil
	})
}

// EnsureRelaySource creates the receiver-owned source id that belongs to no
// agent (empty agent_id) if it does not exist: the sources of relay-local
// collectors (collector.SourceID, collector.HealthSourceID) and the relay's
// own checks (e.g. engine.CloudReachabilitySourceID). id must be reserved
// and must not be a Dead-Man's-Switch source (those belong to an agent,
// EnsureReceiverSource); an existing id bound to an agent or not
// receiver-owned is an error.
func (s *Store) EnsureRelaySource(ctx context.Context, id protocol.SourceID, now time.Time) error {
	if err := id.Validate(); err != nil {
		return fmt.Errorf("store: %w", err)
	}
	if !protocol.IsReservedSourceID(id) || strings.HasPrefix(string(id), protocol.DeadMansSwitchSourcePrefix) {
		return fmt.Errorf("store: relay source %q must be reserved and not a Dead-Man's-Switch source", id)
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var owner string
		var receiverOwned bool
		err := tx.QueryRowContext(ctx, `SELECT agent_id, receiver_owned FROM sources WHERE project_id = ? AND id = ?`,
			string(s.project), string(id)).Scan(&owner, &receiverOwned)
		switch {
		case err == sql.ErrNoRows:
			_, err := tx.ExecContext(ctx, `INSERT INTO sources (project_id, id, agent_id, enabled, receiver_owned, created_at)
				VALUES (?, ?, '', 1, 1, ?)`, string(s.project), string(id), fmtTime(now))
			return err
		case err != nil:
			return err
		case owner != "" || !receiverOwned:
			return fmt.Errorf("store: source %q exists with another owner", id)
		}
		return nil
	})
}

// SetSourceEnabled enables or disables an existing source and reports
// whether the flag changed. It returns ErrNotFound for an unknown source.
// Disabling does not touch issues: the caller resolves the source's open
// issues through the reconciler.
func (s *Store) SetSourceEnabled(ctx context.Context, id protocol.SourceID, enabled bool) (bool, error) {
	var changed bool
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var cur bool
		err := tx.QueryRowContext(ctx, `SELECT enabled FROM sources WHERE project_id = ? AND id = ?`,
			string(s.project), string(id)).Scan(&cur)
		if err == sql.ErrNoRows {
			return ErrNotFound
		}
		if err != nil || cur == enabled {
			return err
		}
		changed = true
		_, err = tx.ExecContext(ctx, `UPDATE sources SET enabled = ? WHERE project_id = ? AND id = ?`,
			boolInt(enabled), string(s.project), string(id))
		return err
	})
	return changed, err
}

func (s *Store) isConfigDisabled(id protocol.SourceID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.disabled[id]
}

// SourceSync is the result of SyncDisabledSources: the sources whose enabled
// flag it changed, each sorted.
type SourceSync struct {
	// Disabled were enabled and are now disabled; resolve their open issues
	// (via the reconciler, with an empty snapshot).
	Disabled []protocol.SourceID
	// Enabled were disabled and are enabled again.
	Enabled []protocol.SourceID
}

// SyncDisabledSources makes ids the relay's set of disabled sources: every
// existing agent-claimed source is disabled iff it is in ids, and sources
// claimed later are created disabled iff they are in ids (replacing
// Options.DisabledSources). Receiver-owned sources are never changed, and
// IDs not yet known are only remembered.
//
// In the relay the config's disabled_sources list is the only switch, so
// the sync is two-way: a source removed from the list is re-enabled, and a
// change made with SetSourceEnabled is overwritten at the next sync (the
// store cannot tell a config-disabled source from one disabled otherwise).
// Call it at startup, before ingest starts.
func (s *Store) SyncDisabledSources(ctx context.Context, ids []protocol.SourceID) (SourceSync, error) {
	want := map[protocol.SourceID]bool{}
	for _, id := range ids {
		if err := id.Validate(); err != nil {
			return SourceSync{}, fmt.Errorf("store: sync disabled sources: %w", err)
		}
		want[id] = true
	}
	res := SourceSync{Disabled: []protocol.SourceID{}, Enabled: []protocol.SourceID{}}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id, enabled FROM sources WHERE project_id = ? AND receiver_owned = 0 ORDER BY id`,
			string(s.project))
		if err != nil {
			return err
		}
		for rows.Next() {
			var id protocol.SourceID
			var enabled bool
			if err := rows.Scan(&id, &enabled); err != nil {
				rows.Close()
				return err
			}
			switch {
			case want[id] && enabled:
				res.Disabled = append(res.Disabled, id)
			case !want[id] && !enabled:
				res.Enabled = append(res.Enabled, id)
			}
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, id := range res.Disabled {
			if _, err := tx.ExecContext(ctx, `UPDATE sources SET enabled = 0 WHERE project_id = ? AND id = ?`, string(s.project), string(id)); err != nil {
				return err
			}
		}
		for _, id := range res.Enabled {
			if _, err := tx.ExecContext(ctx, `UPDATE sources SET enabled = 1 WHERE project_id = ? AND id = ?`, string(s.project), string(id)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return SourceSync{}, fmt.Errorf("store: sync disabled sources: %w", err)
	}
	// Only after the commit, so claims never see a list the database lacks.
	s.mu.Lock()
	s.disabled = want
	s.mu.Unlock()
	return res, nil
}

// ListSources returns every source of the project, sorted by id.
func (s *Store) ListSources(ctx context.Context) ([]api.Source, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, agent_id, enabled, receiver_owned, created_at
		FROM sources WHERE project_id = ? ORDER BY id`, string(s.project))
	if err != nil {
		return nil, fmt.Errorf("store: list sources: %w", err)
	}
	defer rows.Close()
	out := []api.Source{}
	for rows.Next() {
		var src api.Source
		var id, agent, created string
		if err := rows.Scan(&id, &agent, &src.Enabled, &src.ReceiverOwned, &created); err != nil {
			return nil, err
		}
		src.ID, src.AgentID = protocol.SourceID(id), protocol.AgentID(agent)
		if src.CreatedAt, err = parseTime(created); err != nil {
			return nil, err
		}
		out = append(out, src)
	}
	return out, rows.Err()
}

// SourcesWithOpenIssues returns the sources of the project that have at
// least one open issue, sorted by id.
func (s *Store) SourcesWithOpenIssues(ctx context.Context) ([]protocol.SourceID, error) {
	return s.sourceIDs(ctx, "sources with open issues", `SELECT DISTINCT source_id FROM issues
		WHERE project_id = ? AND status = 'open' ORDER BY source_id`, string(s.project))
}

// AgentSourcesWithOpenIssues returns the sources bound to agent that have at
// least one open issue, sorted by id. Receiver-owned sources (the agent's
// Dead-Man's-Switch) are never included.
func (s *Store) AgentSourcesWithOpenIssues(ctx context.Context, agent protocol.AgentID) ([]protocol.SourceID, error) {
	return s.sourceIDs(ctx, "agent sources with open issues", `SELECT DISTINCT i.source_id FROM issues i
		JOIN sources src ON src.project_id = i.project_id AND src.id = i.source_id
		WHERE i.project_id = ? AND i.status = 'open' AND src.agent_id = ? AND src.receiver_owned = 0
		ORDER BY i.source_id`, string(s.project), string(agent))
}

// sourceIDs runs query, which selects one source ID column, and returns the
// IDs in query order (never nil). what names the query in errors.
func (s *Store) sourceIDs(ctx context.Context, what, query string, args ...any) ([]protocol.SourceID, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: %s: %w", what, err)
	}
	defer rows.Close()
	out := []protocol.SourceID{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, protocol.SourceID(id))
	}
	return out, rows.Err()
}
