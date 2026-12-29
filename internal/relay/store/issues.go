package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/reconciler"
)

// Store implements reconciler.Store.
var _ reconciler.Store = (*Store)(nil)

const issueCols = `id, first_seen_at, project_id, source_id, stable_key, severity, title, detail, url,
	route_tags, status, last_seen_at, resolved_at`

// issueColsQ is issueCols qualified with the "i." table alias.
const issueColsQ = `i.id, i.first_seen_at, i.project_id, i.source_id, i.stable_key, i.severity, i.title, i.detail, i.url,
	i.route_tags, i.status, i.last_seen_at, i.resolved_at`

type rowScanner interface{ Scan(dest ...any) error }

// scanIssue reads one row selected with issueCols (plus extra trailing
// destinations, if any).
func scanIssue(r rowScanner, extra ...any) (protocol.Issue, error) {
	var (
		is                 protocol.Issue
		first, last, tags  string
		resolved           sql.NullString
		project, source    string
		stableKey, sev, st string
	)
	dest := append([]any{&is.ID, &first, &project, &source, &stableKey, &sev, &is.Title, &is.Detail, &is.URL,
		&tags, &st, &last, &resolved}, extra...)
	if err := r.Scan(dest...); err != nil {
		return protocol.Issue{}, err
	}
	is.ProjectID, is.SourceID, is.StableKey = protocol.ProjectID(project), protocol.SourceID(source), protocol.StableKey(stableKey)
	is.Severity, is.Status = protocol.Severity(sev), protocol.Status(st)
	var err error
	if is.FirstSeenAt, err = parseTime(first); err != nil {
		return protocol.Issue{}, err
	}
	if is.LastSeenAt, err = parseTime(last); err != nil {
		return protocol.Issue{}, err
	}
	if is.ResolvedAt, err = parseNullTime(resolved); err != nil {
		return protocol.Issue{}, err
	}
	if err := json.Unmarshal([]byte(tags), &is.RouteTags); err != nil {
		return protocol.Issue{}, fmt.Errorf("store: bad route_tags of %s: %w", is.ID, err)
	}
	if is.RouteTags == nil {
		is.RouteTags = []string{}
	}
	return is, nil
}

func queryIssues(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, query string, args ...any) ([]protocol.Issue, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []protocol.Issue{}
	for rows.Next() {
		is, err := scanIssue(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, is)
	}
	return out, rows.Err()
}

func encodeTags(tags []string) (string, error) {
	if tags == nil {
		tags = []string{}
	}
	b, err := json.Marshal(tags)
	return string(b), err
}

func (s *Store) checkScope(scope reconciler.Scope) error {
	if err := scope.Validate(); err != nil {
		return fmt.Errorf("store: invalid scope: %w", err)
	}
	if scope.Project != s.project {
		return fmt.Errorf("store: scope project %q is not the store's project %q", scope.Project, s.project)
	}
	return nil
}

// Standing returns the open issues of scope, and only those, sorted by
// stable key.
func (s *Store) Standing(ctx context.Context, scope reconciler.Scope) ([]protocol.Issue, error) {
	if err := s.checkScope(scope); err != nil {
		return nil, err
	}
	return queryIssues(ctx, s.db, `SELECT `+issueCols+` FROM issues
		WHERE project_id = ? AND source_id = ? AND status = 'open' ORDER BY stable_key`,
		string(scope.Project), string(scope.Source))
}

