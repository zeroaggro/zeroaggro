package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// AgentState is the stored heartbeat state of an agent.
type AgentState struct {
	ID           protocol.AgentID
	Hostname     string
	AgentVersion string
	OS           string
	Arch         string
	IntervalSec  int
	// RecoveryProbeSec is the last heartbeat's recovery_probe_sec (0: not
	// reported).
	RecoveryProbeSec int
	// ActiveEndpoint is the last heartbeat's active_endpoint: empty when the
	// relay is the agent's primary (or the agent predates the field), set
	// only when the relay is its fallback.
	ActiveEndpoint protocol.ActiveEndpoint
	// FailoverReason is the last batch's failover_reason: why the agent
	// failed over here, empty for an ordinary failover and on every other
	// stamp. An open code (protocol.FailoverReason): it may hold a reason
	// this release does not know.
	FailoverReason protocol.FailoverReason
	// FallbackSince and FallbackDataAt are the first and the latest batch
	// with data (snapshots or metrics) of the agent's current fallback run
	// (see RecordHeartbeat): FallbackDataAt - FallbackSince is how long the
	// agent has kept delivering its data here. Both are zero without a run
	// (the agent is not on "fallback", or it sent heartbeats only).
	FallbackSince  time.Time
	FallbackDataAt time.Time
	FirstSeenAt    time.Time
	LastSeenAt     time.Time
	// ProtocolVersion is the last accepted batch's wire protocol version
	// (0: not known, before migration 0009).
	ProtocolVersion int
	// Update is the last heartbeat's update status; nil when it had none
	// or the stored value cannot be read (protocol.DecodeStoredUpdateStatus).
	Update *protocol.UpdateStatus
	// Refusal is the relay's last 426 refusal of the agent (RecordRefusal),
	// zero without one; an accepted batch clears it.
	Refusal Refusal
}

// Refusal is a recorded 426 upgrade_required refusal (ADR 0002 §8).
type Refusal struct {
	// At is when it was recorded (zero: no refusal stands). It moves at
	// most once per RefusalWriteEvery.
	At time.Time
	// ProtocolVersion is the refused batch version, MinProtocol the relay's
	// oldest accepted version.
	ProtocolVersion, MinProtocol int
}

// Refused reports whether a refusal stands.
func (r Refusal) Refused() bool { return !r.At.IsZero() }

// RefusalWriteEvery bounds RecordRefusal: a standing refusal is written
// again at most this often, so a valid agent token cannot turn a stream of
// refused requests into a stream of writes.
const RefusalWriteEvery = time.Minute

// BatchKind says whether a recorded batch carried data.
type BatchKind int

const (
	// HeartbeatOnly is a batch without snapshots or metrics: a heartbeat,
	// or an agent's heartbeat mirror (ADR 0002 §4).
	HeartbeatOnly BatchKind = iota
	// WithData is a batch with snapshots or metrics. An agent stamps one
	// "fallback" only when it delivers to its fallback (failed over).
	WithData
)

