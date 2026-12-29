package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/config"
	"github.com/zeroaggro/zeroaggro/internal/relay/store"
	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/reconciler"
)

// Dead-Man's-Switch
//
// Each configured agent has a receiver-owned source
// protocol.DeadMansSwitchSourceID(agent.ID), created on its first heartbeat.
// Its snapshot holds protocol.DeadMansSwitchObservation(agent.Name,
// lastSeen) with the agent's DMS route tags while api.DMSDue says the agent
// missed protocol.DeadMansSwitchMissedHeartbeats intervals, and is empty
// otherwise, which resolves the issue. The observation names the last
// heartbeat time, never a running age, so repeated checks during one outage
// produce no Update and no Telegram edit.
//
// An agent that never sent a heartbeat raises no alert. After Start, no DMS
// issue is opened (or resolved) while it is due until the startup grace
// (dmsStartupGrace) has passed: agents need that long to reach a relay that
// was down, so a relay restart does not page. A heartbeat always resolves
// an open DMS issue at once, grace or not.
//
// The heartbeat is recorded and the DMS is evaluated under the DMS scope's
// lock, so a check never opens an alert from a last-seen time that a
// concurrent heartbeat has already superseded.
//
// While the relay's refusal of the agent stands (it answered the agent's
// latest batch with 426 upgrade_required, ADR 0002 §8), the agent is not
// due: the relay refuses it, so its silence says nothing about whether it
// runs, and the fleet check holds a critical version issue for it instead
// (fleet.go). An open DMS issue resolves. An accepted batch clears the
// refusal.

// heartbeat records hb, the heartbeat of an accepted batch of kind and
// protocol version protocolVersion, for agent, resolves its open DMS issue
// and wakes the fleet loop if the version check's inputs changed.
func (e *Engine) heartbeat(ctx context.Context, agent config.Agent, protocolVersion int, hb protocol.Heartbeat, kind store.BatchKind, now time.Time) error {
	sc := e.scope(protocol.DeadMansSwitchSourceID(string(agent.ID)))
	unlock := e.lockScope(sc)
	defer unlock()
	changed, err := e.st.RecordHeartbeat(ctx, agent.ID, protocolVersion, hb, kind, now)
	if err != nil {
		return err
	}
	if changed {
		e.wakeFleet()
	}
	return e.checkAgentLocked(ctx, sc, agent, now)
}

// CheckDeadMansSwitch evaluates every configured agent's Dead-Man's-Switch
// at the current time. The dms loop calls it; it is exported for tests and
// manual triggers.
func (e *Engine) CheckDeadMansSwitch(ctx context.Context) error {
	now := e.clock()
	var errs []error
	for _, a := range e.cfg.Agents {
		if err := ctx.Err(); err != nil {
			return err
		}
		sc := e.scope(protocol.DeadMansSwitchSourceID(string(a.ID)))
		unlock := e.lockScope(sc)
		err := e.checkAgentLocked(ctx, sc, a, now)
		unlock()
		if err != nil {
			errs = append(errs, fmt.Errorf("agent %s: %w", a.ID, err))
		}
	}
	return errors.Join(errs...)
}

// checkAgentLocked opens or resolves agent's DMS issue at now. The caller
// holds sc's lock.
func (e *Engine) checkAgentLocked(ctx context.Context, sc reconciler.Scope, agent config.Agent, now time.Time) error {
	st, seen, err := e.st.AgentState(ctx, agent.ID)
	if err != nil || !seen {
		return err
	}
	if err := e.ensureSource(sc.Source, func() error { return e.st.EnsureReceiverSource(ctx, sc.Source, agent.ID, now) }); err != nil {
		return err
	}
	last := st.LastSeenAt
	due := !st.Refusal.Refused() && api.DMSDue(&last, st.IntervalSec, now)
	if due && now.Before(e.startedAt.Add(dmsStartupGrace(st))) {
		return nil // startup grace: leave the issue as it is
	}
	var observed []protocol.Observation
	if due {
		o := protocol.DeadMansSwitchObservation(agent.Name, last)
		o.RouteTags = slices.Clone(agent.DMSRouteTags)
		observed = []protocol.Observation{o}
	}
	if !due {
		standing, err := e.st.Standing(ctx, sc)
		if err != nil || len(standing) == 0 {
			return err // nothing to resolve; skip the empty write
		}
	}
	res, err := e.reconcileLocked(ctx, sc, observed, now)
	if err != nil {
		return err
	}
	for _, ev := range res.Events {
		e.log.Info("dead man's switch", "agent", agent.ID, "event", ev.Kind, "last_seen", last)
	}
	return nil
}

