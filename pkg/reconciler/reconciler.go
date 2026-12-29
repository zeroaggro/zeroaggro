// Package reconciler turns a per-source snapshot into standing-issue
// lifecycle events (Open, Update, Resolve). Reconcile is pure; Process glues
// it to a Store. Both the relay and the cloud use it, so they agree on when
// an issue opens, changes, resolves and notifies.
package reconciler

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Scope is the unit of reconciliation: one source within one project. The
// same stable key in another scope is a different issue.
type Scope struct {
	Project protocol.ProjectID
	Source  protocol.SourceID
}

// Validate reports whether both IDs are well-formed.
func (s Scope) Validate() error {
	if err := s.Project.Validate(); err != nil {
		return err
	}
	return s.Source.Validate()
}

// EventKind is the lifecycle transition an Event describes.
type EventKind string

// Event kinds.
const (
	// EventOpen: a key appeared that was not standing.
	EventOpen EventKind = "open"
	// EventUpdate: a standing issue changed a visible field (severity,
	// title, detail, url or the set of route tags).
	EventUpdate EventKind = "update"
	// EventResolve: a standing issue is missing from the snapshot.
	EventResolve EventKind = "resolve"
)

// Event is one lifecycle transition for a sink to deliver.
type Event struct {
	// Kind is the transition.
	Kind EventKind
	// Issue is the state after the transition. For Resolve it has Status
	// resolved, ResolvedAt = now and LastSeenAt unchanged.
	Issue protocol.Issue
	// Previous is the state before the transition: set for Update and for
	// Resolve (the last open state), nil for Open. Sinks use it e.g. to
	// detect a route-tag change.
	Previous *protocol.Issue
	// Notify asks the sink to alert loudly. Open notifies iff the severity is
	// critical; Update notifies iff the severity escalates from non-critical
	// to critical (the only re-notify); Resolve never notifies.
	Notify bool
}

// Result is the outcome of one reconcile round.
type Result struct {
	// Events are the transitions, sorted by stable key.
	Events []Event
	// Standing is the new set of open issues of the scope, sorted by stable
	// key, with LastSeenAt = now. Resolved issues are not in it.
	Standing []protocol.Issue
}

// Reconcile compares the scope's open issues (standing) with the complete
// observed set and returns the events and the new standing set.
//
// An empty or nil observed slice means all clear. Reconcile never mutates its
// arguments.
//
// An error means a caller or storage bug, not normal flow: an invalid scope,
// a zero now, a standing issue outside the scope or not open, an observation
// that violates the wire contract (DecodeBatch already rejects those), or a
// duplicate stable key in standing or observed. On error the Result is empty.
func Reconcile(scope Scope, standing []protocol.Issue, observed []protocol.Observation, now time.Time) (Result, error) {
	if err := scope.Validate(); err != nil {
		return Result{}, fmt.Errorf("reconciler: invalid scope: %w", err)
	}
	if now.IsZero() {
		return Result{}, errors.New("reconciler: now must be set")
	}
	// Microsecond precision: stored timestamps (PostgreSQL timestamptz,
	// SQLite text) must round-trip exactly, because (ID, FirstSeenAt) is the
	// occurrence key.
	now = now.UTC().Truncate(time.Microsecond)

	prev := make(map[protocol.StableKey]protocol.Issue, len(standing))
	for _, is := range standing {
		if is.ProjectID != scope.Project || is.SourceID != scope.Source {
			return Result{}, fmt.Errorf("reconciler: standing issue %q is outside scope %s:%s", is.ID, scope.Project, scope.Source)
		}
		if is.Status != protocol.StatusOpen {
			return Result{}, fmt.Errorf("reconciler: standing issue %q has status %q, want open", is.ID, is.Status)
		}
		if _, dup := prev[is.StableKey]; dup {
			return Result{}, fmt.Errorf("reconciler: duplicate standing stable_key %q", is.StableKey)
		}
		prev[is.StableKey] = is
	}
	obs := make(map[protocol.StableKey]protocol.Observation, len(observed))
	for i, o := range observed {
		if err := o.Validate(); err != nil {
			return Result{}, fmt.Errorf("reconciler: observed[%d]: %w", i, err)
		}
		if _, dup := obs[o.StableKey]; dup {
			return Result{}, fmt.Errorf("reconciler: duplicate observed stable_key %q", o.StableKey)
		}
		obs[o.StableKey] = o
	}

	var res Result
	for _, o := range observed {
		next := protocol.Issue{
			ID:         protocol.IssueKey{Project: scope.Project, Source: scope.Source, StableKey: o.StableKey}.String(),
			ProjectID:  scope.Project,
			SourceID:   scope.Source,
			StableKey:  o.StableKey,
			Severity:   o.Severity,
			Title:      o.Title,
			Detail:     o.Detail,
			URL:        o.URL,
			RouteTags:  normalizeTags(o.RouteTags),
			Status:     protocol.StatusOpen,
			LastSeenAt: now,
		}
		old, existed := prev[o.StableKey]
		if !existed {
			next.FirstSeenAt = now
			res.Events = append(res.Events, Event{
				Kind:   EventOpen,
				Issue:  next,
				Notify: next.Severity == protocol.SeverityCritical,
			})
			res.Standing = append(res.Standing, next)
			continue
		}
		next.FirstSeenAt = old.FirstSeenAt
		if visibleChange(old, next) {
			p := cloneIssue(old)
			res.Events = append(res.Events, Event{
				Kind:     EventUpdate,
				Issue:    next,
				Previous: &p,
				Notify:   old.Severity != protocol.SeverityCritical && next.Severity == protocol.SeverityCritical,
			})
		}
		res.Standing = append(res.Standing, next)
	}
	for _, old := range standing {
		if _, still := obs[old.StableKey]; still {
			continue
		}
		p := cloneIssue(old)
		gone := cloneIssue(old)
		gone.Status = protocol.StatusResolved
		resolvedAt := now
		gone.ResolvedAt = &resolvedAt
		gone.RouteTags = normalizeTags(old.RouteTags)
		res.Events = append(res.Events, Event{Kind: EventResolve, Issue: gone, Previous: &p})
	}

	sort.SliceStable(res.Events, func(i, j int) bool {
		return res.Events[i].Issue.StableKey < res.Events[j].Issue.StableKey
	})
	sort.Slice(res.Standing, func(i, j int) bool {
		return res.Standing[i].StableKey < res.Standing[j].StableKey
	})
	return res, nil
}

// visibleChange reports whether a sink-visible field differs. Route tags
// compare as a set; both sides must already be normalized on next.
func visibleChange(old, next protocol.Issue) bool {
	return old.Severity != next.Severity ||
		old.Title != next.Title ||
		old.Detail != next.Detail ||
		old.URL != next.URL ||
		!slices.Equal(normalizeTags(old.RouteTags), next.RouteTags)
}

// normalizeTags returns a sorted, deduplicated, non-nil copy of tags.
func normalizeTags(tags []string) []string {
	out := slices.Clone(tags)
	if out == nil {
		out = []string{}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// cloneIssue deep-copies the slice and pointer fields of is so callers'
// standing data is never aliased by events.
func cloneIssue(is protocol.Issue) protocol.Issue {
	is.RouteTags = slices.Clone(is.RouteTags)
	if is.ResolvedAt != nil {
		t := *is.ResolvedAt
		is.ResolvedAt = &t
	}
	return is
}
