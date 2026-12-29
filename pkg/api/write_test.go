package api_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
)

// checkResponse asserts status, Content-Type, Retry-After ("" = absent)
// and the exact body bytes.
func checkResponse(t *testing.T, rec *httptest.ResponseRecorder, status int, retryAfter, body string) {
	t.Helper()
	if rec.Code != status {
		t.Errorf("status %d, want %d", rec.Code, status)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type %q, want application/json", got)
	}
	if got := rec.Header().Get("Retry-After"); got != retryAfter {
		t.Errorf("Retry-After %q, want %q", got, retryAfter)
	}
	if got := rec.Body.String(); got != body {
		t.Errorf("body\n got %q\nwant %q", got, body)
	}
}

func TestWriteErrorEveryCode(t *testing.T) {
	cases := []struct {
		code   api.ErrorCode
		status int
	}{
		{api.CodeUnauthorized, 401},
		{api.CodeForbidden, 403},
		{api.CodeForbiddenSource, 403},
		{api.CodeSourceCapExceeded, 403},
		{api.CodeReservedSource, 403},
		{api.CodeEmailUnverified, 403},
		{api.CodePlanLimitExceeded, 403},
		{api.CodeInvalidBatch, 400},
		{api.CodeUnsupportedVersion, 400},
		{api.CodeUpgradeRequired, 426},
		{api.CodeBatchTooLarge, 413},
		{api.CodeInvalidQuery, 400},
		{api.CodeInvalidRequest, 400},
		{api.CodeNotFound, 404},
		{api.CodeMethodNotAllowed, 405},
		{api.CodeConflict, 409},
		{api.CodeUnsupportedMediaType, 415},
		{api.CodeRateLimited, 429},
		{api.CodeInternalError, 500},
		{api.CodeUnavailable, 503},
		{"no_such_code", 500},
	}
	for _, c := range cases {
		t.Run(string(c.code), func(t *testing.T) {
			rec := httptest.NewRecorder()
			api.WriteError(rec, c.code, "it failed", "")
			checkResponse(t, rec, c.status, "",
				`{"error":{"code":"`+string(c.code)+`","message":"it failed"}}`+"\n")

			rec = httptest.NewRecorder()
			api.WriteError(rec, c.code, "it failed", "name")
			checkResponse(t, rec, c.status, "",
				`{"error":{"code":"`+string(c.code)+`","message":"it failed","field":"name"}}`+"\n")

			rec = httptest.NewRecorder()
			api.SetRetryAfter(rec, 5*time.Second)
			api.WriteError(rec, c.code, "it failed", "")
			checkResponse(t, rec, c.status, "5",
				`{"error":{"code":"`+string(c.code)+`","message":"it failed"}}`+"\n")
		})
	}
}

// A 426 names the oldest accepted protocol version in the body
// (min_protocol_version) and, best effort, in the Upgrade header, without
// Connection: upgrade (ADR 0002 §3).
func TestWriteUpgradeRequired(t *testing.T) {
	rec := httptest.NewRecorder()
	api.WriteUpgradeRequired(rec, "too old", 3)
	checkResponse(t, rec, http.StatusUpgradeRequired, "",
		`{"error":{"code":"upgrade_required","message":"too old","field":"version"},"min_protocol_version":3}`+"\n")
	if got := rec.Header().Get("Upgrade"); got != "zeroaggro-protocol/3" {
		t.Fatalf("Upgrade %q", got)
	}
	if got := rec.Header().Get("Connection"); got != "" {
		t.Fatalf("Connection %q, want none", got)
	}
	var body api.UpgradeRequiredError
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Error.Code != api.CodeUpgradeRequired || body.OldestAccepted() != 3 {
		t.Fatalf("body = %+v, %v", body, err)
	}
}

// OldestAccepted keeps only a plausible version from an untrusted body.
func TestUpgradeRequiredErrorOldestAccepted(t *testing.T) {
	for v, want := range map[int]int{-1: 0, 0: 0, 1: 1, 7: 7, api.MaxProtocolVersion: api.MaxProtocolVersion, api.MaxProtocolVersion + 1: 0} {
		if got := (api.UpgradeRequiredError{MinProtocolVersion: v}).OldestAccepted(); got != want {
			t.Errorf("OldestAccepted(%d) = %d, want %d", v, got, want)
		}
	}
}

