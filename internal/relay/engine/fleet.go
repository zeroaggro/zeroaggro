package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/config"
	"github.com/zeroaggro/zeroaggro/internal/relay/store"
	"github.com/zeroaggro/zeroaggro/pkg/fleet"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/reconciler"
)

// Fleet version check (issue #115, ADR 0013)
//
// Each configured agent has a receiver-owned source
// protocol.VersionSourceID(agent.ID), created the first time it has an
// issue to hold. Its snapshot is fleet.Evaluate of the agent's last
// accepted heartbeat (agent_version, protocol version, update status), the
// relay's standing refusal of it (ADR 0002 §8) and the verified feed
// (Options.Feed). All version rules live in public/pkg/fleet; this file only
// feeds them and reconciles the result as it is.
//
// The fleet loop runs CheckFleet every FleetCheckInterval, on FeedChanged
// (the feed cache's OnChange) and after a heartbeat that changed what the
// check judges (store.RecordHeartbeat) or a recorded refusal; both wake it
// without blocking through a channel with a buffer of one, so ingest never
// waits on the feed or the evaluation.
//
// Decision 7 of #115: the source's open issues are read, Evaluate runs and
// the result is reconciled under the version scope's lock, the same lock
// every reconcile round of that scope takes. So two rounds (a heartbeat's
// and a feed change's) never carry each other's stale issues back.
//
// Mirror suppression: the relay judges an agent's version only while it
// holds the agent's data (holdsData): as its primary (no active_endpoint)
// or during a fallback run (store.AgentState.FallbackSince: data batches
// stamped "fallback"). Otherwise it is only the agent's heartbeat mirror:
// stamped "primary", or "fallback" before the cloud has accepted the
// agent's data (every agent start) and for good for an agent without
// data. The cloud judges that agent, so the relay keeps only its own
// refusal issue (the cloud cannot see it) and resolves the rest: one
// outdated agent pages once, and an agent start does not open and resolve
// a relay copy.
//
// Routing: the refusal issue carries the agent's dms_route_tags, like the
// Dead-Man's-Switch page it stands in for (routeRefusal); the other version
// issues carry none.

// FleetCheckInterval is how often the fleet loop re-evaluates every agent
// without a wake-up.
const FleetCheckInterval = time.Minute

// LoopFleet is the fleet loop's name, passed to Options.Ticker.
const LoopFleet = "fleet"

// FeedSource is the verified release feed the fleet check judges against;
// *fleet.FeedCache implements it.
type FeedSource interface {
	Snapshot() fleet.FeedSnapshot
}

// noFeed is the FeedSource of a relay with the feed disabled: every
// channel is unknown, so only the feed-independent rules apply.
type noFeed struct{}

func (noFeed) Snapshot() fleet.FeedSnapshot { return fleet.FeedSnapshot{} }

// FeedChanged wakes the fleet loop without blocking. Pass it as the feed
// cache's FeedOptions.OnChange.
func (e *Engine) FeedChanged() { e.wakeFleet() }

func (e *Engine) wakeFleet() {
	select {
	case e.fleetWake <- struct{}{}:
	default:
	}
}

// CheckFleet reconciles every configured agent's version source at the
// current time against the feed's current snapshot. The fleet loop calls
// it; it is exported for tests and manual triggers.
func (e *Engine) CheckFleet(ctx context.Context) error {
	now := e.clock()
	feed := e.feed.Snapshot()
	var errs []error
	for _, a := range e.cfg.Agents {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := e.checkVersion(ctx, a, feed, now); err != nil {
			errs = append(errs, fmt.Errorf("agent %s: %w", a.ID, err))
		}
	}
	return errors.Join(errs...)
}

