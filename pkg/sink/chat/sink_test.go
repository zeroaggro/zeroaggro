package chat

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/reconciler"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

// call is one Platform call the fake received.
type call struct {
	Method string // "post", "edit", "delete"
	ID     sink.MessageID
	State  State
	Loud   bool
	// CtxErr is ctx.Err() when the call ran.
	CtxErr error
}

// fakePlatform is a scripted Platform. Unscripted calls succeed; Post
// returns "m100", "m101", ... Valid IDs are "m" + a decimal number.
type fakePlatform struct {
	mu     sync.Mutex
	calls  []call
	script map[string][]error
	next   int
}

func newFake() *fakePlatform { return &fakePlatform{script: map[string][]error{}, next: 100} }

// fail queues errors for the next calls of method (nil = success).
func (f *fakePlatform) fail(method string, errs ...error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.script[method] = append(f.script[method], errs...)
}

func (f *fakePlatform) record(ctx context.Context, c call) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c.CtxErr = ctx.Err()
	f.calls = append(f.calls, c)
	if q := f.script[c.Method]; len(q) > 0 {
		f.script[c.Method] = q[1:]
		return q[0]
	}
	return nil
}

func (f *fakePlatform) Post(ctx context.Context, m Message, loud bool) (sink.MessageID, error) {
	if err := f.record(ctx, call{Method: "post", State: m.State, Loud: loud}); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	id := sink.MessageID("m" + strconv.Itoa(f.next))
	f.next++
	return id, nil
}

func (f *fakePlatform) Edit(ctx context.Context, id sink.MessageID, m Message) error {
	return f.record(ctx, call{Method: "edit", ID: id, State: m.State})
}

func (f *fakePlatform) Delete(ctx context.Context, id sink.MessageID) error {
	return f.record(ctx, call{Method: "delete", ID: id})
}

func (f *fakePlatform) ParseID(id sink.MessageID) error {
	n, ok := strings.CutPrefix(string(id), "m")
	if v, err := strconv.Atoi(n); !ok || err != nil || v <= 0 {
		return fmt.Errorf("fake: %w", sink.ErrInvalidMessageID)
	}
	return nil
}

func (f *fakePlatform) got() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]call, len(f.calls))
	for i, c := range f.calls {
		c.CtxErr = nil
		out[i] = c
	}
	return out
}

// platformError classifies itself like a platform's API error.
type platformError struct {
	name       string
	perm, gone bool
	sentinel   error
}

func (e *platformError) Error() string       { return "fake: " + e.name }
func (e *platformError) Unwrap() error       { return e.sentinel }
func (e *platformError) IsPermanent() bool   { return e.perm }
func (e *platformError) IsUnavailable() bool { return !e.perm }
func (e *platformError) IsTargetGone() bool  { return e.gone }

var (
	errGone       = &platformError{name: "unknown message", perm: true, sentinel: ErrMessageGone}
	errRefused    = &platformError{name: "refused", perm: true, sentinel: ErrRefused}
	errRejected   = &platformError{name: "bad request", perm: true}
	errTargetGone = &platformError{name: "revoked token", perm: true, gone: true}
	errTemporary  = &platformError{name: "server error"}
)

func testIssue() protocol.Issue {
	return protocol.Issue{
		ID: "p:s:k", ProjectID: "p", SourceID: "s", StableKey: "k",
		Severity: protocol.SeverityWarn, Title: "Disk full", Detail: "93%",
		URL: "https://example.com/x", RouteTags: []string{"ops"}, Status: protocol.StatusOpen,
		FirstSeenAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
	}
}

func resolved(is protocol.Issue) protocol.Issue {
	is.Status = protocol.StatusResolved
	return is
}

func newSink(t *testing.T) (*Sink, *fakePlatform) {
	t.Helper()
	f := newFake()
	s, err := New(f)
	if err != nil {
		t.Fatal(err)
	}
	return s, f
}

func wantCalls(t *testing.T, f *fakePlatform, want ...call) {
	t.Helper()
	if got := f.got(); len(got)+len(want) > 0 && !reflect.DeepEqual(got, want) {
		t.Fatalf("calls:\n got  %+v\n want %+v", got, want)
	}
}

func TestNewRequiresPlatform(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("New(nil) succeeded")
	}
}

