// Package sinktest provides an in-memory sink.Sink for tests.
package sinktest

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
)

// Method names recorded in Call.Method and accepted by FailNext.
const (
	MethodOpen    = "Open"
	MethodUpdate  = "Update"
	MethodRefresh = "Refresh"
	MethodResolve = "Resolve"
	// MethodTest is SendTest (sink.Tester).
	MethodTest = "SendTest"
)

// Call is one recorded sink call.
type Call struct {
	// Method is one of the Method* constants.
	Method string
	// MessageID is the ID passed in (Update, Refresh, Resolve); "" for Open.
	MessageID sink.MessageID
	// PostedAt is the posted_at passed to Refresh; zero otherwise.
	PostedAt time.Time
	// Result is the ID returned (Open, Update, Refresh); "" for Resolve or on
	// error.
	Result sink.MessageID
	// Issue is the issue passed in.
	Issue protocol.Issue
	// Notify is the notify flag passed in (always false for Resolve).
	Notify bool
	// Err is the injected error returned, if any.
	Err error
}

// Fake is a concurrency-safe sink.Sink that records every call.
//
// It assigns sequential IDs ("msg-1", "msg-2", ...). Update keeps the ID
// unless notify is true, in which case it returns a new ID (simulating a
// Telegram re-post). Refresh returns a new ID when postedAt is before
// RotateBefore (simulating the 44-hour rotation) and keeps it otherwise. The
// zero value is ready to use.
type Fake struct {
	// RotateBefore makes Refresh rotate messages posted before it. The zero
	// value never rotates. Set it before use.
	RotateBefore time.Time

	mu    sync.Mutex
	next  int
	calls []Call
	fail  map[string][]error
}

var (
	_ sink.Sink   = (*Fake)(nil)
	_ sink.Tester = (*Fake)(nil)
)

// FailNext makes the next call of method return err (queued per method).
func (f *Fake) FailNext(method string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail == nil {
		f.fail = make(map[string][]error)
	}
	f.fail[method] = append(f.fail[method], err)
}

// Calls returns a copy of the recorded calls in order.
func (f *Fake) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Call, len(f.calls))
	copy(out, f.calls)
	return out
}

// Open implements sink.Sink.
func (f *Fake) Open(_ context.Context, issue protocol.Issue, notify bool) (sink.MessageID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := Call{Method: MethodOpen, Issue: issue, Notify: notify}
	if c.Err = f.popErr(MethodOpen); c.Err == nil {
		c.Result = f.newID()
	}
	f.calls = append(f.calls, c)
	return c.Result, c.Err
}

// Update implements sink.Sink.
func (f *Fake) Update(_ context.Context, msg sink.MessageID, issue protocol.Issue, notify bool) (sink.MessageID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := Call{Method: MethodUpdate, MessageID: msg, Issue: issue, Notify: notify}
	if c.Err = f.popErr(MethodUpdate); c.Err == nil {
		c.Result = msg
		if notify {
			c.Result = f.newID()
		}
	}
	f.calls = append(f.calls, c)
	return c.Result, c.Err
}

// Refresh implements sink.Sink.
func (f *Fake) Refresh(_ context.Context, msg sink.MessageID, postedAt time.Time, issue protocol.Issue) (sink.MessageID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := Call{Method: MethodRefresh, MessageID: msg, PostedAt: postedAt, Issue: issue}
	if c.Err = f.popErr(MethodRefresh); c.Err == nil {
		c.Result = msg
		if postedAt.Before(f.RotateBefore) {
			c.Result = f.newID()
		}
	}
	f.calls = append(f.calls, c)
	return c.Result, c.Err
}

// Resolve implements sink.Sink.
func (f *Fake) Resolve(_ context.Context, msg sink.MessageID, issue protocol.Issue) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := Call{Method: MethodResolve, MessageID: msg, Issue: issue}
	c.Err = f.popErr(MethodResolve)
	f.calls = append(f.calls, c)
	return c.Err
}

// SendTest implements sink.Tester; it is recorded with no issue and no
// result.
func (f *Fake) SendTest(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := Call{Method: MethodTest}
	c.Err = f.popErr(MethodTest)
	f.calls = append(f.calls, c)
	return c.Err
}

func (f *Fake) newID() sink.MessageID {
	f.next++
	return sink.MessageID(fmt.Sprintf("msg-%d", f.next))
}

func (f *Fake) popErr(method string) error {
	q := f.fail[method]
	if len(q) == 0 {
		return nil
	}
	f.fail[method] = q[1:]
	return q[0]
}