// RecordHeartbeat stores hb, the heartbeat of an accepted batch of kind
// with wire protocol version protocolVersion, as agentID's latest
// heartbeat, seen at now. first_seen_at is set on the first heartbeat
// only. It stores hb.Update and protocolVersion and clears a standing
// refusal (RecordRefusal). versionChanged reports whether what the fleet
// version check judges changed: the agent's first heartbeat, or a new
// agent_version, protocol version, update status, active_endpoint or a
// fallback run starting or ending (mirror suppression), or a cleared
// refusal.
//
// It also keeps the agent's fallback run: the batches stamped "fallback"
// from the first one WithData on. A heartbeat-only "fallback" stamp is no
// evidence of a failover (an agent on its primary mirrors its heartbeats
// stamped "fallback" until the primary has accepted its data, and forever
// if it has none), so it neither starts nor extends a run, but it does not
// end one either. A batch WithData starts a run (fallback_since) unless one
// is going on, and moves fallback_data_at. A run ends with any other stamp,
// or with EndFallbackRun. A batch whose failover_reason differs from the
// last one ends the run too and, WithData, starts the next: a run has one
// reason, so an agent that goes from a refused primary (upgrade_required)
// to an unreachable one gets its full grace before the cloud check counts
// it. Silence alone never ends a run here: the store cannot tell an
// agent's silence from the relay's own downtime.
func (s *Store) RecordHeartbeat(ctx context.Context, agentID protocol.AgentID, protocolVersion int, hb protocol.Heartbeat, kind BatchKind, now time.Time) (versionChanged bool, err error) {
	if err := agentID.Validate(); err != nil {
		return false, fmt.Errorf("store: heartbeat: %w", err)
	}
	if err := hb.Validate(); err != nil {
		return false, fmt.Errorf("store: heartbeat: %w", err)
	}
	if protocolVersion < 1 {
		return false, fmt.Errorf("store: heartbeat: protocol version %d", protocolVersion)
	}
	update := ""
	if hb.Update != nil {
		raw, err := json.Marshal(hb.Update)
		if err != nil {
			return false, fmt.Errorf("store: heartbeat: %w", err)
		}
		update = string(raw)
	}
	t := fmtTime(now)
	// dataAt is now for a "fallback" batch with data, else NULL.
	var dataAt sql.NullString
	if hb.ActiveEndpoint == protocol.ActiveEndpointFallback && kind == WithData {
		dataAt = sql.NullString{String: t, Valid: true}
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var oldVersion, oldUpdate, oldEndpoint string
		var oldProtocol int
		var refused, oldRun bool
		err := tx.QueryRowContext(ctx, `SELECT agent_version, protocol_version, update_status_json, active_endpoint, refused_at IS NOT NULL,
			fallback_since IS NOT NULL
			FROM agents WHERE id = ?`, string(agentID)).Scan(&oldVersion, &oldProtocol, &oldUpdate, &oldEndpoint, &refused, &oldRun)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			versionChanged = true
		case err != nil:
			return err
		default:
			versionChanged = refused || oldVersion != hb.AgentVersion || oldProtocol != protocolVersion || oldUpdate != update ||
				oldEndpoint != string(hb.ActiveEndpoint)
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO agents
			(id, hostname, agent_version, os, arch, interval_sec, recovery_probe_sec, active_endpoint,
			 failover_reason, fallback_since, fallback_data_at, first_seen_at, last_seen_at,
			 protocol_version, update_status_json)
		VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?11, ?9, ?9, ?10, ?10, ?12, ?13)
		ON CONFLICT (id) DO UPDATE SET hostname = excluded.hostname, agent_version = excluded.agent_version,
			os = excluded.os, arch = excluded.arch, interval_sec = excluded.interval_sec,
			recovery_probe_sec = excluded.recovery_probe_sec, active_endpoint = excluded.active_endpoint,
			failover_reason = excluded.failover_reason,
			fallback_since = CASE WHEN excluded.active_endpoint <> 'fallback' THEN NULL
				WHEN excluded.failover_reason <> agents.failover_reason THEN ?9
				ELSE COALESCE(agents.fallback_since, ?9) END,
			fallback_data_at = CASE WHEN excluded.active_endpoint <> 'fallback' THEN NULL
				WHEN excluded.failover_reason <> agents.failover_reason THEN ?9
				ELSE COALESCE(?9, agents.fallback_data_at) END,
			last_seen_at = excluded.last_seen_at,
			protocol_version = excluded.protocol_version, update_status_json = excluded.update_status_json,
			refused_at = NULL, refused_protocol = 0, refused_min_protocol = 0`,
			string(agentID), hb.Hostname, hb.AgentVersion, hb.OS, hb.Arch, hb.IntervalSec,
			hb.RecoveryProbeSec, string(hb.ActiveEndpoint), dataAt, t, string(hb.FailoverReason),
			protocolVersion, update)
		if err != nil {
			return err
		}
		// A fallback run starting or ending changes whether the fleet
		// check judges the agent (engine holdsData), without a new stamp.
		var run bool
		if err := tx.QueryRowContext(ctx, `SELECT fallback_since IS NOT NULL FROM agents WHERE id = ?`, string(agentID)).Scan(&run); err != nil {
			return err
		}
		versionChanged = versionChanged || run != oldRun
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("store: heartbeat: %w", err)
	}
	return versionChanged, nil
}

// RecordRefusal records that the relay refused a batch of agentID with
// 426 upgrade_required at now: the refused protocol version and its own
// minimum (ADR 0002 §8). The caller has authenticated agentID's token; the
// versions come from protocol.RefusedVersion. Only an agent that already
// has a row (it sent an accepted heartbeat before) is written: it never
// creates one and never touches liveness (last_seen_at and the heartbeat
// fields), so a refused agent is neither alive nor dead to the relay's
// other checks. A standing refusal is written again only after
// RefusalWriteEvery. It reports whether it wrote.
func (s *Store) RecordRefusal(ctx context.Context, agentID protocol.AgentID, version, min int, now time.Time) (bool, error) {
	if err := agentID.Validate(); err != nil {
		return false, fmt.Errorf("store: refusal: %w", err)
	}
	if version < 1 || min <= version {
		return false, fmt.Errorf("store: refusal: protocol version %d with minimum %d is no refusal", version, min)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE agents SET refused_at = ?, refused_protocol = ?, refused_min_protocol = ?
		WHERE id = ? AND (refused_at IS NULL OR refused_at <= ?)`,
		fmtTime(now), version, min, string(agentID), fmtTime(now.Add(-RefusalWriteEvery)))
	if err != nil {
		return false, fmt.Errorf("store: refusal: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: refusal: %w", err)
	}
	return n > 0, nil
}

