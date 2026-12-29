package reconciler

import (
	"context"
	"fmt"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Store persists the standing set of each scope. The relay (SQLite) and the
// cloud (PostgreSQL) each provide an adapter.
//
// Callers MUST serialize Process calls per scope (a per-scope mutex in the
// relay, a row or advisory lock in the cloud); Store implementations need not
// detect concurrent rounds on the same scope.
type Store interface {
	// Standing returns the open issues of scope, and only those.
	Standing(ctx context.Context, scope Scope) ([]protocol.Issue, error)
	// Commit atomically persists a round's result. Either all of it is
	// persisted or none.
	//
	// Rows are occurrences keyed by (Issue.ID, FirstSeenAt), because an ID
	// that resolves and reappears keeps its ID (see protocol.Issue).
	// Timestamps are microsecond-precise and must be stored losslessly:
	//   - every issue in res.Standing is upserted by (ID, FirstSeenAt); an
	//     Open event's issue is a new occurrence and is inserted;
	//   - every Resolve event's issue updates its occurrence (same ID and
	//     FirstSeenAt) to resolved, with its ResolvedAt;
	//   - resolved occurrences are history and are never modified or
	//     overwritten by a later occurrence of the same ID.
	Commit(ctx context.Context, scope Scope, res Result) error
}

// Process runs one reconcile round for scope: it loads the standing set,
// reconciles it with the observed snapshot and commits the result.
//
// Sink delivery is the caller's job and happens AFTER Process returns
// successfully; the caller provides at-least-once delivery (e.g. an outbox).
// On error nothing was committed by this call, unless Commit itself failed
// mid-way, which a conforming Store prevents.
func Process(ctx context.Context, store Store, scope Scope, observed []protocol.Observation, now time.Time) (Result, error) {
	standing, err := store.Standing(ctx, scope)
	if err != nil {
		return Result{}, fmt.Errorf("reconciler: load standing: %w", err)
	}
	res, err := Reconcile(scope, standing, observed, now)
	if err != nil {
		return Result{}, err
	}
	if err := store.Commit(ctx, scope, res); err != nil {
		return Result{}, fmt.Errorf("reconciler: commit: %w", err)
	}
	return res, nil
}