func TestOpen(t *testing.T) {
	for _, notify := range []bool{false, true} {
		s, f := newSink(t)
		id, err := s.Open(context.Background(), testIssue(), notify)
		if err != nil || id != "m100" {
			t.Fatalf("Open = %q, %v", id, err)
		}
		wantCalls(t, f, call{Method: "post", State: StateOpen, Loud: notify})
	}
	s, f := newSink(t)
	f.fail("post", errTemporary)
	if id, err := s.Open(context.Background(), testIssue(), true); !errors.Is(err, errTemporary) || id != "" {
		t.Fatalf("Open with failing post = %q, %v", id, err)
	}
}

func TestSendTestPostsLoudTestCard(t *testing.T) {
	s, f := newSink(t)
	if err := s.SendTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	wantCalls(t, f, call{Method: "post", State: StateTest, Loud: true})
	f.fail("post", errTargetGone)
	if err := s.SendTest(context.Background()); !errors.Is(err, errTargetGone) {
		t.Fatalf("SendTest = %v", err)
	}
}

func TestUpdateWithoutNotify(t *testing.T) {
	cases := []struct {
		name    string
		script  map[string][]error
		wantID  sink.MessageID
		wantErr error
		calls   []call
	}{
		{
			name:   "edited in place",
			wantID: "m7",
			calls:  []call{{Method: "edit", ID: "m7", State: StateOpen}},
		},
		{
			name:   "gone: silent re-post",
			script: map[string][]error{"edit": {errGone}},
			wantID: "m100",
			calls:  []call{{Method: "edit", ID: "m7", State: StateOpen}, {Method: "post", State: StateOpen}},
		},
		{
			name:    "gone and the re-post fails",
			script:  map[string][]error{"edit": {errGone}, "post": {errTemporary}},
			wantErr: errTemporary,
			calls:   []call{{Method: "edit", ID: "m7", State: StateOpen}, {Method: "post", State: StateOpen}},
		},
		{
			name:   "refused: silent replace",
			script: map[string][]error{"edit": {errRefused}},
			wantID: "m100",
			calls: []call{
				{Method: "edit", ID: "m7", State: StateOpen},
				{Method: "post", State: StateOpen},
				{Method: "delete", ID: "m7"},
			},
		},
		{
			name:   "other permanent refusal: silent replace",
			script: map[string][]error{"edit": {errRejected}},
			wantID: "m100",
			calls: []call{
				{Method: "edit", ID: "m7", State: StateOpen},
				{Method: "post", State: StateOpen},
				{Method: "delete", ID: "m7"},
			},
		},
		{
			name:    "target gone: returned, no replacement",
			script:  map[string][]error{"edit": {errTargetGone}},
			wantErr: errTargetGone,
			calls:   []call{{Method: "edit", ID: "m7", State: StateOpen}},
		},
		{
			name:    "temporary: returned",
			script:  map[string][]error{"edit": {errTemporary}},
			wantErr: errTemporary,
			calls:   []call{{Method: "edit", ID: "m7", State: StateOpen}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, f := newSink(t)
			for m, errs := range tc.script {
				f.fail(m, errs...)
			}
			id, err := s.Update(context.Background(), "m7", testIssue(), false)
			if !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && err != nil) || id != tc.wantID {
				t.Fatalf("Update = %q, %v; want %q, %v", id, err, tc.wantID, tc.wantErr)
			}
			wantCalls(t, f, tc.calls...)
		})
	}
}

func TestUpdateNotifyReplacesLoud(t *testing.T) {
	s, f := newSink(t)
	id, err := s.Update(context.Background(), "m7", testIssue(), true)
	if err != nil || id != "m100" {
		t.Fatalf("Update = %q, %v", id, err)
	}
	wantCalls(t, f, call{Method: "post", State: StateOpen, Loud: true}, call{Method: "delete", ID: "m7"})
}

