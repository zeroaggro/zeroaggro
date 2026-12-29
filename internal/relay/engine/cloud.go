package engine

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zeroaggro/zeroaggro/internal/relay/store"
	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Cloud reachability (issue #127)
//
// The relay is the second site that notices when the cloud is gone: agents
// that cannot reach their primary receiver fail over to the relay and stamp
// every batch they send it heartbeat.active_endpoint "fallback" (ADR 0002
// §4). Only a stamped batch with data (snapshots or metrics) proves a
// failover: an agent on its primary mirrors its heartbeats stamped
// "fallback" too, until the primary has accepted its data (and forever if it
// has none). The store keeps each agent's fallback run, the first and the
// latest such data batch (store.AgentState.FallbackSince, FallbackDataAt);
// any other stamp ends it. Silence ends it only when this check, while the
// relay runs, finds the agent due for its Dead-Man's-Switch
// (store.EndFallbackRun): that alert pages then, so a later failover is a
// new outage. Shorter silences (an agent reboot) and the relay's own
// downtime keep the run.
//
// CheckCloudReachability (run by the dms loop, every DMSCheckInterval)
// keeps one aggregated issue on the receiver-owned, agent-less source
// CloudReachabilitySourceID:
//
//   - An agent is affected when it is configured, last stamped "fallback",
//     its run spans cloudGrace (FallbackDataAt - FallbackSince: data it kept
//     delivering here, not time since its first report) and it is not due
//     for its Dead-Man's-Switch (a dead agent is that alert's job, and its
//     last "fallback" says nothing about the cloud any more; its run ends). cloudGrace is
//     the agent's recovery probe interval plus CloudGraceHeartbeats of its
//     heartbeat intervals: after a short cloud outage an agent stays on the
//     relay until its next recovery probe, so a restart of the cloud never
//     pages, and a longer outage pages within about that time.
//   - While any agent is affected, the source holds one critical
//     observation (cloudUnreachableObservation) naming every affected agent
//     with the start of its run. It depends only on that, never on now, so a
//     steady outage yields no Update; an agent joining or leaving the list
//     edits the message silently. Only the open is loud.
//   - Without affected agents the source is reconciled empty, which resolves
//     the issue silently and deletes its message.
//   - Startup: after a relay restart the agents have not reported yet. While
//     an agent last seen on "fallback" is due inside its Dead-Man's-Switch
//     startup grace (dmsStartupGrace), the check changes nothing. The runs
//     survive the restart, so an outage that goes on keeps its issue as it
//     is, without a new page.
//
// The issue has no route tags, so it goes to the default chat. The relay
// does not probe the cloud itself: what counts is whether the agents reach
// it, and a probe from the relay's own uplink would add a second failure
// mode without catching an outage the agents miss (docs/relay-operations.md).
// An agent that sends no data (no collector, or all failing) never counts.
//
// Nor does an agent whose primary refuses its protocol version (issue #115,
// ADR 0002 §8): it stamps its batches failover_reason "upgrade_required",
// its primary is reachable, and the agent raises its own critical
// protocol:upgrade_required issue. Its run is checked for the
// Dead-Man's-Switch like any other. A reason this release does not know
// counts like none (an ordinary failover). Relays that predate the field
// ignore it and page "ZeroAggro Cloud unreachable" for such an agent.

// CloudReachabilitySourceID is the receiver-owned source of the relay's
// "ZeroAggro Cloud unreachable" issue.
const CloudReachabilitySourceID protocol.SourceID = protocol.ReservedSourcePrefix + "cloud-reachability"

// CloudUnreachableStableKey is the stable key of the one issue in
// CloudReachabilitySourceID.
const CloudUnreachableStableKey protocol.StableKey = "unreachable"

// CloudGraceHeartbeats is how many heartbeat intervals, on top of its
// recovery probe interval, an agent's fallback run must span before it
// counts as cut off from the cloud (cloudGrace).
const CloudGraceHeartbeats = 2

// cloudGrace is how long st's fallback run must span: its recovery probe
// interval (protocol.DefaultRecoveryProbeInterval if it reports none) plus
// CloudGraceHeartbeats heartbeat intervals.
func cloudGrace(st store.AgentState) time.Duration {
	probe := time.Duration(st.RecoveryProbeSec) * time.Second
	if probe <= 0 {
		probe = protocol.DefaultRecoveryProbeInterval
	}
	return probe + time.Duration(CloudGraceHeartbeats*st.IntervalSec)*time.Second
}

// cloudUnreachableTitle is the issue title.
const cloudUnreachableTitle = "ZeroAggro Cloud unreachable"

// fallbackAgent is an agent the cloud check counts as cut off from the
// cloud.
type fallbackAgent struct {
	Name  string
	Since time.Time
}

// CheckCloudReachability opens, updates or resolves the relay's
// cloud-unreachable issue at the current time (see the section comment).
// The dms loop calls it; it is exported for tests and manual triggers.
func (e *Engine) CheckCloudReachability(ctx context.Context) error {
	now := e.clock()
	sc := e.scope(CloudReachabilitySourceID)
	unlock := e.lockScope(sc)
	defer unlock()
	states, err := e.st.ListAgentStates(ctx)
	if err != nil {
		return err
	}
	v := e.cloudAffected(states, now)
	if v.unsettled {
		return nil // relay startup: leave the issue as it is
	}
	for _, st := range v.dead {
		ended, err := e.st.EndFallbackRun(ctx, st.ID, st.LastSeenAt)
		if err != nil {
			return err
		}
		if ended {
			e.log.Info("cloud reachability: fallback run ended, agent silent", "agent", st.ID)
		}
	}
	affected := v.affected
	var observed []protocol.Observation
	if len(affected) > 0 {
		if err := e.ensureSource(sc.Source, func() error { return e.st.EnsureRelaySource(ctx, sc.Source, now) }); err != nil {
			return err
		}
		observed = []protocol.Observation{cloudUnreachableObservation(affected)}
	} else {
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
		e.log.Info("cloud reachability", "event", ev.Kind, "agents_on_fallback", len(affected))
	}
	return nil
}

// cloudVerdict is what cloudAffected found.
type cloudVerdict struct {
	// affected are the agents that count as cut off from the cloud, in
	// agent ID order.
	affected []fallbackAgent
	// unsettled: an agent last seen on "fallback" is due inside its
	// startup grace; the relay cannot tell yet and changes nothing.
	unsettled bool
	// dead are the agents on "fallback" with a run that are due for their
	// Dead-Man's-Switch past the startup grace; their runs end.
	dead []store.AgentState
}

// cloudAffected evaluates the agents' states at now (states is sorted by
// ID).
func (e *Engine) cloudAffected(states []store.AgentState, now time.Time) cloudVerdict {
	var v cloudVerdict
	for _, st := range states {
		agent, configured := e.cfg.Agent(st.ID)
		if !configured || st.ActiveEndpoint != protocol.ActiveEndpointFallback {
			continue
		}
		last := st.LastSeenAt
		if api.DMSDue(&last, st.IntervalSec, now) {
			if now.Before(e.startedAt.Add(dmsStartupGrace(st))) {
				return cloudVerdict{unsettled: true}
			}
			if !st.FallbackSince.IsZero() {
				v.dead = append(v.dead, st) // the Dead-Man's-Switch pages for it
			}
			continue
		}
		if st.FailoverReason == protocol.FailoverReasonUpgradeRequired {
			continue // refused, not cut off: the agent's own issue says so
		}
		if st.FallbackSince.IsZero() || st.FallbackDataAt.Sub(st.FallbackSince) < cloudGrace(st) {
			continue
		}
		v.affected = append(v.affected, fallbackAgent{Name: agent.Name, Since: st.FallbackSince})
	}
	return v
}

// cloudDetailTailRoom is kept free in the detail for the "… and N more" line.
const cloudDetailTailRoom = 32

// cloudUnreachableObservation is the observation for the affected agents
// (non-empty): one line per agent with the start of its failover, as many
// as fit MaxDetailLen, then "… and N more". The result passes Validate.
func cloudUnreachableObservation(affected []fallbackAgent) protocol.Observation {
	var b strings.Builder
	if len(affected) == 1 {
		b.WriteString("1 agent delivers to this relay instead of ZeroAggro Cloud:")
	} else {
		fmt.Fprintf(&b, "%d agents deliver to this relay instead of ZeroAggro Cloud:", len(affected))
	}
	for i, a := range affected {
		line := "\n" + protocol.TitleWithSuffix(a.Name, " since "+a.Since.UTC().Format(time.RFC3339), "Agent")
		if utf8.RuneCountInString(b.String())+utf8.RuneCountInString(line)+cloudDetailTailRoom > protocol.MaxDetailLen {
			fmt.Fprintf(&b, "\n… and %d more", len(affected)-i)
			break
		}
		b.WriteString(line)
	}
	return protocol.Observation{
		StableKey: CloudUnreachableStableKey,
		Severity:  protocol.SeverityCritical,
		Title:     cloudUnreachableTitle,
		Detail:    b.String(),
	}
}