// Commit persists a reconcile round in one transaction (see
// reconciler.Store), and in the same transaction coalesces each event into
// the delivery state (sink_messages) of the sinks the route resolver
// admits, by the shared routing rule (sink.Route): a sink holds an
// occurrence while it has a row for it whose pending action is not
// "resolve"; the severity threshold decides only where an occurrence opens
// or escalates into, so a held occurrence keeps its updates and its real
// resolve (sticky, like the cloud).
//
//   - Open: a pending "open" row per sink that receives the issue (notify =
//     event notify).
//   - Update: an admitted sink that holds the occurrence and has a live
//     message gets pending "update" with a sticky notify (an earlier pending
//     update's notify is kept); without a message yet, pending "open" with
//     notify iff the issue is critical or a loud Open was already pending. An admitted sink that does not hold
//     it but receives it gets a pending "open" likewise (or, for a row
//     pending "resolve", the same keep rule). Any other sink that holds it
//     is retired: pending "resolve" if it has a message, else its row is
//     deleted.
//   - Resolve: rows without a message are deleted, rows with one get
//     pending "resolve".
//
// A row that would be deleted but is leased (an Open in flight) gets a
// pending "resolve" instead; every change of a row's pending action bumps
// its revision, which the lease's commit merges with (lease.go). A row in
// retry backoff (attempts > 0) keeps its next_attempt_at.
// Standing issues are upserted by (id, first_seen_at); a resolved row is
// never modified. Any violation rolls the whole round back.
func (s *Store) Commit(ctx context.Context, scope reconciler.Scope, res reconciler.Result) error {
	if err := s.checkScope(scope); err != nil {
		return err
	}
	inScope := func(is protocol.Issue) bool {
		return is.ProjectID == scope.Project && is.SourceID == scope.Source && is.ID == is.Key().String()
	}
	for _, is := range res.Standing {
		if !inScope(is) || is.Status != protocol.StatusOpen || is.ResolvedAt != nil {
			return fmt.Errorf("store: standing issue %q is not an open issue of the scope", is.ID)
		}
	}
	for _, ev := range res.Events {
		if !inScope(ev.Issue) {
			return fmt.Errorf("store: event issue %q is outside the scope", ev.Issue.ID)
		}
		if ev.Kind == reconciler.EventResolve && (ev.Issue.Status != protocol.StatusResolved || ev.Issue.ResolvedAt == nil) {
			return fmt.Errorf("store: resolve event for %q lacks resolved state", ev.Issue.ID)
		}
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		for _, ev := range res.Events {
			if ev.Kind != reconciler.EventResolve {
				continue
			}
			r, err := tx.ExecContext(ctx, `UPDATE issues SET status = 'resolved', resolved_at = ?
				WHERE id = ? AND first_seen_at = ? AND status = 'open'`,
				fmtTime(*ev.Issue.ResolvedAt), ev.Issue.ID, fmtTime(ev.Issue.FirstSeenAt))
			if err != nil {
				return fmt.Errorf("store: resolve %s: %w", ev.Issue.ID, err)
			}
			if err := expectOne(r, "resolve "+ev.Issue.ID+" (no open occurrence)"); err != nil {
				return err
			}
		}
		for _, is := range res.Standing {
			tags, err := encodeTags(is.RouteTags)
			if err != nil {
				return err
			}
			r, err := tx.ExecContext(ctx, `INSERT INTO issues (`+issueCols+`)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'open', ?, NULL)
				ON CONFLICT (id, first_seen_at) DO UPDATE SET
					severity = excluded.severity, title = excluded.title, detail = excluded.detail,
					url = excluded.url, route_tags = excluded.route_tags, last_seen_at = excluded.last_seen_at
				WHERE issues.status = 'open'`,
				is.ID, fmtTime(is.FirstSeenAt), string(is.ProjectID), string(is.SourceID), string(is.StableKey),
				string(is.Severity), is.Title, is.Detail, is.URL, tags, fmtTime(is.LastSeenAt))
			if err != nil {
				return fmt.Errorf("store: upsert %s: %w", is.ID, err)
			}
			if err := expectOne(r, "upsert "+is.ID+" (resolved occurrence)"); err != nil {
				return err
			}
		}
		for _, ev := range res.Events {
			if err := s.coalesce(ctx, tx, ev); err != nil {
				return fmt.Errorf("store: delivery state of %s: %w", ev.Issue.ID, err)
			}
		}
		return nil
	})
}

// routedSinks returns the sinks that admit is, sorted by ID, one entry per
// ID (the resolver's first).
func (s *Store) routedSinks(is protocol.Issue) []RoutedSink {
	if s.routes == nil {
		return nil
	}
	cp := is
	cp.RouteTags = slices.Clone(is.RouteTags)
	var out []RoutedSink
	seen := map[string]bool{}
	for _, r := range s.routes(cp) {
		if r.ID == "" || seen[r.ID] {
			continue
		}
		seen[r.ID] = true
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b RoutedSink) int { return strings.Compare(a.ID, b.ID) })
	return out
}

type sinkRowState struct {
	msgID   string
	pending PendingAction
	notify  bool
}

// holds reports whether the row holds its occurrence for the sink: it
// exists and is not on its way out (pending "resolve").
func (st sinkRowState) holds() bool { return st.pending != ActionResolve }

// occurrenceRows edits the sink_messages rows of one occurrence inside a
// transaction. Commit (coalesce) and Reroute share it, so both apply the
// same routing rules.
type occurrenceRows struct {
	s        *Store
	ctx      context.Context
	tx       *sql.Tx
	is       protocol.Issue
	first    string
	existing map[string]sinkRowState
}

// loadOccurrenceRows reads the current rows of is's occurrence.
func (s *Store) loadOccurrenceRows(ctx context.Context, tx *sql.Tx, is protocol.Issue) (*occurrenceRows, error) {
	o := &occurrenceRows{s: s, ctx: ctx, tx: tx, is: is, first: fmtTime(is.FirstSeenAt), existing: map[string]sinkRowState{}}
	rows, err := tx.QueryContext(ctx, `SELECT sink_id, external_msg_id, pending_action, pending_notify
		FROM sink_messages WHERE issue_id = ? AND first_seen_at = ?`, is.ID, o.first)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		var st sinkRowState
		if err := rows.Scan(&id, &st.msgID, &st.pending, &st.notify); err != nil {
			rows.Close()
			return nil, err
		}
		o.existing[id] = st
	}
	return o, rows.Close()
}

