package collector

import (
	"context"
	"fmt"
	"net/url"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/agent/ingest"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// UpgradeRequiredKey is the stable key of the protocol collector's issue
// while a receiver refuses the agent's protocol version (426
// upgrade_required, ADR 0002 §8).
const UpgradeRequiredKey protocol.StableKey = "protocol:upgrade_required"

// UpgradeStatus is what the protocol collector reads about receivers that
// refuse the agent's protocol version (*ingest.Client).
type UpgradeStatus interface {
	UpgradeStatus() ingest.UpgradeStatus
}

// NewProtocol returns the collector of the agent's protocol source (the
// agent uses config.Config.ProtocolSourceID, "<host>/protocol"):
// UpgradeRequiredKey while a receiver's latest answer was 426
// upgrade_required, else an empty snapshot. The issue is critical while the
// primary refuses the agent, and warn while only the fallback does (the
// agent still reports to its primary; it only lost its failover). The ingest client knows every
// refusal of this agent process, and a new process asks the receivers
// again at once, so each snapshot judges the whole source: it never
// resolves an issue it cannot judge, and a refusal the agent no longer
// meets (after an upgrade) resolves on its first round. The source has
// nothing else on it, so the self-updater's own source ("<host>/update")
// keeps its standing set while the updater cannot start. A primary that
// refuses the agent sends the agent to its fallback, so the issue reaches
// the fallback. It has no metrics. Title and detail change only when the
// set of refusing receivers does, never with the backoff, so the issue
// does not re-notify.
func NewProtocol(source protocol.SourceID, upgrade UpgradeStatus) Collector {
	return &protocolCollector{source: source, upgrade: upgrade}
}

type protocolCollector struct {
	source  protocol.SourceID
	upgrade UpgradeStatus
}

func (c *protocolCollector) Name() string { return string(c.source) }

func (c *protocolCollector) Collect(_ context.Context, now time.Time) (Result, error) {
	var issues []protocol.Observation
	if o, ok := upgradeObservation(c.upgrade.UpgradeStatus()); ok {
		issues = append(issues, o)
	}
	return finish(c.source, now, issues, nil)
}

// upgradeObservation is the issue for st; ok is false while no receiver
// refuses the agent.
func upgradeObservation(st ingest.UpgradeStatus) (protocol.Observation, bool) {
	var primary, fallback *ingest.UpgradeRejection
	for i := range st.Rejecting {
		switch st.Rejecting[i].Endpoint {
		case "primary":
			primary = &st.Rejecting[i]
		case "fallback":
			fallback = &st.Rejecting[i]
		}
	}
	retry := fmt.Sprintf("The agent asks it again after a backoff of %s, doubling up to %s.",
		formatHours(ingest.UpgradeBackoffMin), formatHours(ingest.UpgradeBackoffMax))
	o := protocol.Observation{StableKey: UpgradeRequiredKey, Severity: protocol.SeverityCritical}
	switch {
	// A refusing primary is critical: the agent reports to its fallback
	// at best. A refusing fallback alone is warn: the agent reports as
	// usual, it only cannot fail over (ADR 0002 §8).
	case primary != nil && fallback != nil:
		o.Title = "Primary and fallback receivers no longer accept this agent version"
		o.Detail = "Both receivers answer 426 upgrade_required: " + refusal("primary", primary) + " " + refusal("fallback", fallback) +
			" The agent delivers nothing until one accepts it again. " + retry
	case primary != nil:
		o.Title = "Primary receiver no longer accepts this agent version"
		o.Detail = "The primary receiver answers 426 upgrade_required: " + refusal("primary", primary)
		if st.HasFallback {
			o.Detail += " The agent reports to its fallback meanwhile. " + retry
		} else {
			o.Detail += " The agent has no fallback and delivers nothing until the primary accepts it again. " + retry
		}
	case fallback != nil:
		o.Severity = protocol.SeverityWarn
		o.Title = "Fallback receiver no longer accepts this agent version"
		o.Detail = "The fallback receiver answers 426 upgrade_required: " + refusal("fallback", fallback) +
			" The agent keeps reporting to its primary, but cannot fail over to the fallback. " + retry
	default:
		return protocol.Observation{}, false
	}
	o.Detail += " Upgrade zeroaggro-agent to the current release."
	o.Title, o.Detail = wireText(o.Title), wireText(o.Detail)
	return o, true
}

// refusal describes one refusing receiver: its host (from the configured
// URL, never credentials or a path) and the versions involved. All of it
// is local configuration or a bounded number, so the text is stable.
func refusal(name string, r *ingest.UpgradeRejection) string {
	s := "the " + name + " receiver"
	if u, err := url.Parse(r.URL); err == nil && u.Host != "" {
		s += " (" + u.Host + ")"
	}
	s += fmt.Sprintf(" no longer accepts protocol version %d", protocol.Version)
	if r.MinVersion > 0 {
		s += fmt.Sprintf("; its oldest accepted version is %d", r.MinVersion)
	}
	return s + "."
}

// formatHours renders 15m as "15 minutes" and 6h as "6 hours".
func formatHours(d time.Duration) string {
	if d >= time.Hour && d%time.Hour == 0 {
		return fmt.Sprintf("%d hours", int(d/time.Hour))
	}
	return fmt.Sprintf("%d minutes", int(d/time.Minute))
}