// dmsStartupGrace is how long after Start the relay waits before it opens
// (or resolves) the DMS issue of an agent that is due, from what the
// agent's last heartbeat said (issue #62):
//
//   - The heartbeat carried active_endpoint: the relay is the agent's
//     fallback. Agents mirror every heartbeat to their fallback, so the
//     relay hears from it on its next heartbeat whatever its recovery probe:
//     api.DMSStartupGrace(interval, 0), 3 intervals.
//   - It did not: the relay is the agent's primary (or the agent predates
//     the field). An agent that failed over to its fallback while the relay
//     was down returns only on its next recovery probe, so the grace is
//     api.DMSStartupGrace(interval, probe) with the reported probe, or
//     protocol.DefaultRecoveryProbeInterval if it reported none (no
//     fallback, or an older agent), as the cloud does. A longer grace only
//     delays a real page after a relay restart; a shorter one pages an agent
//     that was alive the whole time. The relay cannot tell an agent without
//     a fallback from an older one, so both get the longer grace; so does
//     every agent on the first start after migration 0003, until its next
//     heartbeat records its role.
func dmsStartupGrace(st store.AgentState) time.Duration {
	if st.ActiveEndpoint != "" {
		return api.DMSStartupGrace(st.IntervalSec, 0)
	}
	probe := st.RecoveryProbeSec
	if probe <= 0 {
		probe = int(protocol.DefaultRecoveryProbeInterval / time.Second)
	}
	return api.DMSStartupGrace(st.IntervalSec, probe)
}

// ensureSource runs create, which creates the receiver-owned source src if
// it does not exist, once per process.
func (e *Engine) ensureSource(src protocol.SourceID, create func() error) error {
	e.ensuredMu.Lock()
	done := e.ensured[src]
	e.ensuredMu.Unlock()
	if done {
		return nil
	}
	if err := create(); err != nil {
		return err
	}
	e.ensuredMu.Lock()
	e.ensured[src] = true
	e.ensuredMu.Unlock()
	return nil
}

// staleSources returns the sources that still have open issues although
// nothing will ever resolve them through ingest: disabled sources (their
// data is dropped), sources (claimed ones and Dead-Man's-Switch ones) of
// agents no longer in the config (they cannot authenticate), and
// receiver-owned sources without an agent (collector sources) that belong
// to no configured collector; the relay's own CloudReachabilitySourceID is
// kept (its check resolves it). Start
// resolves them with an empty snapshot. Checking for open issues, not for
// what the last config change touched, keeps this idempotent: a resolve
// that failed before a crash is retried on the next start.
func (e *Engine) staleSources(ctx context.Context) ([]protocol.SourceID, error) {
	open, err := e.st.SourcesWithOpenIssues(ctx)
	if err != nil || len(open) == 0 {
		return nil, err
	}
	sources, err := e.st.ListSources(ctx)
	if err != nil {
		return nil, err
	}
	var out []protocol.SourceID
	for _, s := range sources {
		if _, hasOpen := slices.BinarySearch(open, s.ID); !hasOpen {
			continue
		}
		if s.AgentID == "" && s.ReceiverOwned {
			if !s.Enabled || (!e.isCollectorSource(s.ID) && s.ID != CloudReachabilitySourceID) {
				out = append(out, s.ID)
			}
			continue
		}
		if _, configured := e.cfg.Agent(s.AgentID); !s.Enabled || !configured {
			out = append(out, s.ID)
		}
	}
	return out, nil
}
