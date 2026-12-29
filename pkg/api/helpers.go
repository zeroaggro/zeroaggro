package api

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// MetricUnit returns the unit encoded in a metric name's suffix: "percent",
// "bytes", "seconds" or "count" for _percent, _bytes, _seconds or _count,
// and "" for any other name.
func MetricUnit(name string) string {
	for _, u := range [...]string{"percent", "bytes", "seconds", "count"} {
		if strings.HasSuffix(name, "_"+u) {
			return u
		}
	}
	return ""
}

// heartbeatAge returns now - lastSeen, and interval as a Duration with
// intervalSec < 1 treated as 1 (protocol.Heartbeat guarantees >= 1).
func heartbeatAge(lastSeen time.Time, intervalSec int, now time.Time) (age, interval time.Duration) {
	return now.Sub(lastSeen), time.Duration(max(intervalSec, 1)) * time.Second
}

// NodeStatusAt derives a node's status at now from its last heartbeat and
// its send interval:
//
//   - never_seen if lastSeen is nil;
//   - ok if now - lastSeen <= 1.5 * interval;
//   - late if it is < protocol.DeadMansSwitchMissedHeartbeats * interval;
//   - missing otherwise (the Dead-Man's-Switch is due, see DMSDue).
//
// intervalSec < 1 is treated as 1.
func NodeStatusAt(lastSeen *time.Time, intervalSec int, now time.Time) NodeStatus {
	if lastSeen == nil {
		return NodeNeverSeen
	}
	age, interval := heartbeatAge(*lastSeen, intervalSec, now)
	switch {
	case age <= interval*3/2:
		return NodeOK
	case age < protocol.DeadMansSwitchMissedHeartbeats*interval:
		return NodeLate
	}
	return NodeMissing
}

// DMSDue reports whether an agent's Dead-Man's-Switch should be open at now:
// it has sent at least one heartbeat (lastSeen non-nil) and
// now - lastSeen >= protocol.DeadMansSwitchMissedHeartbeats * interval. It agrees with
// NodeStatusAt returning NodeMissing. intervalSec < 1 is treated as 1.
func DMSDue(lastSeen *time.Time, intervalSec int, now time.Time) bool {
	return NodeStatusAt(lastSeen, intervalSec, now) == NodeMissing
}

// DMSStartupGrace is how long a receiver that just started waits before it
// opens a Dead-Man's-Switch issue for an agent with intervalSec and
// recoveryProbeSec (protocol.Heartbeat.RecoveryProbeSec):
// max(protocol.DeadMansSwitchMissedHeartbeats intervals, recoveryProbeSec +
// one interval). The first term is the span after which a running receiver
// declares the agent missing. The second covers an agent that failed over
// while the receiver was down: it returns on its next recovery probe, at
// most recoveryProbeSec after the restart, and its heartbeat follows within
// one interval. recoveryProbeSec <= 0 drops the second term (a receiver that
// sees every heartbeat, such as the relay, or one that assumes a default
// itself). Resolving is never delayed. intervalSec < 1 is treated as 1.
func DMSStartupGrace(intervalSec, recoveryProbeSec int) time.Duration {
	interval := time.Duration(max(intervalSec, 1)) * time.Second
	grace := protocol.DeadMansSwitchMissedHeartbeats * interval
	if recoveryProbeSec > 0 {
		grace = max(grace, time.Duration(recoveryProbeSec)*time.Second+interval)
	}
	return grace
}

// NextDueAt returns when the next heartbeat is expected, lastSeen +
// interval (UTC), or nil if lastSeen is nil. intervalSec < 1 is treated as 1.
func NextDueAt(lastSeen *time.Time, intervalSec int) *time.Time {
	if lastSeen == nil {
		return nil
	}
	_, interval := heartbeatAge(*lastSeen, intervalSec, *lastSeen)
	t := lastSeen.Add(interval).UTC()
	return &t
}

// CompareOpenIssues orders open issues for display: severity descending,
// then first_seen_at ascending, then id ascending. It is a total order for
// open issues (one open occurrence per id).
func CompareOpenIssues(a, b protocol.Issue) int {
	if c := cmp.Compare(b.Severity.Rank(), a.Severity.Rank()); c != 0 {
		return c
	}
	if c := a.FirstSeenAt.Compare(b.FirstSeenAt); c != 0 {
		return c
	}
	return strings.Compare(a.ID, b.ID)
}

// CompareResolvedIssues orders resolved issues: resolved_at descending, then
// id ascending, then first_seen_at descending (a total order over
// occurrences).
func CompareResolvedIssues(a, b protocol.Issue) int {
	if c := resolvedAt(b).Compare(resolvedAt(a)); c != 0 {
		return c
	}
	if c := strings.Compare(a.ID, b.ID); c != 0 {
		return c
	}
	return b.FirstSeenAt.Compare(a.FirstSeenAt)
}

func resolvedAt(is protocol.Issue) time.Time {
	if is.ResolvedAt == nil {
		return time.Time{}
	}
	return *is.ResolvedAt
}

// CompareIssues is the order of IssuesResponse: every open issue (by
// CompareOpenIssues) before every resolved one (by CompareResolvedIssues).
func CompareIssues(a, b protocol.Issue) int {
	ao, bo := a.Status == protocol.StatusOpen, b.Status == protocol.StatusOpen
	switch {
	case ao && bo:
		return CompareOpenIssues(a, b)
	case ao:
		return -1
	case bo:
		return 1
	}
	return CompareResolvedIssues(a, b)
}

// SortIssues sorts issues in place by CompareIssues.
func SortIssues(issues []protocol.Issue) {
	slices.SortFunc(issues, CompareIssues)
}

// BuildHomepage summarizes the open issues of a project at now: counts per
// severity, status zero_aggro iff nothing is open, and the first limit
// issues by CompareOpenIssues. Entries of open that are not open are
// ignored. limit < 0 is treated as 0. open is not modified.
func BuildHomepage(open []protocol.Issue, limit int, now time.Time) Homepage {
	h := Homepage{Status: HomepageZeroAggro, Top: []HomepageIssue{}, GeneratedAt: now.UTC()}
	sorted := make([]protocol.Issue, 0, len(open))
	for _, is := range open {
		if is.Status != protocol.StatusOpen {
			continue
		}
		sorted = append(sorted, is)
		switch is.Severity {
		case protocol.SeverityCritical:
			h.Critical++
		case protocol.SeverityWarn:
			h.Warn++
		case protocol.SeverityInfo:
			h.Info++
		}
	}
	h.Open = len(sorted)
	if h.Open > 0 {
		h.Status = HomepageAggro
	}
	slices.SortFunc(sorted, CompareOpenIssues)
	for _, is := range sorted[:min(max(limit, 0), len(sorted))] {
		h.Top = append(h.Top, HomepageIssue{
			ID:          is.ID,
			Severity:    is.Severity,
			Title:       is.Title,
			SourceID:    is.SourceID,
			URL:         is.URL,
			FirstSeenAt: is.FirstSeenAt.UTC(),
		})
	}
	return h
}
