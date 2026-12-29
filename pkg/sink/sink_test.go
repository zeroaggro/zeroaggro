package sink_test

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/reconciler"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
	"github.com/zeroaggro/zeroaggro/pkg/sink/sinktest"
)

func issue() protocol.Issue {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	return protocol.Issue{
		ID: "p:s:k", ProjectID: "p", SourceID: "s", StableKey: "k",
		Severity: protocol.SeverityCritical, Title: "T", RouteTags: []string{},
		Status: protocol.StatusOpen, FirstSeenAt: now, LastSeenAt: now,
	}
}

func TestDeliver(t *testing.T) {
	is := issue()
	tests := []struct {
		name      string
		kind      reconciler.EventKind
		notify    bool
		prev      sink.MessageID
		want      sink.MessageID
		wantCalls []sinktest.Call
	}{
		{"open", reconciler.EventOpen, true, "", "msg-1",
			[]sinktest.Call{{Method: sinktest.MethodOpen, Result: "msg-1", Issue: is, Notify: true}}},
		{"open with a stale message resolves it first", reconciler.EventOpen, true, "stale", "msg-1",
			[]sinktest.Call{
				{Method: sinktest.MethodResolve, MessageID: "stale", Issue: is},
				{Method: sinktest.MethodOpen, Result: "msg-1", Issue: is, Notify: true},
			}},
		{"update keeps id", reconciler.EventUpdate, false, "old", "old",
			[]sinktest.Call{{Method: sinktest.MethodUpdate, MessageID: "old", Result: "old", Issue: is}}},
		{"update with notify gets new id", reconciler.EventUpdate, true, "old", "msg-1",
			[]sinktest.Call{{Method: sinktest.MethodUpdate, MessageID: "old", Result: "msg-1", Issue: is, Notify: true}}},
		// The critical issue's Open delivery failed, so it never alerted: the
		// fallback Open must notify even though the Update itself does not.
		{"update without prev falls back to a notifying open for critical", reconciler.EventUpdate, false, "", "msg-1",
			[]sinktest.Call{{Method: sinktest.MethodOpen, Result: "msg-1", Issue: is, Notify: true}}},
		{"resolve", reconciler.EventResolve, false, "old", "",
			[]sinktest.Call{{Method: sinktest.MethodResolve, MessageID: "old", Issue: is}}},
		{"resolve without prev is a no-op", reconciler.EventResolve, false, "", "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &sinktest.Fake{}
			got, err := sink.Deliver(context.Background(), f, reconciler.Event{Kind: tt.kind, Issue: is, Notify: tt.notify}, tt.prev)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("id = %q, want %q", got, tt.want)
			}
			calls := f.Calls()
			if len(calls) == 0 {
				calls = nil
			}
			if !reflect.DeepEqual(calls, tt.wantCalls) {
				t.Errorf("calls\n got: %+v\nwant: %+v", calls, tt.wantCalls)
			}
		})
	}
}

func TestDeliverFallbackOpenStaysSilentBelowCritical(t *testing.T) {
	warn := issue()
	warn.Severity = protocol.SeverityWarn
	f := &sinktest.Fake{}
	if _, err := sink.Deliver(context.Background(), f, reconciler.Event{Kind: reconciler.EventUpdate, Issue: warn}, ""); err != nil {
		t.Fatal(err)
	}
	want := []sinktest.Call{{Method: sinktest.MethodOpen, Result: "msg-1", Issue: warn}}
	if got := f.Calls(); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls\n got: %+v\nwant: %+v", got, want)
	}
}

func TestFakeRefreshRotatesOldMessages(t *testing.T) {
	cutoff := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	f := &sinktest.Fake{RotateBefore: cutoff}
	ctx := context.Background()
	fresh, err := f.Refresh(ctx, "m-fresh", cutoff, issue())
	if err != nil || fresh != "m-fresh" {
		t.Fatalf("fresh message: id=%q err=%v, want unchanged", fresh, err)
	}
	old, err := f.Refresh(ctx, "m-old", cutoff.Add(-time.Second), issue())
	if err != nil || old != "msg-1" {
		t.Fatalf("old message: id=%q err=%v, want rotated msg-1", old, err)
	}
	boom := errors.New("down")
	f.FailNext(sinktest.MethodRefresh, boom)
	if _, err := f.Refresh(ctx, "m-old", cutoff.Add(-time.Second), issue()); !errors.Is(err, boom) {
		t.Fatalf("injected refresh error = %v", err)
	}
}

