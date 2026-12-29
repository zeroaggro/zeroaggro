package httpapi_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/engine/enginetest"
	"github.com/zeroaggro/zeroaggro/internal/relay/httpapi"
	"github.com/zeroaggro/zeroaggro/pkg/api"
)

// TestConcurrentWrongLoginsCannotBypassTheLimit releases many wrong logins
// from one IP at once. Each comparison blocks until every request has
// either reached the comparison or returned, so a limiter that checks
// before and records after the comparison lets all of them through.
func TestConcurrentWrongLoginsCannotBypassTheLimit(t *testing.T) {
	const n = 40
	f := newFixture(t, httpapi.Options{})
	var compared atomic.Int32
	entered := make(chan struct{}, n)
	gate := make(chan struct{})
	handler := httpapi.NewWithLoginCheck(f.h.Engine, f.h.Config, httpapi.Options{Now: f.h.Clock.Now, Logger: enginetest.Discard},
		func(string) bool {
			compared.Add(1)
			entered <- struct{}{}
			<-gate
			return false
		})

	start := make(chan struct{})
	codes := make(chan int, n)
	for range n {
		go func() {
			<-start
			r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"admin_token":"wrong-token-0000000000"}`))
			r.Header.Set("Content-Type", "application/json")
			r.RemoteAddr = "198.51.100.20:4000"
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, r)
			codes <- rec.Code
		}()
	}
	close(start)

	guard := time.After(10 * time.Second)
	var got []int
	for waiting, done := 0, 0; waiting+done < n; {
		select {
		case <-entered:
			waiting++
		case c := <-codes:
			got = append(got, c)
			done++
		case <-guard:
			close(gate)
			t.Fatalf("stuck: %d comparing, %d done", waiting, done)
		}
	}
	close(gate)
	for len(got) < n {
		select {
		case c := <-codes:
			got = append(got, c)
		case <-guard:
			t.Fatalf("stuck after the gate opened: %d of %d done", len(got), n)
		}
	}
	unauthorized, limited := 0, 0
	for _, c := range got {
		switch c {
		case http.StatusUnauthorized:
			unauthorized++
		case http.StatusTooManyRequests:
			limited++
		default:
			t.Fatalf("unexpected status %d", c)
		}
	}
	if c := compared.Load(); c > httpapi.LoginMaxFailures || int(c) != unauthorized {
		t.Fatalf("%d comparisons (%d 401, %d 429); at most %d may reach the token check", c, unauthorized, limited, httpapi.LoginMaxFailures)
	}
	if limited != n-unauthorized {
		t.Fatalf("401 %d + 429 %d != %d", unauthorized, limited, n)
	}
}

func TestServerErrorReleasesTheReservation(t *testing.T) {
	f := newFixture(t, httpapi.Options{})
	const ip = "198.51.100.21:4000"
	try := func(token string) response {
		q := loginReq(token)
		q.remote = ip
		return f.send(t, q)
	}
	for range httpapi.LoginMaxFailures - 1 {
		wantError(t, try("wrong-token-0000000000"), api.CodeUnauthorized, "")
	}
	if err := f.h.Store.Close(); err != nil { // CreateSession now fails: 503
		t.Fatal(err)
	}
	for range 3 {
		wantError(t, try(enginetest.AdminToken), api.CodeUnavailable, "")
	}
	wantError(t, try("wrong-token-0000000000"), api.CodeUnauthorized, "") // still the 5th failure
	wantError(t, try("wrong-token-0000000000"), api.CodeRateLimited, "")
}

func TestMalformedLoginBodyReleasesTheReservation(t *testing.T) {
	f := newFixture(t, httpapi.Options{})
	const ip = "198.51.100.24:4000"
	for range httpapi.LoginMaxFailures - 1 {
		q := loginReq("wrong-token-0000000000")
		q.remote = ip
		wantError(t, f.send(t, q), api.CodeUnauthorized, "")
	}
	for range 3 { // no token was compared, so no attempt is spent
		wantError(t, f.send(t, req{method: http.MethodPost, path: "/api/v1/auth/login", body: `{"token":"x"}`, remote: ip}), api.CodeInvalidRequest, "")
	}
	q := loginReq("wrong-token-0000000000")
	q.remote = ip
	wantError(t, f.send(t, q), api.CodeUnauthorized, "")
	wantError(t, f.send(t, q), api.CodeRateLimited, "")
}