// insert adds a pending "open" row for sinkID.
func (o *occurrenceRows) insert(sinkID string, notify bool) error {
	_, err := o.tx.ExecContext(o.ctx, `INSERT INTO sink_messages
		(sink_id, issue_id, first_seen_at, project_id, source_id, pending_action, pending_notify)
		VALUES (?, ?, ?, ?, ?, 'open', ?)`,
		sinkID, o.is.ID, o.first, string(o.is.ProjectID), string(o.is.SourceID), boolInt(notify))
	return err
}

// setPending sets the pending action of sinkID's row and bumps its
// revision (a delivery lease on the row then merges at commit); a row in
// retry backoff (attempts > 0) keeps its next_attempt_at.
func (o *occurrenceRows) setPending(sinkID string, action PendingAction, notify bool) error {
	_, err := o.tx.ExecContext(o.ctx, `UPDATE sink_messages SET pending_action = ?, pending_notify = ?,
			revision = revision + 1,
			next_attempt_at = CASE WHEN attempts > 0 THEN next_attempt_at ELSE NULL END
		WHERE sink_id = ? AND issue_id = ? AND first_seen_at = ?`,
		string(action), boolInt(notify), sinkID, o.is.ID, o.first)
	return err
}

// retire takes a sink's row off the occurrence: delete it if nothing was
// posted, else ask for the message to be resolved, as a withdrawal (the
// sink no longer keeps the occurrence) or a real resolve. A leased row
// without a message (an Open in flight) also gets a pending "resolve", so a
// message that lands after all is still removed (see CommitDelivery).
func (o *occurrenceRows) retire(sinkID string, withdrawn bool) error {
	if o.existing[sinkID].msgID == "" && !o.s.leased(leaseKey{sinkID, o.is.ID, o.first}) {
		_, err := o.tx.ExecContext(o.ctx, `DELETE FROM sink_messages WHERE sink_id = ? AND issue_id = ? AND first_seen_at = ?`,
			sinkID, o.is.ID, o.first)
		return err
	}
	return o.setPending(sinkID, ActionResolve, withdrawn)
}

// route applies the routing rules of an open occurrence (sink.Route.Keeps):
// an admitted sink that keeps the occurrence (it holds it, or the severity
// reaches its threshold) gets a pending "open" (notify iff critical) when it
// has no row, else its row is passed to keep (nil: left as it is); every
// other sink whose row holds the occurrence is retired as a withdrawal. A row already
// pending "resolve" of a sink that does not keep the occurrence is left as
// it is.
func (o *occurrenceRows) route(routed []RoutedSink, keep func(sinkID string, st sinkRowState) error) (inserted, retired int, err error) {
	critical := o.is.Severity == protocol.SeverityCritical
	kept := map[string]bool{}
	for _, r := range routed {
		st, ok := o.existing[r.ID]
		if !r.Route.Keeps(o.is, ok && st.holds()) {
			continue
		}
		kept[r.ID] = true
		switch {
		case !ok:
			err = o.insert(r.ID, critical)
			inserted++
		case keep != nil:
			err = keep(r.ID, st)
		}
		if err != nil {
			return inserted, retired, err
		}
	}
	for id, st := range o.existing {
		if !kept[id] && st.holds() {
			if err := o.retire(id, true); err != nil {
				return inserted, retired, err
			}
			retired++
		}
	}
	return inserted, retired, nil
}

