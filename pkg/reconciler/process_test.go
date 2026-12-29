package reconciler_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/reconciler"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
	"github.com/zeroaggro/zeroaggro/pkg/sink/sinktest"
)

// occurrence is the memStore row key: an issue ID that resolves and reappears
// keeps its ID, so one row (occurrence) is (id, first_seen_at), like the
// unique key of the relay and cloud issues tables.
type occurrence struct {
	ID    string
	First int64 // FirstSeenAt.UnixNano()
}

func occOf(is protocol.Issue) occurrence {
	return occurrence{is.ID, is.FirstSeenAt.UnixNano()}
}

// memStore is an in-memory reconciler.Store following the Store contract:
// rows are occurrences, resolved rows are history and are never modified, and
// at most one row per ID is open.
type memStore struct {
	mu         sync.Mutex
	rows       map[occurrence]protocol.Issue
	commits    int
	failLoad   error
	failCommit error
}

func newMemStore() *memStore {
	return &memStore{rows: map[occurrence]protocol.Issue{}}
}

func (s *memStore) Standing(_ context.Context, scope reconciler.Scope) ([]protocol.Issue, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failLoad != nil {
		return nil, s.failLoad
	}
	var out []protocol.Issue
	for _, is := range s.rows {
		if is.ProjectID == scope.Project && is.SourceID == scope.Source && is.Status == protocol.StatusOpen {
			out = append(out, is)
		}
	}
	return out, nil
}

func (s *memStore) Commit(_ context.Context, _ reconciler.Scope, res reconciler.Result) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failCommit != nil {
		return s.failCommit
	}
	// Validate the whole round first so a bad round changes nothing.
	for _, is := range res.Standing {
		if old, ok := s.rows[occOf(is)]; ok && old.Status != protocol.StatusOpen {
			return fmt.Errorf("commit would overwrite resolved occurrence %v", occOf(is))
		}
		for k, row := range s.rows {
			if row.ID == is.ID && row.Status == protocol.StatusOpen && k != occOf(is) {
				return fmt.Errorf("commit would open a second occurrence of %s", is.ID)
			}
		}
	}
	for _, ev := range res.Events {
		if ev.Kind != reconciler.EventResolve {
			continue
		}
		if old, ok := s.rows[occOf(ev.Issue)]; !ok || old.Status != protocol.StatusOpen {
			return fmt.Errorf("resolve of unknown or non-open occurrence %v", occOf(ev.Issue))
		}
	}
	s.commits++
	for _, is := range res.Standing {
		s.rows[occOf(is)] = is
	}
	for _, ev := range res.Events {
		if ev.Kind == reconciler.EventResolve {
			s.rows[occOf(ev.Issue)] = ev.Issue
		}
	}
	return nil
}

// history returns every occurrence of id, oldest first.
func (s *memStore) history(id string) []protocol.Issue {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []protocol.Issue
	for _, is := range s.rows {
		if is.ID == id {
			out = append(out, is)
		}
	}
	slices.SortFunc(out, func(a, b protocol.Issue) int { return a.FirstSeenAt.Compare(b.FirstSeenAt) })
	return out
}

// harness runs rounds through Process and delivers events to a fake sink,
// persisting message IDs the way a real caller does.
type harness struct {
	t     *testing.T
	store *memStore
	sink  *sinktest.Fake
	msgs  map[string]sink.MessageID // issue ID -> external_msg_id
}

func newHarness(t *testing.T) *harness {
	return &harness{t: t, store: newMemStore(), sink: &sinktest.Fake{}, msgs: map[string]sink.MessageID{}}
}

func (h *harness) round(scope reconciler.Scope, now time.Time, observed ...protocol.Observation) reconciler.Result {
	h.t.Helper()
	if observed == nil {
		observed = []protocol.Observation{}
	}
	ctx := context.Background()
	res, err := reconciler.Process(ctx, h.store, scope, observed, now)
	if err != nil {
		h.t.Fatalf("Process: %v", err)
	}
	for _, ev := range res.Events {
		id, err := sink.Deliver(ctx, h.sink, ev, h.msgs[ev.Issue.ID])
		if err != nil {
			h.t.Fatalf("Deliver: %v", err)
		}
		if id == "" {
			delete(h.msgs, ev.Issue.ID)
		} else {
			h.msgs[ev.Issue.ID] = id
		}
	}
	return res
}

type evSummary struct {
	Kind   reconciler.EventKind
	ID     string
	Sev    protocol.Severity
	Notify bool
}

func summarize(evs []reconciler.Event) []evSummary {
	var out []evSummary
	for _, ev := range evs {
		out = append(out, evSummary{ev.Kind, ev.Issue.ID, ev.Issue.Severity, ev.Notify})
	}
	return out
}

