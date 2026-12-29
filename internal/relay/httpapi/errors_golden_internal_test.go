package httpapi

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestUnavailableGolden pins the exact wire form of 503 unavailable, which
// a read answers when the store fails (#40).
func TestUnavailableGolden(t *testing.T) {
	h := &handler{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	rec := httptest.NewRecorder()
	h.reply(rec, httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil), nil, errors.New("disk I/O error"))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("status %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type %q", got)
	}
	if got := rec.Header().Get("Retry-After"); got != "5" {
		t.Errorf("Retry-After %q", got)
	}
	const want = `{"error":{"code":"unavailable","message":"temporarily unavailable, retry later"}}` + "\n"
	if got := rec.Body.String(); got != want {
		t.Errorf("body\n got %q\nwant %q", got, want)
	}
}
