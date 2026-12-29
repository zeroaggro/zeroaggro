package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/config"
	"github.com/zeroaggro/zeroaggro/internal/relay/store"
	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// RejectError is why Ingest refused a whole batch. Nothing of the batch was
// written. Answer it with Code (HTTP Code.HTTPStatus()) and Field.
type RejectError struct {
	Code    api.ErrorCode
	Message string
	// Field is the offending source ID ("" for source_cap_exceeded).
	Field string
}

func (e *RejectError) Error() string { return e.Message }

// IngestResult describes an accepted batch.
type IngestResult struct {
	// Dropped are the batch's sources that are disabled; their snapshots and
	// metrics were dropped. Sorted.
	Dropped []protocol.SourceID
	// MetricsOutOfWindow counts samples dated outside the stored window
	// (older than the metrics retention, or too far in the future).
	MetricsOutOfWindow int
}

// Ingest accepts one decoded, validated batch from agent at now (the
// receiver clock), in this order:
//
//  1. Every source ID of the snapshots and metrics is claimed for the agent
//     (store.ClaimSources). A source bound to another agent, a reserved
//     zeroaggro/ ID or a batch over the source cap rejects the whole batch
//     with a *RejectError, and nothing is written.
//  2. The heartbeat is recorded: every accepted batch refreshes liveness,
//     stores the update status and protocol version and clears a refusal
//     (RecordRefusal). If the agent's Dead-Man's-Switch issue is open, it
//     is resolved now. If the version check's inputs changed, the fleet
//     loop is woken (fleet.go); Ingest does not wait for it.
//  3. Each snapshot's scope is reconciled, in source order. Snapshots of
//     disabled sources are dropped.
//  4. If b is a heartbeat mirror from an agent whose primary receiver holds
//     its snapshots (heartbeat-only, active_endpoint "primary"), the open
//     issues of the agent's own sources are resolved silently (see
//     failover.go).
//  5. The metrics (except those of disabled sources) are stored within the
//     config's metrics retention.
//  6. The delivery loop is woken; nothing is delivered inside Ingest.
//
// Any other error is a storage failure (e.g. the database is busy): answer
// it as temporarily unavailable. Steps already committed stay committed,
// which is safe: snapshots are complete, so the agent's next batch repairs
// the state.
func (e *Engine) Ingest(ctx context.Context, agent config.Agent, b protocol.Batch, now time.Time) (IngestResult, error) {
	now = now.UTC().Truncate(time.Microsecond)
	ids := make([]protocol.SourceID, 0, len(b.Snapshots)+len(b.Metrics))
	for _, s := range b.Snapshots {
		ids = append(ids, s.SourceID)
	}
	for _, m := range b.Metrics {
		ids = append(ids, m.SourceID)
	}
	claim, err := e.st.ClaimSources(ctx, agent.ID, ids, now)
	if err != nil {
		var ce *store.ClaimError
		if errors.As(err, &ce) {
			return IngestResult{}, &RejectError{Code: ce.Code(), Message: rejectMessage(ce), Field: string(ce.Source)}
		}
		return IngestResult{}, err
	}
	if len(claim.Claimed) > 0 {
		e.log.Info("sources claimed", "agent", agent.ID, "sources", claim.Claimed)
	}

	kind := store.HeartbeatOnly
	if len(b.Snapshots)+len(b.Metrics) > 0 {
		kind = store.WithData
	}
	if err := e.heartbeat(ctx, agent, b.Version, b.Heartbeat, kind, now); err != nil {
		return IngestResult{}, err
	}

	snaps := slices.Clone(b.Snapshots)
	slices.SortFunc(snaps, func(a, b protocol.Snapshot) int { return strings.Compare(string(a.SourceID), string(b.SourceID)) })
	for _, s := range snaps {
		if claim.IsDisabled(s.SourceID) {
			continue
		}
		if _, err := e.reconcile(ctx, s.SourceID, s.Issues, now); err != nil {
			return IngestResult{}, fmt.Errorf("engine: reconcile %s: %w", s.SourceID, err)
		}
	}

	if isMirror(b) {
		if err := e.resolveOnPrimary(ctx, agent, now); err != nil {
			return IngestResult{}, err
		}
	}

	metrics := b.Metrics
	if len(claim.Disabled) > 0 {
		metrics = slices.DeleteFunc(slices.Clone(metrics), func(m protocol.MetricSample) bool { return claim.IsDisabled(m.SourceID) })
	}
	mr, err := e.st.InsertMetrics(ctx, metrics, now, e.cfg.Retention.Metrics)
	if err != nil {
		return IngestResult{}, err
	}
	return IngestResult{Dropped: claim.Disabled, MetricsOutOfWindow: mr.Dropped}, nil
}

func rejectMessage(ce *store.ClaimError) string {
	switch ce.Kind {
	case store.ErrForeignSource:
		return fmt.Sprintf("source %q is bound to another agent; set hostname or source_id on this agent", ce.Source)
	case store.ErrSourceCap:
		return fmt.Sprintf("the batch adds %d sources to the agent's %d, above the cap of %d", ce.New, ce.Bound, protocol.MaxAutoSourcesPerAgent)
	}
	return fmt.Sprintf("source %q is reserved for the receiver (prefix %q)", ce.Source, protocol.ReservedSourcePrefix)
}
