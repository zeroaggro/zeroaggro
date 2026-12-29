package engine

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"time"
)

// Browser sessions (ADR 0003 "Browser sessions"). The HTTP layer checks the
// admin token and hands out the session as an HttpOnly cookie; the engine
// mints the token and keeps it (hashed) in the store, so sessions survive a
// restart. Each session is bound to config.SessionBinding: after the admin
// token changes, old sessions are invalid, Start deletes them, and so does
// every prune. The prune loop also deletes expired ones.

// SessionTTL is how long a session lasts, the same as the cloud's.
const SessionTTL = 30 * 24 * time.Hour

// sessionTokenBytes is the entropy of a session token.
const sessionTokenBytes = 32

// Session is a newly created browser session.
type Session struct {
	// Token is the cookie value: sessionTokenBytes random bytes, base64url
	// without padding. Never log it.
	Token     string
	ExpiresAt time.Time
}

// CreateSession starts a session that lasts SessionTTL. The caller has
// already authenticated the admin.
func (e *Engine) CreateSession(ctx context.Context) (Session, error) {
	b := make([]byte, sessionTokenBytes)
	if _, err := rand.Read(b); err != nil {
		return Session{}, fmt.Errorf("engine: session token: %w", err)
	}
	now := e.clock()
	s := Session{Token: base64.RawURLEncoding.EncodeToString(b), ExpiresAt: now.Add(SessionTTL)}
	if err := e.st.CreateSession(ctx, s.Token, e.binding, now, s.ExpiresAt); err != nil {
		return Session{}, err
	}
	return s, nil
}

// SessionValid reports whether token is a live session.
func (e *Engine) SessionValid(ctx context.Context, token string) (bool, error) {
	return e.st.SessionValid(ctx, token, e.binding, e.clock())
}

// DeleteSession ends token's session, if there is one.
func (e *Engine) DeleteSession(ctx context.Context, token string) error {
	return e.st.DeleteSession(ctx, token)
}