func (s *Store) coalesce(ctx context.Context, tx *sql.Tx, ev reconciler.Event) error {
	o, err := s.loadOccurrenceRows(ctx, tx, ev.Issue)
	if err != nil {
		return err
	}
	switch ev.Kind {
	case reconciler.EventOpen:
		for _, r := range s.routedSinks(ev.Issue) {
			if !r.Route.Receives(ev.Issue) {
				continue
			}
			if _, dup := o.existing[r.ID]; dup {
				return fmt.Errorf("sink %s already has a row for a new occurrence", r.ID)
			}
			if err := o.insert(r.ID, ev.Notify); err != nil {
				return err
			}
		}
	case reconciler.EventUpdate:
		critical := ev.Issue.Severity == protocol.SeverityCritical
		_, _, err := o.route(s.routedSinks(ev.Issue), func(id string, st sinkRowState) error {
			// A pending Open with a message (one a failed Open may have left)
			// was never delivered: it stays an Open, which removes it first.
			if st.msgID != "" && st.pending != ActionOpen {
				return o.setPending(id, ActionUpdate, ev.Notify || (st.pending == ActionUpdate && st.notify))
			}
			// A pending loud Open stays loud, like a pending update's notify.
			return o.setPending(id, ActionOpen, critical || (st.pending == ActionOpen && st.notify))
		})
		return err
	case reconciler.EventResolve:
		for id, st := range o.existing {
			if st.pending == ActionResolve {
				continue // a pending withdrawal stays one (the cloud sends nothing more)
			}
			if err := o.retire(id, false); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unknown event kind %q", ev.Kind)
	}
	return nil
}

// RerouteResult counts what Reroute changed.
type RerouteResult struct {
	// Opened counts sinks newly routed to an open occurrence (pending open).
	Opened int
	// Retired counts sinks that no longer keep an occurrence (pending
	// resolve, or the row deleted when nothing was posted).
	Retired int
}

// Reroute re-applies the store's routes (Options.Routes, the current config)
// to every open occurrence of the project, in one transaction, for when the
// routes or thresholds changed while the relay was down. It takes no
// resolver of its own so that it can never disagree with the routing Commit
// uses. It uses the routing rules of an Update event (route): a sink that
// newly receives the issue gets a pending "open" (notify iff the issue is
// critical); a sink that holds it but no longer admits it gets a pending
// "resolve" if it has a message, else its row is deleted; a sink that holds
// it keeps it even if its threshold rose above the issue's severity
// (sticky, like the cloud's reroute); a row still pending "resolve" from an
// earlier unrouting whose sink receives the issue again gets a silent
// "update" instead (or "open" without a message), so its message stays
// live; other rows of kept sinks are left as they are. Call it at startup
// after RetainSinks and before deliveries start. nil routes mean no sinks,
// so every row is retired.
func (s *Store) Reroute(ctx context.Context) (RerouteResult, error) {
	var res RerouteResult
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		open, err := queryIssues(ctx, tx, `SELECT `+issueCols+` FROM issues WHERE project_id = ? AND status = 'open' ORDER BY id`,
			string(s.project))
		if err != nil {
			return err
		}
		for _, is := range open {
			o, err := s.loadOccurrenceRows(ctx, tx, is)
			if err != nil {
				return err
			}
			ins, ret, err := o.route(s.routedSinks(is), func(id string, st sinkRowState) error {
				if st.pending != ActionResolve {
					return nil
				}
				if st.msgID == "" { // a retire during an in-flight open leaves these, also across a restart
					return o.setPending(id, ActionOpen, is.Severity == protocol.SeverityCritical)
				}
				return o.setPending(id, ActionUpdate, false)
			})
			if err != nil {
				return fmt.Errorf("%s: %w", is.ID, err)
			}
			res.Opened += ins
			res.Retired += ret
		}
		return nil
	})
	if err != nil {
		return RerouteResult{}, fmt.Errorf("store: reroute: %w", err)
	}
	return res, nil
}

// ListIssues returns the project's issues in api.CompareIssues order: every
// open issue, then (unless q.Status is open) up to q.ResolvedLimit resolved
// occurrences with resolved_at >= resolvedSince, newest first. With
// q.Status resolved, open issues are left out.
func (s *Store) ListIssues(ctx context.Context, q api.IssueQuery, resolvedSince time.Time) ([]protocol.Issue, error) {
	out := []protocol.Issue{}
	if q.Status != protocol.StatusResolved {
		open, err := queryIssues(ctx, s.db, `SELECT `+issueCols+` FROM issues WHERE project_id = ? AND status = 'open'`,
			string(s.project))
		if err != nil {
			return nil, fmt.Errorf("store: list open issues: %w", err)
		}
		api.SortIssues(open)
		out = append(out, open...)
	}
	if q.Status != protocol.StatusOpen && q.ResolvedLimit > 0 {
		resolved, err := queryIssues(ctx, s.db, `SELECT `+issueCols+` FROM issues
			WHERE project_id = ? AND status = 'resolved' AND resolved_at >= ?
			ORDER BY resolved_at DESC, id ASC, first_seen_at DESC LIMIT ?`,
			string(s.project), fmtTime(resolvedSince), q.ResolvedLimit)
		if err != nil {
			return nil, fmt.Errorf("store: list resolved issues: %w", err)
		}
		out = append(out, resolved...)
	}
	return out, nil
}

// Homepage summarizes the project's open issues at now (api.BuildHomepage).
func (s *Store) Homepage(ctx context.Context, limit int, now time.Time) (api.Homepage, error) {
	open, err := s.ListIssues(ctx, api.IssueQuery{Status: protocol.StatusOpen}, time.Time{})
	if err != nil {
		return api.Homepage{}, err
	}
	return api.BuildHomepage(open, limit, now), nil
}