// ParseOldestAccepted reads only a JSON integer in range; anything else is
// 0 (unknown), never an error.
func TestParseOldestAccepted(t *testing.T) {
	for field, want := range map[string]int{
		`2`: 2, `1000000`: api.MaxProtocolVersion,
		`"3"`: 0, `2.5`: 0, `2.0`: 0, `1e30`: 0, `3e0`: 0, `-2`: 0, `0`: 0, `1000001`: 0,
		`99999999999999999999999`: 0, `null`: 0, `true`: 0, `[3]`: 0, `{"v":3}`: 0,
	} {
		body := `{"error":{"code":"upgrade_required","message":"m"},"min_protocol_version":` + field + `}`
		if got := api.ParseOldestAccepted([]byte(body)); got != want {
			t.Errorf("min_protocol_version %s: %d, want %d", field, got, want)
		}
	}
	for _, body := range []string{`{"error":{"code":"upgrade_required"}}`, `not json`, `[2]`, ``} {
		if got := api.ParseOldestAccepted([]byte(body)); got != 0 {
			t.Errorf("body %q: %d, want 0", body, got)
		}
	}
}

// The body is escaped like encoding/json (HTML characters too), so a
// message cannot break out of the JSON or be sniffed as HTML.
func TestWriteErrorEscapes(t *testing.T) {
	rec := httptest.NewRecorder()
	api.WriteError(rec, api.CodeForbiddenSource, `source "a<b>&c"`, "a<b>")
	checkResponse(t, rec, 403, "",
		`{"error":{"code":"forbidden_source","message":"source \"a\u003cb\u003e\u0026c\"","field":"a\u003cb\u003e"}}`+"\n")
}

func TestSetRetryAfter(t *testing.T) {
	for _, c := range []struct {
		d    time.Duration
		want string
	}{
		{0, "1"},
		{-time.Second, "1"},
		{time.Millisecond, "1"},
		{time.Second, "1"},
		{time.Second + time.Nanosecond, "2"},
		{5 * time.Second, "5"},
		{59*time.Second + time.Millisecond, "60"},
	} {
		rec := httptest.NewRecorder()
		api.SetRetryAfter(rec, c.d)
		if got := rec.Header().Get("Retry-After"); got != c.want {
			t.Errorf("SetRetryAfter(%v) = %q, want %q", c.d, got, c.want)
		}
	}
}

func TestWriteErrorPayload(t *testing.T) {
	t.Run("plain", func(t *testing.T) {
		rec := httptest.NewRecorder()
		api.WriteErrorPayload(rec, api.NewError(api.CodeInvalidBatch, "bad", "snapshots[0].key"))
		checkResponse(t, rec, 400, "",
			`{"error":{"code":"invalid_batch","message":"bad","field":"snapshots[0].key"}}`+"\n")
	})
	t.Run("detail", func(t *testing.T) {
		rec := httptest.NewRecorder()
		api.WriteErrorPayload(rec, api.DeleteAccountConflict{
			ErrorResponse:  api.NewError(api.CodeConflict, "shared", ""),
			SharedProjects: []api.SharedProject{{ID: "p1", Name: "Home"}},
		})
		checkResponse(t, rec, 409, "",
			`{"error":{"code":"conflict","message":"shared"},"shared_projects":[{"id":"p1","name":"Home","other_members":[]}]}`+"\n")
	})
	t.Run("detail without projects", func(t *testing.T) {
		rec := httptest.NewRecorder()
		api.WriteErrorPayload(rec, api.DeleteAccountConflict{ErrorResponse: api.NewError(api.CodeConflict, "shared", "")})
		checkResponse(t, rec, 409, "",
			`{"error":{"code":"conflict","message":"shared"},"shared_projects":[]}`+"\n")
	})
}

func TestWriteQueryError(t *testing.T) {
	rec := httptest.NewRecorder()
	_, err := api.ParseHomepageLimit("x")
	api.WriteQueryError(rec, err)
	checkResponse(t, rec, 400, "",
		`{"error":{"code":"invalid_query","message":"api: query parameter limit: must be an integer in [0, 20]","field":"limit"}}`+"\n")

	rec = httptest.NewRecorder()
	api.WriteQueryError(rec, errors.New("bad range"))
	checkResponse(t, rec, 400, "", `{"error":{"code":"invalid_query","message":"bad range"}}`+"\n")
}

func TestWriteJSON(t *testing.T) {
	rec := httptest.NewRecorder()
	api.WriteJSON(rec, http.StatusCreated, map[string]string{"a": "<b>"})
	checkResponse(t, rec, 201, "", `{"a":"\u003cb\u003e"}`+"\n")

	// A value that cannot be encoded answers 500 internal_error, never a
	// partial body.
	rec = httptest.NewRecorder()
	api.WriteJSON(rec, http.StatusOK, map[string]any{"c": make(chan int)})
	checkResponse(t, rec, 500, "", `{"error":{"code":"internal_error","message":"internal error"}}`+"\n")
}