// checkVersion reconciles agent's version source at now. Reading the open
// issues, Evaluate and the reconcile run under the scope lock (decision 7).
func (e *Engine) checkVersion(ctx context.Context, agent config.Agent, feed fleet.FeedSnapshot, now time.Time) error {
	sc := e.scope(protocol.VersionSourceID(string(agent.ID)))
	unlock := e.lockScope(sc)
	defer unlock()
	st, seen, err := e.st.AgentState(ctx, agent.ID)
	if err != nil || !seen {
		return err // never seen: nothing to judge, and no source yet
	}
	open, err := e.st.Standing(ctx, sc)
	if err != nil {
		return err
	}
	if e.hooks.onVersionRead != nil {
		e.hooks.onVersionRead(sc)
	}
	observed := fleet.Evaluate(versionSnapshot(agent, st), open, feed, protocol.Version)
	if !holdsData(st) {
		observed = slices.DeleteFunc(observed, func(o protocol.Observation) bool { return o.StableKey != fleet.KeyProtocolRefused })
	}
	routeRefusal(observed, agent)
	if len(observed) == 0 && len(open) == 0 {
		return nil // nothing to hold or resolve; skip the empty write
	}
	if err := e.ensureSource(sc.Source, func() error { return e.st.EnsureReceiverSource(ctx, sc.Source, agent.ID, now) }); err != nil {
		return err
	}
	res, err := e.reconcileLocked(ctx, sc, observed, now)
	if err != nil {
		return err
	}
	logVersionEvents(e, agent.ID, res)
	return nil
}

// routeRefusal gives the refusal issue in observed the agent's
// dms_route_tags: it stands in for the agent's Dead-Man's-Switch page, which
// carries them, so it must reach the same chats (with Telegram routes and
// no default chat, an untagged issue reaches none). The other version
// issues keep the default routing, as on the cloud.
func routeRefusal(observed []protocol.Observation, agent config.Agent) {
	for i := range observed {
		if observed[i].StableKey == fleet.KeyProtocolRefused {
			observed[i].RouteTags = slices.Clone(agent.DMSRouteTags)
		}
	}
}

// holdsData reports whether the relay holds the agent's data (see Mirror
// suppression above).
func holdsData(st store.AgentState) bool {
	switch st.ActiveEndpoint {
	case "":
		return true
	case protocol.ActiveEndpointFallback:
		return !st.FallbackSince.IsZero()
	default:
		return false
	}
}

// versionSnapshot is what fleet.Evaluate judges of agent.
func versionSnapshot(agent config.Agent, st store.AgentState) fleet.AgentSnapshot {
	snap := fleet.AgentSnapshot{
		Name: agent.Name, AgentVersion: st.AgentVersion, ProtocolVersion: st.ProtocolVersion, Update: st.Update,
	}
	if r := st.Refusal; r.Refused() {
		snap.Refusal = &fleet.Refusal{ProtocolVersion: r.ProtocolVersion, MinProtocol: r.MinProtocol}
	}
	return snap
}

func logVersionEvents(e *Engine, agent protocol.AgentID, res reconciler.Result) {
	for _, ev := range res.Events {
		e.log.Info("fleet version check", "agent", agent, "event", ev.Kind, "key", ev.Issue.StableKey, "severity", ev.Issue.Severity)
	}
}

// RecordRefusal records that the relay answered a batch of agent, whose
// token it authenticated, with 426 upgrade_required (ADR 0002 §8):
// version is the refused protocol version and min the relay's oldest
// accepted one (protocol.RefusedVersion). It writes at most once per
// store.RefusalWriteEvery and only for an agent the relay has heard from,
// never touches liveness, and wakes the fleet loop when it wrote. While
// the refusal stands, the agent's Dead-Man's-Switch does not page and its
// version source holds a critical fleet.KeyProtocolRefused issue.
func (e *Engine) RecordRefusal(ctx context.Context, agent config.Agent, version, min int, now time.Time) error {
	wrote, err := e.st.RecordRefusal(ctx, agent.ID, version, min, now.UTC().Truncate(time.Microsecond))
	if err != nil {
		return err
	}
	if wrote {
		e.wakeFleet()
	}
	return nil
}