func TestReplace(t *testing.T) {
	post := call{Method: "post", State: StateOpen, Loud: true}
	delOld := call{Method: "delete", ID: "m7"}
	delNew := call{Method: "delete", ID: "m100"}
	editOld := call{Method: "edit", ID: "m7", State: StateSuperseded}
	cases := []struct {
		name    string
		deletes []error
		edits   []error
		wantID  sink.MessageID
		wantErr error
		calls   []call
	}{
		{name: "old already gone", deletes: []error{errGone}, wantID: "m100", calls: []call{post, delOld}},
		{
			name: "old delete refused: superseded edit", deletes: []error{errRefused},
			wantID: "m100", calls: []call{post, delOld, editOld},
		},
		{
			name: "old delete and edit refused: give up on old", deletes: []error{errRejected}, edits: []error{errRefused},
			wantID: "m100", calls: []call{post, delOld, editOld},
		},
		{
			name: "old delete refused, old gone on edit", deletes: []error{errRefused}, edits: []error{errGone},
			wantID: "m100", calls: []call{post, delOld, editOld},
		},
		{
			name: "old delete refused, edit fails temporarily: rollback", deletes: []error{errRefused, nil}, edits: []error{errTemporary},
			wantErr: errTemporary, calls: []call{post, delOld, editOld, delNew},
		},
		{
			name: "target gone on old delete: keep new", deletes: []error{errTargetGone},
			wantID: "m100", calls: []call{post, delOld},
		},
		{
			name: "temporary: rollback", deletes: []error{errTemporary, nil},
			wantErr: errTemporary, calls: []call{post, delOld, delNew},
		},
		{
			name: "temporary, new already gone on rollback", deletes: []error{errTemporary, errGone},
			wantErr: errTemporary, calls: []call{post, delOld, delNew},
		},
		{
			name: "temporary, rollback fails: track new", deletes: []error{errTemporary, errTemporary},
			wantID: "m100", calls: []call{post, delOld, delNew},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, f := newSink(t)
			f.fail("delete", tc.deletes...)
			f.fail("edit", tc.edits...)
			id, err := s.Update(context.Background(), "m7", testIssue(), true)
			if !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && err != nil) || id != tc.wantID {
				t.Fatalf("Update = %q, %v; want %q, %v", id, err, tc.wantID, tc.wantErr)
			}
			wantCalls(t, f, tc.calls...)
		})
	}
}

func TestReplacePostFailureLeavesOld(t *testing.T) {
	s, f := newSink(t)
	f.fail("post", errTemporary)
	if id, err := s.Update(context.Background(), "m7", testIssue(), true); !errors.Is(err, errTemporary) || id != "" {
		t.Fatalf("Update = %q, %v", id, err)
	}
	wantCalls(t, f, call{Method: "post", State: StateOpen, Loud: true})
}

// cancelOnDelete cancels the caller's context when the old message's delete
// runs, and fails it like a cancelled request would.
type cancelOnDelete struct {
	*fakePlatform
	cancel context.CancelFunc
	ctxErr []error
}

func (c *cancelOnDelete) Delete(ctx context.Context, id sink.MessageID) error {
	c.ctxErr = append(c.ctxErr, ctx.Err())
	if id == "m7" {
		c.cancel()
		return fmt.Errorf("delete: %w", context.Canceled)
	}
	return c.fakePlatform.Delete(ctx, id)
}

func TestRollbackIgnoresCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &cancelOnDelete{fakePlatform: newFake(), cancel: cancel}
	s, err := New(p)
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.Update(ctx, "m7", testIssue(), true)
	if !errors.Is(err, context.Canceled) || id != "" {
		t.Fatalf("Update = %q, %v; want rollback and the cancellation", id, err)
	}
	if len(p.ctxErr) != 2 || p.ctxErr[1] != nil {
		t.Fatalf("delete ctx errors = %v; the rollback must run with a live context", p.ctxErr)
	}
	wantCalls(t, p.fakePlatform, call{Method: "post", State: StateOpen, Loud: true}, call{Method: "delete", ID: "m100"})
}

func TestRefreshMakesNoCall(t *testing.T) {
	s, f := newSink(t)
	id, err := s.Refresh(context.Background(), "m7", time.Now().Add(-1000*time.Hour), testIssue())
	if err != nil || id != "m7" {
		t.Fatalf("Refresh = %q, %v", id, err)
	}
	wantCalls(t, f)
}

func TestResolve(t *testing.T) {
	del := call{Method: "delete", ID: "m7"}
	edit := call{Method: "edit", ID: "m7", State: StateResolved}
	cases := []struct {
		name    string
		deletes []error
		edits   []error
		wantErr error
		calls   []call
	}{
		{name: "deleted", calls: []call{del}},
		{name: "already gone", deletes: []error{errGone}, calls: []call{del}},
		{name: "refused: resolved edit", deletes: []error{errRefused}, calls: []call{del, edit}},
		{name: "other permanent: resolved edit", deletes: []error{errRejected}, calls: []call{del, edit}},
		{name: "refused, gone on edit", deletes: []error{errRefused}, edits: []error{errGone}, calls: []call{del, edit}},
		{name: "refused, edit refused", deletes: []error{errRefused}, edits: []error{errRefused}, wantErr: errRefused, calls: []call{del, edit}},
		{name: "refused, edit temporary", deletes: []error{errRefused}, edits: []error{errTemporary}, wantErr: errTemporary, calls: []call{del, edit}},
		{name: "temporary", deletes: []error{errTemporary}, wantErr: errTemporary, calls: []call{del}},
		{name: "target gone", deletes: []error{errTargetGone}, wantErr: errTargetGone, calls: []call{del}},
	}
	for _, tc := range cases {
		for _, withdraw := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/withdraw=%t", tc.name, withdraw), func(t *testing.T) {
				s, f := newSink(t)
				f.fail("delete", tc.deletes...)
				f.fail("edit", tc.edits...)
				is := resolved(testIssue())
				if withdraw {
					is = testIssue()
				}
				err := s.Resolve(context.Background(), "m7", is)
				if !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && err != nil) {
					t.Fatalf("Resolve = %v; want %v", err, tc.wantErr)
				}
				wantCalls(t, f, tc.calls...)
			})
		}
	}
}

