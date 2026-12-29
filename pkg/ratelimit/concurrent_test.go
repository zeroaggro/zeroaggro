package ratelimit_test

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/ratelimit"
)

// gateAttempt is one login attempt's limiter step. It calls
// credentialCheck (which blocks) only if the limiter admitted it, and
// reports whether it did; a refused attempt reports its wait.
type gateAttempt func(i int, credentialCheck func()) (admitted bool, wait time.Duration)

// runGate starts n attempts at once. Every admitted attempt holds its
// reservation inside credentialCheck until all n have either been admitted
// or refused, so a limiter that checks first and records only after the
// credential check admits all of them. It returns how many were admitted.
func runGate(t *testing.T, n int, try gateAttempt) int {
	t.Helper()
	entered := make(chan struct{}, n)
	refused := make(chan time.Duration, n)
	done := make(chan struct{}, n)
	gate := make(chan struct{})
	start := make(chan struct{})
	for i := range n {
		go func() {
			defer func() { done <- struct{}{} }()
			<-start
			admitted, wait := try(i, func() {
				entered <- struct{}{}
				<-gate
			})
			if !admitted {
				refused <- wait
			}
		}()
	}
	close(start)

	guard := time.After(10 * time.Second)
	admitted := 0
	for waiting, out := 0, 0; waiting+out < n; {
		select {
		case <-entered:
			waiting++
			admitted++
		case w := <-refused:
			if w <= 0 {
				close(gate)
				t.Fatalf("a refused attempt got wait %v", w)
			}
			out++
		case <-guard:
			close(gate)
			t.Fatalf("stuck: %d in the credential check, %d refused", waiting, out)
		}
	}
	close(gate)
	for range n {
		select {
		case <-done:
		case <-guard:
			t.Fatal("stuck after the gate opened")
		}
	}
	return admitted
}

// reserveAndKeep is the real use: Reserve, then the credential check; the
// credential is wrong, so the reservation is kept.
func reserveAndKeep(l *ratelimit.Limiter, keys func(i int) []ratelimit.Key) gateAttempt {
	return func(i int, credentialCheck func()) (bool, time.Duration) {
		if _, wait := l.Reserve(keys(i)...); wait > 0 {
			return false, wait
		}
		credentialCheck()
		return true, 0
	}
}

// TestConcurrentAttemptsCannotBypassTheLimit is the regression for the P1
// bypass fixed in cloud PR #29 and relay PR #26: N parallel wrong attempts
// for one key, and at most Max reach the credential check. Run it with
// -race -count=20. Against a split limiter (Check, then record after the
// credential check) every one of the N attempts gets through.
func TestConcurrentAttemptsCannotBypassTheLimit(t *testing.T) {
	const n = 50
	for name, keys := range map[string]func(i int) []ratelimit.Key{
		"one client": func(int) []ratelimit.Key { return []ratelimit.Key{client("198.51.100.7:1")} },
		"one client, many emails": func(i int) []ratelimit.Key {
			return []ratelimit.Key{client("198.51.100.8:1"), email(fmt.Sprintf("u%d@example.com", i))}
		},
		"one email, many clients": func(i int) []ratelimit.Key {
			return []ratelimit.Key{client(fmt.Sprintf("203.0.113.%d:1", i+1)), email("bob@example.com")}
		},
		"one /64, many hosts": func(i int) []ratelimit.Key {
			return []ratelimit.Key{client(fmt.Sprintf("[2001:db8:1:2::%x]:1", i+1))}
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := ratelimit.New(ratelimit.Config{Now: newClock().Now})
			if got := runGate(t, n, reserveAndKeep(l, keys)); got != ratelimit.DefaultMax {
				t.Fatalf("%d of %d attempts reached the credential check, want exactly %d", got, n, ratelimit.DefaultMax)
			}
		})
	}
}

// Releasing (success or server error) frees exactly the released slots,
// even while other attempts race for them.
func TestConcurrentReleaseFreesOnlyItsSlot(t *testing.T) {
	const n = 50
	l := ratelimit.New(ratelimit.Config{Now: newClock().Now})
	k := client("198.51.100.9:1")
	var released atomic.Int32
	got := runGate(t, n, func(i int, credentialCheck func()) (bool, time.Duration) {
		res, wait := l.Reserve(k)
		if wait > 0 {
			return false, wait
		}
		credentialCheck()
		if released.Add(1) <= 2 {
			res.Release() // two server errors
		}
		return true, 0
	})
	if got != ratelimit.DefaultMax {
		t.Fatalf("%d admitted, want %d", got, ratelimit.DefaultMax)
	}
	fill(t, l, 2, k)
	if _, wait := l.Reserve(k); wait == 0 {
		t.Fatal("more room than the two released slots")
	}
}