func TestDeliverErrors(t *testing.T) {
	boom := errors.New("telegram down")
	for _, tc := range []struct {
		kind   reconciler.EventKind
		method string
	}{
		{reconciler.EventOpen, sinktest.MethodOpen},
		{reconciler.EventUpdate, sinktest.MethodUpdate},
		{reconciler.EventResolve, sinktest.MethodResolve},
	} {
		f := &sinktest.Fake{}
		f.FailNext(tc.method, boom)
		// prev is kept on error for every kind (for Open the caller had none
		// yet, but Deliver still hands back what it was given).
		got, err := sink.Deliver(context.Background(), f, reconciler.Event{Kind: tc.kind, Issue: issue()}, "keep")
		if !errors.Is(err, boom) {
			t.Errorf("%s: err = %v, want injected error", tc.kind, err)
		}
		if got != "keep" {
			t.Errorf("%s: id on error = %q, want prev", tc.kind, got)
		}
		// The injected error is consumed: the retry succeeds.
		if _, err := sink.Deliver(context.Background(), f, reconciler.Event{Kind: tc.kind, Issue: issue()}, "keep"); err != nil {
			t.Errorf("%s: retry failed: %v", tc.kind, err)
		}
	}

	if _, err := sink.Deliver(context.Background(), &sinktest.Fake{}, reconciler.Event{Kind: "bogus"}, ""); err == nil {
		t.Error("unknown kind must fail")
	}
}

func TestFakeIsConcurrencySafe(t *testing.T) {
	f := &sinktest.Fake{}
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = f.Open(context.Background(), issue(), false)
			_ = f.Calls()
		}()
	}
	wg.Wait()
	seen := map[sink.MessageID]bool{}
	for _, c := range f.Calls() {
		if seen[c.Result] {
			t.Fatalf("duplicate id %q", c.Result)
		}
		seen[c.Result] = true
	}
	if len(seen) != 50 {
		t.Fatalf("got %d calls, want 50", len(seen))
	}
}

func TestWithdrawn(t *testing.T) {
	at := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		issue protocol.Issue
		want  bool
	}{
		{"open (route dropped, disabled, below threshold)", protocol.Issue{Status: protocol.StatusOpen}, true},
		{"open with a stray ResolvedAt", protocol.Issue{Status: protocol.StatusOpen, ResolvedAt: &at}, true},
		{"zero status", protocol.Issue{}, true},
		{"real resolve", protocol.Issue{Status: protocol.StatusResolved, ResolvedAt: &at}, false},
		{"resolved without ResolvedAt (neutral cleanup issue)", protocol.Issue{Status: protocol.StatusResolved}, false},
	} {
		if got := sink.Withdrawn(tc.issue); got != tc.want {
			t.Errorf("%s: Withdrawn = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// leavingSink's Open fails and may have left the message left ("" = none).
type leavingSink struct {
	sinktest.Fake
	left sink.MessageID
}

func (s *leavingSink) Open(context.Context, protocol.Issue, bool) (sink.MessageID, error) {
	return s.left, errors.New("timeout")
}

// A failed Open's message is the one to keep; without one it is prev.
func TestDeliverReturnsWhatAFailedOpenLeft(t *testing.T) {
	for _, kind := range []reconciler.EventKind{reconciler.EventOpen, reconciler.EventUpdate} {
		for _, left := range []sink.MessageID{"", "left"} {
			got, err := sink.Deliver(context.Background(), &leavingSink{left: left}, reconciler.Event{Kind: kind, Issue: issue()}, "")
			if err == nil || got != left {
				t.Errorf("%v: %q %v, want %q", kind, got, err, left)
			}
		}
	}
	got, err := sink.Deliver(context.Background(), &leavingSink{}, reconciler.Event{Kind: reconciler.EventOpen, Issue: issue()}, "stale")
	if err == nil || got != "stale" {
		t.Errorf("open over a stale message: %q %v, want it kept", got, err)
	}
}
