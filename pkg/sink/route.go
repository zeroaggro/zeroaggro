package sink

import (
	"slices"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Route is the routing rule of one sink: its route tags and its severity
// threshold. The cloud and the relay both decide every delivery with it
// (#144), so the two tiers cannot drift apart.
//
// The rule has three parts:
//
//   - Admits is the gate: the route tags match.
//   - Receives decides where a new occurrence opens: the gate passes and
//     the severity reaches the threshold.
//   - Keeps decides whether the sink gets an occurrence's next state: the
//     gate passes, and either the sink already holds the occurrence (sticky,
//     even below its threshold) or the severity reaches the threshold (the
//     occurrence escalates into the sink).
//
// So only a failing gate (a route-tag change) withdraws a held occurrence;
// the threshold never does. Whether a sink is enabled is the caller's
// concern: a disabled sink admits nothing.
type Route struct {
	// Tags are the sink's route tags; empty matches every issue.
	Tags []string
	// MinSeverity is the lowest severity the sink receives. The zero value
	// ranks below info, so it receives every issue, like info.
	MinSeverity protocol.Severity
}

// Admits reports whether the route tags match the issue's: an empty tag
// set matches every issue, otherwise any common tag does.
func (r Route) Admits(issue protocol.Issue) bool {
	if len(r.Tags) == 0 {
		return true
	}
	for _, t := range issue.RouteTags {
		if slices.Contains(r.Tags, t) {
			return true
		}
	}
	return false
}

// Receives reports whether a new occurrence of issue opens at the sink: it
// admits the issue and the severity ranks at least MinSeverity.
func (r Route) Receives(issue protocol.Issue) bool {
	return r.Admits(issue) && issue.Severity.Rank() >= r.MinSeverity.Rank()
}

// Keeps reports whether the sink gets issue's state, given whether it holds
// the occurrence already: it admits the issue, and it holds it or receives
// it.
func (r Route) Keeps(issue protocol.Issue, holds bool) bool {
	return r.Admits(issue) && (holds || r.Receives(issue))
}
