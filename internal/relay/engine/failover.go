package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/config"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Failover recovery (issue #42, ADR 0002 §4 "Heartbeat mirror")
//
// The relay is normally an agent's fallback receiver. While the agent
// delivers to its primary (the cloud), it mirrors each heartbeat the
// primary accepted to the relay. Once the primary also holds the agent's
// current snapshots, the mirror is stamped heartbeat.active_endpoint
// "primary" (only batches to an agent's fallback ever carry the field). The
// relay records every mirror like any batch, so its Dead-Man's-Switch
// stays quiet for a healthy agent and still opens when the agent really
// dies (also while the cloud is down). It also resolves every open issue of
// the agent's own sources: they were reported while the agent was failed
// over to the relay, and no snapshot will ever reach the relay to update
// them. The resolve is a reconcile with an empty observation set, so it
// never notifies and the delivery loop deletes the sink messages.
//
// Only a heartbeat-only batch triggers it, as a mirror always is; a batch
// with snapshots or metrics is the agent's normal delivery to this receiver.
// Receiver-owned sources (the agent's Dead-Man's-Switch) and other agents'
// sources are never touched.

// isMirror reports whether b is a heartbeat mirror from an agent whose
// primary holds its current snapshots.
func isMirror(b protocol.Batch) bool {
	return b.Heartbeat.ActiveEndpoint == protocol.ActiveEndpointPrimary && len(b.Snapshots) == 0 && len(b.Metrics) == 0
}

// resolveOnPrimary resolves the open issues of agent's own sources after a
// heartbeat mirror (isMirror).
func (e *Engine) resolveOnPrimary(ctx context.Context, agent config.Agent, now time.Time) error {
	open, err := e.st.AgentSourcesWithOpenIssues(ctx, agent.ID)
	if err != nil || len(open) == 0 {
		return err
	}
	var resolved []protocol.SourceID
	for _, src := range open {
		if protocol.IsReservedSourceID(src) {
			continue
		}
		if _, err := e.reconcile(ctx, src, nil, now); err != nil {
			return fmt.Errorf("engine: resolve %s: %w", src, err)
		}
		resolved = append(resolved, src)
	}
	if len(resolved) > 0 {
		e.log.Info("agent is back on its primary receiver; resolved its issues here", "agent", agent.ID, "sources", resolved)
	}
	return nil
}
