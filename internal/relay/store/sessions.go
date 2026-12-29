package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"
)

// Browser sessions. The store is handed the raw session token and keeps
// only its SHA-256, so a copy of the database cannot be replayed as a
// cookie. A session is valid while now < expires_at and its binding equals
// the caller's current SessionBinding.

// SessionBinding fingerprints the admin credential a session was created
// with (config.SessionBinding). It is not secret-equivalent: it is derived
// from the admin token's digest under a domain tag.
type SessionBinding [32]byte

// errEmptyToken rejects an empty session token, which no session can have.
var errEmptyToken = errors.New("store: empty session token")

func sessionKey(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// CreateSession stores a session for token, bound to b, created at now and
// valid until expiresAt.
func (s *Store) CreateSession(ctx context.Context, token string, b SessionBinding, now, expiresAt time.Time) error {
	if token == "" {
		return errEmptyToken
	}
	if !expiresAt.After(now) {
		return fmt.Errorf("store: session expires at %s, not after %s", fmtTime(expiresAt), fmtTime(now))
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO sessions (token_sha256, admin_fp, created_at, expires_at) VALUES (?, ?, ?, ?)`,
		sessionKey(token), b[:], fmtTime(now), fmtTime(expiresAt)); err != nil {
		return fmt.Errorf("store: create session: %w", err)
	}
	return nil
}

// SessionValid reports whether token names a session bound to b that has
// not expired at now.
func (s *Store) SessionValid(ctx context.Context, token string, b SessionBinding, now time.Time) (bool, error) {
	if token == "" {
		return false, nil
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions WHERE token_sha256 = ? AND admin_fp = ? AND expires_at > ?`,
		sessionKey(token), b[:], fmtTime(now)).Scan(&n); err != nil {
		return false, fmt.Errorf("store: session: %w", err)
	}
	return n > 0, nil
}

// DeleteSession removes token's session; deleting an unknown session is
// not an error.
func (s *Store) DeleteSession(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_sha256 = ?`, sessionKey(token)); err != nil {
		return fmt.Errorf("store: delete session: %w", err)
	}
	return nil
}

// EndUnboundSessions deletes every session not bound to b (created with
// an earlier admin token) and returns how many.
func (s *Store) EndUnboundSessions(ctx context.Context, b SessionBinding) (int64, error) {
	r, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE admin_fp != ?`, b[:])
	if err != nil {
		return 0, fmt.Errorf("store: end unbound sessions: %w", err)
	}
	return r.RowsAffected()
}

// PruneSessions deletes the sessions expired at now and returns how many.
func (s *Store) PruneSessions(ctx context.Context, now time.Time) (int64, error) {
	r, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, fmtTime(now))
	if err != nil {
		return 0, fmt.Errorf("store: prune sessions: %w", err)
	}
	return r.RowsAffected()
}