type callSummary struct {
	Method string
	In     sink.MessageID
	Out    sink.MessageID
	ID     string
	Notify bool
}

func calls(f *sinktest.Fake) []callSummary {
	var out []callSummary
	for _, c := range f.Calls() {
		out = append(out, callSummary{c.Method, c.MessageID, c.Result, c.Issue.ID, c.Notify})
	}
	return out
}

func TestProcessLifecycle(t *testing.T) {
	h := newHarness(t)
	scope := reconciler.Scope{Project: "proj_a", Source: "src_x"}
	const id = "proj_a:src_x:disk:/dev/sda1"
	rounds := []time.Time{t0, t0.Add(time.Minute), t0.Add(2 * time.Minute), t0.Add(3 * time.Minute), t0.Add(4 * time.Minute)}

	// 1. Appear as warn: silent open.
	res := h.round(scope, rounds[0], obs("disk:/dev/sda1", protocol.SeverityWarn, "Disk 85%"))
	assertEvents(t, "appear", res.Events, []evSummary{{reconciler.EventOpen, id, protocol.SeverityWarn, false}})

	// 2. Unchanged: no event, no sink call.
	res = h.round(scope, rounds[1], obs("disk:/dev/sda1", protocol.SeverityWarn, "Disk 85%"))
	assertEvents(t, "unchanged", res.Events, nil)
	if got := res.Standing[0]; !got.FirstSeenAt.Equal(rounds[0]) || !got.LastSeenAt.Equal(rounds[1]) {
		t.Fatalf("unchanged: first/last = %v/%v", got.FirstSeenAt, got.LastSeenAt)
	}

	// 3. Escalate to critical: update with notify -> fake re-posts (new id).
	res = h.round(scope, rounds[2], obs("disk:/dev/sda1", protocol.SeverityCritical, "Disk 95%"))
	assertEvents(t, "escalate", res.Events, []evSummary{{reconciler.EventUpdate, id, protocol.SeverityCritical, true}})
	if res.Events[0].Previous == nil || res.Events[0].Previous.Severity != protocol.SeverityWarn {
		t.Fatalf("escalate: Previous = %+v", res.Events[0].Previous)
	}

	// 4. Disappear: resolve.
	res = h.round(scope, rounds[3])
	assertEvents(t, "disappear", res.Events, []evSummary{{reconciler.EventResolve, id, protocol.SeverityCritical, false}})
	if ra := res.Events[0].Issue.ResolvedAt; ra == nil || !ra.Equal(rounds[3]) {
		t.Fatalf("disappear: resolved_at = %v", ra)
	}
	if hist := h.store.history(id); len(hist) != 1 || hist[0].Status != protocol.StatusResolved {
		t.Fatalf("store history after resolve = %+v", hist)
	}
	if _, ok := h.msgs[id]; ok {
		t.Fatal("message id must be cleared after resolve")
	}

	// 5. Reappear after resolve: fresh open with new first_seen_at, new message.
	res = h.round(scope, rounds[4], obs("disk:/dev/sda1", protocol.SeverityCritical, "Disk 99%"))
	assertEvents(t, "reappear", res.Events, []evSummary{{reconciler.EventOpen, id, protocol.SeverityCritical, true}})
	if got := res.Events[0].Issue.FirstSeenAt; !got.Equal(rounds[4]) {
		t.Fatalf("reappear: first_seen_at = %v, want %v", got, rounds[4])
	}
	// The reopen is a new occurrence; the resolved one stays as history.
	hist := h.store.history(id)
	if len(hist) != 2 {
		t.Fatalf("reappear: store history has %d occurrences, want 2: %+v", len(hist), hist)
	}
	if hist[0].Status != protocol.StatusResolved || !hist[0].FirstSeenAt.Equal(rounds[0]) || hist[0].ResolvedAt == nil || !hist[0].ResolvedAt.Equal(rounds[3]) {
		t.Fatalf("reappear: resolved occurrence was modified: %+v", hist[0])
	}
	if hist[1].Status != protocol.StatusOpen || !hist[1].FirstSeenAt.Equal(rounds[4]) {
		t.Fatalf("reappear: new occurrence = %+v", hist[1])
	}

	wantCalls := []callSummary{
		{sinktest.MethodOpen, "", "msg-1", id, false},
		{sinktest.MethodUpdate, "msg-1", "msg-2", id, true},
		{sinktest.MethodResolve, "msg-2", "", id, false},
		{sinktest.MethodOpen, "", "msg-3", id, true},
	}
	if got := calls(h.sink); !reflect.DeepEqual(got, wantCalls) {
		t.Fatalf("sink calls\n got: %+v\nwant: %+v", got, wantCalls)
	}
	if h.msgs[id] != "msg-3" {
		t.Fatalf("stored message id = %q, want msg-3", h.msgs[id])
	}
	if h.store.commits != len(rounds) {
		t.Fatalf("commits = %d, want %d", h.store.commits, len(rounds))
	}
}

