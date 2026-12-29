// Shared readiness handler of the cloud and the relay (ADR 0010, "GET /readyz").

package api

import (
	"context"
	"net/http"
	"sync"
	"time"
)

// The statuses GET /readyz answers (ADR 0010): the cloud and the relay
// share them, and the host updater reads only the status.
const (
	// ReadyOK: an active cloud instance (migrated, workers started), or a
	// relay whose store is open and migrated, and whose database answers.
	// 200.
	ReadyOK = "ok"
	// ReadyStandby: a standby instance (cmd/cloud standby mode) whose
	// database answers and is a read-only replica. 200: the process is
	// healthy for its role.
	ReadyStandby = "standby"
	// ReadyUnavailable: the check failed or timed out. 503.
	ReadyUnavailable = "unavailable"
)

// ReadyCacheTTL is how long one readiness check answers every request:
// /readyz is public behind Caddy, so a flood of requests costs at most one
// database round trip per ReadyCacheTTL.
const ReadyCacheTTL = 2 * time.Second

// readyCheckTimeout bounds one readiness check.
const readyCheckTimeout = 2 * time.Second

// readyBody is the whole response; nothing else (no version, no error
// detail) is revealed.
type readyBody struct {
	Status string `json:"status"`
}

// Readiness serves GET /readyz: 200 {"status":<status>} while check
// succeeds, 503 {"status":"unavailable"} otherwise. Every result, success
// or failure, is reused for ReadyCacheTTL, and concurrent requests wait for
// the one check in flight instead of starting their own. It needs no auth
// and reads no cookie or token. GET and HEAD only; other methods get 405.
type Readiness struct {
	status string
	check  func(context.Context) error
	now    func() time.Time

	mu      sync.Mutex
	checked time.Time // zero: never checked
	ok      bool
}

// NewReadiness returns the /readyz handler that answers status (ReadyOK
// or ReadyStandby) while check returns nil. now is the clock of the cache;
// nil means time.Now.
func NewReadiness(status string, check func(context.Context) error, now func() time.Time) *Readiness {
	if now == nil {
		now = time.Now
	}
	return &Readiness{status: status, check: check, now: now}
}

// ServeHTTP implements http.Handler.
func (rd *Readiness) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		WriteError(w, CodeMethodNotAllowed, "method not allowed; use GET, HEAD", "")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if rd.ready(r.Context()) {
		WriteJSON(w, http.StatusOK, readyBody{Status: rd.status})
		return
	}
	WriteJSON(w, http.StatusServiceUnavailable, readyBody{Status: ReadyUnavailable})
}

// ready returns the cached result, or runs the check when the cache is
// older than ReadyCacheTTL. The check does not end with the request: a
// client that hangs up must not turn a slow check into a cached failure.
func (rd *Readiness) ready(ctx context.Context) bool {
	rd.mu.Lock()
	defer rd.mu.Unlock()
	now := rd.now()
	if !rd.checked.IsZero() && now.Sub(rd.checked) >= 0 && now.Sub(rd.checked) < ReadyCacheTTL {
		return rd.ok
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), readyCheckTimeout)
	defer cancel()
	rd.ok = rd.check(cctx) == nil
	rd.checked = rd.now()
	return rd.ok
}