func TestInvalidMessageID(t *testing.T) {
	s, f := newSink(t)
	ctx := context.Background()
	if _, err := s.Update(ctx, "bogus", testIssue(), false); !errors.Is(err, sink.ErrInvalidMessageID) {
		t.Fatalf("Update = %v", err)
	}
	if _, err := s.Refresh(ctx, "bogus", time.Time{}, testIssue()); !errors.Is(err, sink.ErrInvalidMessageID) {
		t.Fatalf("Refresh = %v", err)
	}
	if err := s.Resolve(ctx, "bogus", testIssue()); !errors.Is(err, sink.ErrInvalidMessageID) {
		t.Fatalf("Resolve = %v", err)
	}
	wantCalls(t, f)

	// The package-level helpers treat it as "no message".
	id, err := sink.Deliver(ctx, s, reconciler.Event{Kind: reconciler.EventUpdate, Issue: testIssue()}, "bogus")
	if err != nil || id != "m100" {
		t.Fatalf("Deliver update = %q, %v", id, err)
	}
	id, err = sink.Refresh(ctx, s, "bogus", time.Time{}, testIssue())
	if err != nil || id != "m101" {
		t.Fatalf("sink.Refresh = %q, %v", id, err)
	}
	if id, err := sink.Deliver(ctx, s, reconciler.Event{Kind: reconciler.EventResolve, Issue: resolved(testIssue())}, "bogus"); err != nil || id != "" {
		t.Fatalf("Deliver resolve = %q, %v", id, err)
	}
	wantCalls(t, f, call{Method: "post", State: StateOpen}, call{Method: "post", State: StateOpen})
}

func TestFromIssue(t *testing.T) {
	is := testIssue()
	m := FromIssue(is, StateOpen)
	if m.Title != is.Title || m.Detail != is.Detail || m.SourceID != is.SourceID || m.Link != is.URL ||
		!m.FirstSeenAt.Equal(is.FirstSeenAt) || !reflect.DeepEqual(m.RouteTags, is.RouteTags) || m.Severity != is.Severity {
		t.Fatalf("FromIssue = %+v", m)
	}
	m.RouteTags[0] = "changed"
	if is.RouteTags[0] != "ops" {
		t.Fatal("FromIssue shares the route tag slice")
	}
	for _, u := range []string{"javascript:alert(1)", "/relative", "ftp://x/y", "http://"} {
		is.URL = u
		if got := FromIssue(is, StateOpen).Link; got != "" {
			t.Errorf("Link for %q = %q, want none", u, got)
		}
	}
}

func TestLabel(t *testing.T) {
	cases := []struct {
		m    Message
		want string
	}{
		{Message{State: StateOpen, Severity: protocol.SeverityCritical}, "🔴 CRITICAL"},
		{Message{State: StateOpen, Severity: protocol.SeverityWarn}, "🟡 WARN"},
		{Message{State: StateOpen, Severity: protocol.SeverityInfo}, "🔵 INFO"},
		{Message{State: StateOpen, Severity: "odd"}, "⚪ ODD"},
		{Message{State: StateResolved, Severity: protocol.SeverityCritical}, "✅ RESOLVED"},
		{Message{State: StateSuperseded}, "↻ Moved to a newer message"},
		{TestMessage(), "🧪 TEST"},
	}
	for _, tc := range cases {
		if got := tc.m.Label(); got != tc.want {
			t.Errorf("Label(%+v) = %q, want %q", tc.m, got, tc.want)
		}
	}
	if !StateResolved.Short() || !StateSuperseded.Short() || StateOpen.Short() || StateTest.Short() {
		t.Error("Short misclassifies a state")
	}
}