// EndFallbackRun ends agentID's fallback run if the agent has not been seen
// since lastSeen (the LastSeenAt its caller read): the relay saw it go
// silent for its Dead-Man's-Switch, so its next failover is a new run. A
// heartbeat recorded in the meantime keeps the run. It reports whether a
// run ended.
func (s *Store) EndFallbackRun(ctx context.Context, agentID protocol.AgentID, lastSeen time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE agents SET fallback_since = NULL, fallback_data_at = NULL
		WHERE id = ? AND last_seen_at = ? AND fallback_since IS NOT NULL`, string(agentID), fmtTime(lastSeen))
	if err != nil {
		return false, fmt.Errorf("store: end fallback run: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: end fallback run: %w", err)
	}
	return n > 0, nil
}

// ListAgentStates returns the heartbeat state of every agent that ever sent
// one, sorted by id.
func (s *Store) ListAgentStates(ctx context.Context) ([]AgentState, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+agentStateColumns+` FROM agents ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("store: list agents: %w", err)
	}
	defer rows.Close()
	out := []AgentState{}
	for rows.Next() {
		a, err := scanAgentState(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// AgentState returns id's heartbeat state; ok is false if id never sent a
// heartbeat.
func (s *Store) AgentState(ctx context.Context, id protocol.AgentID) (a AgentState, ok bool, err error) {
	a, err = scanAgentState(s.db.QueryRowContext(ctx, `SELECT `+agentStateColumns+` FROM agents WHERE id = ?`, string(id)))
	if errors.Is(err, sql.ErrNoRows) {
		return AgentState{}, false, nil
	}
	if err != nil {
		return AgentState{}, false, fmt.Errorf("store: agent state: %w", err)
	}
	return a, true, nil
}

const agentStateColumns = `id, hostname, agent_version, os, arch, interval_sec, recovery_probe_sec, active_endpoint, failover_reason, fallback_since, fallback_data_at, first_seen_at, last_seen_at,
	protocol_version, update_status_json, refused_at, refused_protocol, refused_min_protocol`

func scanAgentState(r rowScanner) (AgentState, error) {
	var a AgentState
	var id, endpoint, reason, first, last, update string
	var fallbackSince, fallbackDataAt, refusedAt sql.NullString
	if err := r.Scan(&id, &a.Hostname, &a.AgentVersion, &a.OS, &a.Arch, &a.IntervalSec, &a.RecoveryProbeSec, &endpoint, &reason, &fallbackSince, &fallbackDataAt, &first, &last,
		&a.ProtocolVersion, &update, &refusedAt, &a.Refusal.ProtocolVersion, &a.Refusal.MinProtocol); err != nil {
		return AgentState{}, err
	}
	a.Update = protocol.DecodeStoredUpdateStatus([]byte(update))
	a.ID = protocol.AgentID(id)
	a.ActiveEndpoint = protocol.ActiveEndpoint(endpoint)
	a.FailoverReason = protocol.FailoverReason(reason)
	var err error
	if a.FirstSeenAt, err = parseTime(first); err != nil {
		return AgentState{}, err
	}
	if a.LastSeenAt, err = parseTime(last); err != nil {
		return AgentState{}, err
	}
	for _, f := range []struct {
		dst *time.Time
		src sql.NullString
	}{{&a.FallbackSince, fallbackSince}, {&a.FallbackDataAt, fallbackDataAt}, {&a.Refusal.At, refusedAt}} {
		if f.src.Valid {
			if *f.dst, err = parseTime(f.src.String); err != nil {
				return AgentState{}, err
			}
		}
	}
	return a, nil
}

// NodeAgent is a configured agent, as the read API lists it.
type NodeAgent struct {
	ID   protocol.AgentID
	Name string
}

// Nodes assembles the read-API node of every agent in agents (the configured
// ones), sorted by id: heartbeat state and status at now (api.NodeStatusAt),
// the sources bound to it, its open-issue count and worst severity across
// those sources, and the newest sample per metric.
func (s *Store) Nodes(ctx context.Context, agents []NodeAgent, now time.Time) ([]api.Node, error) {
	states, err := s.ListAgentStates(ctx)
	if err != nil {
		return nil, err
	}
	byID := map[protocol.AgentID]AgentState{}
	for _, st := range states {
		byID[st.ID] = st
	}
	sources, err := s.ListSources(ctx)
	if err != nil {
		return nil, err
	}
	sourcesOf := map[protocol.AgentID][]protocol.SourceID{}
	for _, src := range sources {
		sourcesOf[src.AgentID] = append(sourcesOf[src.AgentID], src.ID)
	}
	counts, err := s.openCountsBySource(ctx)
	if err != nil {
		return nil, err
	}
	latest, err := s.LatestMetrics(ctx, nil)
	if err != nil {
		return nil, err
	}
	latestOf := map[protocol.SourceID][]api.LatestMetric{}
	for _, m := range latest {
		latestOf[m.SourceID] = append(latestOf[m.SourceID], m)
	}

	out := make([]api.Node, 0, len(agents))
	for _, a := range agents {
		n := api.Node{
			ID: a.ID, ProjectID: s.project, Name: a.Name,
			Sources: []protocol.SourceID{}, Latest: []api.LatestMetric{},
		}
		if st, ok := byID[a.ID]; ok {
			first, last, interval := st.FirstSeenAt, st.LastSeenAt, st.IntervalSec
			n.Hostname, n.AgentVersion, n.OS, n.Arch = st.Hostname, st.AgentVersion, st.OS, st.Arch
			n.IntervalSec, n.FirstSeenAt, n.LastSeenAt = &interval, &first, &last
			n.NextDueAt = api.NextDueAt(&last, interval)
			n.Update = st.Update
		}
		n.Status = api.NodeStatusAt(n.LastSeenAt, valueOr(n.IntervalSec, 0), now)
		for _, src := range sourcesOf[a.ID] { // sorted: ListSources orders by id
			n.Sources = append(n.Sources, src)
			n.Latest = append(n.Latest, latestOf[src]...)
			for sev, c := range counts[src] {
				n.OpenIssues += c
				if n.WorstSeverity == nil || sev.Rank() > n.WorstSeverity.Rank() {
					worst := sev
					n.WorstSeverity = &worst
				}
			}
		}
		out = append(out, n)
	}
	slices.SortFunc(out, func(a, b api.Node) int { return strings.Compare(string(a.ID), string(b.ID)) })
	return out, nil
}

func valueOr[T any](p *T, def T) T {
	if p == nil {
		return def
	}
	return *p
}

// openCountsBySource counts the project's open issues per source and
// severity.
func (s *Store) openCountsBySource(ctx context.Context) (map[protocol.SourceID]map[protocol.Severity]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT source_id, severity, COUNT(*) FROM issues
		WHERE project_id = ? AND status = 'open' GROUP BY source_id, severity`, string(s.project))
	if err != nil {
		return nil, fmt.Errorf("store: open counts: %w", err)
	}
	defer rows.Close()
	out := map[protocol.SourceID]map[protocol.Severity]int{}
	for rows.Next() {
		var src, sev string
		var n int
		if err := rows.Scan(&src, &sev, &n); err != nil {
			return nil, err
		}
		id := protocol.SourceID(src)
		if out[id] == nil {
			out[id] = map[protocol.Severity]int{}
		}
		out[id][protocol.Severity(sev)] = n
	}
	return out, rows.Err()
}