func TestProcessScopesAreIndependent(t *testing.T) {
	h := newHarness(t)
	const key = "ping:gateway"
	scopes := []reconciler.Scope{
		{Project: "proj_a", Source: "src_x"},
		{Project: "proj_b", Source: "src_x"}, // same source ID, other project
		{Project: "proj_a", Source: "src_y"}, // same project, other source
	}
	ids := make([]string, len(scopes))
	for i, sc := range scopes {
		ids[i] = protocol.IssueKey{Project: sc.Project, Source: sc.Source, StableKey: key}.String()
	}
	if ids[0] == ids[1] || ids[0] == ids[2] || ids[1] == ids[2] {
		t.Fatalf("issue IDs collide: %v", ids)
	}

	// Round 1: the same key appears in every scope.
	for i, sc := range scopes {
		res := h.round(sc, t0, obs(key, protocol.SeverityCritical, "Gateway down"))
		assertEvents(t, "open "+ids[i], res.Events, []evSummary{{reconciler.EventOpen, ids[i], protocol.SeverityCritical, true}})
	}
	// Round 2: only project A / source X clears; the others stay untouched.
	res := h.round(scopes[0], t1)
	assertEvents(t, "resolve A/X", res.Events, []evSummary{{reconciler.EventResolve, ids[0], protocol.SeverityCritical, false}})
	for i, sc := range scopes[1:] {
		st, _ := h.store.Standing(context.Background(), sc)
		if len(st) != 1 || st[0].ID != ids[i+1] || !st[0].LastSeenAt.Equal(t0) {
			t.Fatalf("scope %v standing = %+v", sc, st)
		}
	}
	// Round 3: project B de-escalates (silent update); source Y is unchanged.
	res = h.round(scopes[1], t1, obs(key, protocol.SeverityWarn, "Gateway flaky"))
	assertEvents(t, "update B/X", res.Events, []evSummary{{reconciler.EventUpdate, ids[1], protocol.SeverityWarn, false}})
	res = h.round(scopes[2], t1, obs(key, protocol.SeverityCritical, "Gateway down"))
	assertEvents(t, "unchanged A/Y", res.Events, nil)

	wantCalls := []callSummary{
		{sinktest.MethodOpen, "", "msg-1", ids[0], true},
		{sinktest.MethodOpen, "", "msg-2", ids[1], true},
		{sinktest.MethodOpen, "", "msg-3", ids[2], true},
		{sinktest.MethodResolve, "msg-1", "", ids[0], false},
		{sinktest.MethodUpdate, "msg-2", "msg-2", ids[1], false},
	}
	if got := calls(h.sink); !reflect.DeepEqual(got, wantCalls) {
		t.Fatalf("sink calls\n got: %+v\nwant: %+v", got, wantCalls)
	}
}

func TestProcessErrors(t *testing.T) {
	scope := reconciler.Scope{Project: "proj_a", Source: "src_x"}
	boom := errors.New("boom")

	s := newMemStore()
	s.failLoad = boom
	if _, err := reconciler.Process(context.Background(), s, scope, nil, t0); !errors.Is(err, boom) {
		t.Fatalf("load error = %v", err)
	}

	s = newMemStore()
	s.failCommit = boom
	if res, err := reconciler.Process(context.Background(), s, scope, []protocol.Observation{obs("k", protocol.SeverityInfo, "T")}, t0); !errors.Is(err, boom) || res.Events != nil {
		t.Fatalf("commit error = %v, res = %+v", err, res)
	}

	// A reconcile error must not commit.
	s = newMemStore()
	dup := []protocol.Observation{obs("k", protocol.SeverityInfo, "T"), obs("k", protocol.SeverityInfo, "T")}
	if _, err := reconciler.Process(context.Background(), s, scope, dup, t0); err == nil {
		t.Fatal("want duplicate-key error")
	}
	if s.commits != 0 {
		t.Fatalf("commits = %d after reconcile error", s.commits)
	}
}

func assertEvents(t *testing.T, step string, got []reconciler.Event, want []evSummary) {
	t.Helper()
	if g := summarize(got); !slices.Equal(g, want) {
		t.Fatalf("%s: events\n got: %+v\nwant: %+v", step, g, want)
	}
}
