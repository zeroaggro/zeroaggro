package httpapi_test

import (
	"net/http"
	"testing"

	"github.com/zeroaggro/zeroaggro/internal/relay/engine/enginetest"
	"github.com/zeroaggro/zeroaggro/internal/relay/httpapi"
)

// golden is the exact wire form of one error response; header lists
// headers that must be present with exactly these values.
type golden struct {
	status int
	header map[string]string
	body   string // exact bytes, including the trailing newline
}

func checkGolden(t *testing.T, r response, want golden) {
	t.Helper()
	if r.status != want.status {
		t.Errorf("status %d, want %d", r.status, want.status)
	}
	if got := r.header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type %q, want application/json", got)
	}
	for _, k := range []string{"Retry-After", "WWW-Authenticate", "Allow"} {
		if got := r.header.Get(k); got != want.header[k] {
			t.Errorf("%s %q, want %q", k, got, want.header[k])
		}
	}
	if got := string(r.body); got != want.body {
		t.Errorf("body\n got %q\nwant %q", got, want.body)
	}
}

// TestErrorsGolden pins the exact wire form of the relay's error shapes,
// so refactoring the writer cannot change a byte (#40).
func TestErrorsGolden(t *testing.T) {
	f := newFixture(t, httpapi.Options{})
	cases := []struct {
		name string
		q    req
		want golden
	}{
		{"unauthorized", req{method: http.MethodGet, path: "/api/v1/projects"}, golden{401,
			map[string]string{"WWW-Authenticate": `Bearer realm="zeroaggro"`},
			`{"error":{"code":"unauthorized","message":"missing or unknown bearer token or session"}}` + "\n"}},
		{"invalid query", req{method: http.MethodGet, path: "/api/v1/homepage?limit=x", bearer: enginetest.AdminToken}, golden{400, nil,
			`{"error":{"code":"invalid_query","message":"api: query parameter limit: must be an integer in [0, 20]","field":"limit"}}` + "\n"}},
		{"unsupported media type", req{method: http.MethodPost, path: "/api/v1/auth/login", body: `{}`, contentType: "text/plain"}, golden{415, nil,
			`{"error":{"code":"unsupported_media_type","message":"Content-Type must be application/json"}}` + "\n"}},
		{"method not allowed", req{method: http.MethodGet, path: "/api/v1/auth/login"}, golden{405, map[string]string{"Allow": "POST"},
			`{"error":{"code":"method_not_allowed","message":"use POST"}}` + "\n"}},
		{"invalid request", req{method: http.MethodPost, path: "/api/v1/auth/login", body: `{"x":1}`}, golden{400, nil,
			`{"error":{"code":"invalid_request","message":"body must be one JSON object with known fields"}}` + "\n"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			checkGolden(t, f.send(t, c.q), c.want)
		})
	}

	t.Run("rate limited", func(t *testing.T) {
		q := loginReq("wrong-token-0000000000")
		q.remote = "198.51.100.9:4000"
		for i := 0; i < httpapi.LoginMaxFailures; i++ {
			f.send(t, q)
		}
		checkGolden(t, f.send(t, q), golden{429, map[string]string{"Retry-After": "60"},
			`{"error":{"code":"rate_limited","message":"too many failed logins, retry later"}}` + "\n"})
	})
	t.Run("not found", func(t *testing.T) {
		r := f.send(t, req{method: http.MethodGet, path: "/api/v1/projects/nope/nodes", bearer: enginetest.AdminToken})
		checkGolden(t, r, golden{404, nil, `{"error":{"code":"not_found","message":"not found"}}` + "\n"})
	})
}
