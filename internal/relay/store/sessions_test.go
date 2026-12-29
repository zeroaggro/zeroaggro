package store

import (
	"bytes"
	"path/filepath"
	"testing"
	"time"
)

func TestSessionLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relay.db")
	s := openStore(t, path, Options{})
	const tok = "session-token-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	b1, b2 := SessionBinding{1}, SessionBinding{2}
	exp := t0.Add(time.Hour)
	if err := s.CreateSession(ctx, tok, b1, t0, exp); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSession(ctx, "", b1, t0, exp); err == nil {
		t.Fatal("empty token accepted")
	}
	if err := s.CreateSession(ctx, "other", b1, t0, t0); err == nil {
		t.Fatal("session that is already expired accepted")
	}
	validFor := func(s *Store, token string, b SessionBinding, at time.Time) bool {
		t.Helper()
		ok, err := s.SessionValid(ctx, token, b, at)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	valid := func(s *Store, token string, at time.Time) bool { t.Helper(); return validFor(s, token, b1, at) }
	if !valid(s, tok, exp.Add(-time.Microsecond)) || valid(s, tok, exp) || valid(s, "unknown", t0) || valid(s, "", t0) {
		t.Fatal("validity: want valid strictly before expires_at, and only for the stored token")
	}

	// Only the hash is stored.
	var raw []byte
	if err := s.db.QueryRowContext(ctx, `SELECT token_sha256 FROM sessions`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if len(raw) != 32 || bytes.Contains(raw, []byte(tok)) {
		t.Fatalf("stored key %x is not a SHA-256", raw)
	}

	// Survives a reopen.
	s.Close()
	s = openStore(t, path, Options{})
	if !valid(s, tok, t0) {
		t.Fatal("session lost across a reopen")
	}

	// Bound to the admin credential: another binding never sees it.
	if validFor(s, tok, b2, t0) {
		t.Fatal("a session is valid for another admin binding")
	}

	if err := s.CreateSession(ctx, "short-lived", b1, t0, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if n, err := s.PruneSessions(ctx, t0.Add(time.Minute)); err != nil || n != 1 {
		t.Fatalf("prune: %d %v, want only the expired session", n, err)
	}
	if !valid(s, tok, t0) {
		t.Fatal("prune removed a live session")
	}
	// A new admin token ends every session of the old one.
	if err := s.CreateSession(ctx, "new-admin", b2, t0, exp); err != nil {
		t.Fatal(err)
	}
	if n, err := s.EndUnboundSessions(ctx, b2); err != nil || n != 1 {
		t.Fatalf("end unbound: %d %v, want the one old-admin session", n, err)
	}
	if valid(s, tok, t0) || !validFor(s, "new-admin", b2, t0) {
		t.Fatal("end unbound: wrong sessions removed")
	}
	if err := s.DeleteSession(ctx, "new-admin"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSession(ctx, tok); err != nil {
		t.Fatalf("deleting a deleted session: %v", err)
	}
	if validFor(s, "new-admin", b2, t0) {
		t.Fatal("deleted session still valid")
	}
}
