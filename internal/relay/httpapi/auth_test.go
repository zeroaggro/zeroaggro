package httpapi_test

import (
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/engine"
	"github.com/zeroaggro/zeroaggro/internal/relay/engine/enginetest"
	"github.com/zeroaggro/zeroaggro/internal/relay/httpapi"
	"github.com/zeroaggro/zeroaggro/pkg/api"
)

// req describes one request of the auth tests.
type req struct {
	method, path string
	body         string
	contentType  string // "-" for none; default application/json when body is set
	bearer       string
	cookie       *http.Cookie
	remote       string // RemoteAddr; httptest's default if empty
	xff          string // X-Forwarded-For, if not empty
	tls          bool
}

func (f *fixture) send(t *testing.T, q req) response {
	t.Helper()
	var body io.Reader
	if q.body != "" {
		body = strings.NewReader(q.body)
	}
	r := httptest.NewRequest(q.method, q.path, body)
	switch {
	case q.contentType == "-":
	case q.contentType != "":
		r.Header.Set("Content-Type", q.contentType)
	case q.body != "":
		r.Header.Set("Content-Type", "application/json")
	}
	if q.bearer != "" {
		r.Header.Set("Authorization", "Bearer "+q.bearer)
	}
	if q.cookie != nil {
		r.AddCookie(&http.Cookie{Name: q.cookie.Name, Value: q.cookie.Value})
	}
	if q.remote != "" {
		r.RemoteAddr = q.remote
	}
	if q.xff != "" {
		r.Header.Set("X-Forwarded-For", q.xff)
	}
	if q.tls {
		r.TLS = &tls.ConnectionState{}
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, r)
	return response{status: rec.Code, header: rec.Header(), body: rec.Body.Bytes()}
}

func loginReq(token string) req {
	return req{method: http.MethodPost, path: "/api/v1/auth/login", body: `{"admin_token":"` + token + `"}`}
}

// sessionFrom returns the session cookie a response set.
func sessionFrom(t *testing.T, r response) *http.Cookie {
	t.Helper()
	for _, c := range (&http.Response{Header: r.header}).Cookies() {
		if c.Name == httpapi.SessionCookie {
			return c
		}
	}
	t.Fatalf("no %s cookie in %v (status %d, %s)", httpapi.SessionCookie, r.header.Values("Set-Cookie"), r.status, r.body)
	return nil
}

// login logs in as admin and returns the session cookie.
func (f *fixture) login(t *testing.T) *http.Cookie {
	t.Helper()
	r := f.send(t, loginReq(enginetest.AdminToken))
	if r.status != http.StatusNoContent {
		t.Fatalf("login: %d %s", r.status, r.body)
	}
	return sessionFrom(t, r)
}

func (f *fixture) projects(t *testing.T, c *http.Cookie, bearer string) int {
	t.Helper()
	return f.send(t, req{method: http.MethodGet, path: "/api/v1/projects", cookie: c, bearer: bearer}).status
}

// cookieAttrs returns the attribute names of a Set-Cookie header, sorted,
// value-less.
func cookieAttrs(header string) []string {
	parts := strings.Split(header, ";")
	var out []string
	for _, p := range parts[1:] {
		name, _, _ := strings.Cut(strings.TrimSpace(p), "=")
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

func TestLoginSetsSessionCookie(t *testing.T) {
	f := newFixture(t, httpapi.Options{})
	r := f.send(t, loginReq(enginetest.AdminToken))
	if r.status != http.StatusNoContent || len(r.body) != 0 {
		t.Fatalf("login: %d %q", r.status, r.body)
	}
	c := sessionFrom(t, r)
	if len(c.Value) < 43 || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Secure ||
		c.MaxAge != int(engine.SessionTTL/time.Second) || !c.Expires.Equal(enginetest.T0.Add(engine.SessionTTL)) {
		t.Fatalf("cookie %+v", c)
	}
	if got, want := cookieAttrs(r.header.Get("Set-Cookie")), []string{"Expires", "HttpOnly", "Max-Age", "Path", "SameSite"}; !slices.Equal(got, want) {
		t.Fatalf("cookie attributes %v, want exactly %v", got, want)
	}
	if strings.Contains(string(r.body)+strings.Join(r.header.Values("Set-Cookie"), ""), enginetest.AdminToken) {
		t.Fatal("the admin token is echoed back")
	}

	r = f.send(t, func() req { q := loginReq(enginetest.AdminToken); q.tls = true; return q }())
	if c := sessionFrom(t, r); !c.Secure {
		t.Fatalf("login over TLS without Secure: %+v", c)
	}
	if got := cookieAttrs(r.header.Get("Set-Cookie")); !slices.Contains(got, "Secure") {
		t.Fatalf("attributes over TLS %v", got)
	}
}

func TestSecureCookiesConfigForcesSecure(t *testing.T) {
	tg := enginetest.NewTelegram(t)
	cfg := enginetest.DefaultConfig(t, tg)
	cfg.SecureCookies = true // TLS ends at a reverse proxy: the relay sees plain HTTP
	f := newFixtureFrom(t, cfg, enginetest.NewClock(enginetest.T0), tg, httpapi.Options{})
	r := f.send(t, loginReq(enginetest.AdminToken))
	c := sessionFrom(t, r)
	if !c.Secure || !slices.Contains(cookieAttrs(r.header.Get("Set-Cookie")), "Secure") {
		t.Fatalf("login with secure_cookies over plain HTTP: %v", r.header.Values("Set-Cookie"))
	}
	r = f.send(t, req{method: http.MethodPost, path: "/api/v1/auth/logout", body: "{}", cookie: c})
	if !slices.Contains(cookieAttrs(r.header.Get("Set-Cookie")), "Secure") {
		t.Fatalf("logout's expiring cookie lacks Secure: %v", r.header.Values("Set-Cookie"))
	}
}

func TestLoginRejects(t *testing.T) {
	f := newFixture(t, httpapi.Options{})
	for name, q := range map[string]req{
		"wrong token":           loginReq("not-the-admin-token-000000"),
		"empty token":           loginReq(""),
		"homepage token":        loginReq(enginetest.HomepageToken),
		"agent token":           loginReq(enginetest.AgentToken("nas-01")),
		"admin token as bearer": {method: http.MethodPost, path: "/api/v1/auth/login", body: `{}`, bearer: enginetest.AdminToken},
	} {
		t.Run(name, func(t *testing.T) {
			q.remote = "192.0.2.10:1000" // keep the rate limit out of it
			r := f.send(t, q)
			wantError(t, r, api.CodeUnauthorized, "")
			if len(r.header.Values("Set-Cookie")) != 0 {
				t.Fatal("a failed login set a cookie")
			}
		})
	}
	for name, ct := range map[string]string{"text/plain": "text/plain", "form": "application/x-www-form-urlencoded", "none": "-"} {
		t.Run("content type "+name, func(t *testing.T) {
			q := loginReq(enginetest.AdminToken)
			q.contentType = ct
			wantError(t, f.send(t, q), api.CodeUnsupportedMediaType, "")
		})
	}
	t.Run("charset parameter is fine", func(t *testing.T) {
		q := loginReq(enginetest.AdminToken)
		q.contentType = "application/json; charset=utf-8"
		if r := f.send(t, q); r.status != http.StatusNoContent {
			t.Fatalf("%d %s", r.status, r.body)
		}
	})
	for name, body := range map[string]string{
		"unknown field": `{"admin_token":"x","user":"y"}`,
		"trailing data": `{"admin_token":"x"}{}`,
		"not JSON":      `admin_token=x`,
		"too large":     `{"admin_token":"` + strings.Repeat("a", 9<<10) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			wantError(t, f.send(t, req{method: http.MethodPost, path: "/api/v1/auth/login", body: body}), api.CodeInvalidRequest, "")
		})
	}
	t.Run("GET", func(t *testing.T) {
		wantError(t, f.send(t, req{method: http.MethodGet, path: "/api/v1/auth/login"}), api.CodeMethodNotAllowed, "")
	})
}

func TestLoginRateLimit(t *testing.T) {
	f := newFixture(t, httpapi.Options{})
	const ip = "198.51.100.7:4000"
	try := func(token, remote string) response {
		q := loginReq(token)
		q.remote = remote
		return f.send(t, q)
	}
	for i := 0; i < httpapi.LoginMaxFailures; i++ {
		wantError(t, try("wrong-token-0000000000", ip), api.CodeUnauthorized, "")
	}
	r := try("wrong-token-0000000000", ip)
	wantError(t, r, api.CodeRateLimited, "")
	if r.header.Get("Retry-After") != "60" {
		t.Fatalf("Retry-After = %q, want 60", r.header.Get("Retry-After"))
	}
	// Limited before the token is checked: the right token is refused too.
	wantError(t, try(enginetest.AdminToken, ip), api.CodeRateLimited, "")
	// Other clients are not affected; X-Forwarded-For is not trusted.
	if r := try(enginetest.AdminToken, "198.51.100.8:4000"); r.status != http.StatusNoContent {
		t.Fatalf("another client: %d %s", r.status, r.body)
	}
	wantError(t, func() response {
		q := loginReq(enginetest.AdminToken)
		rq := httptest.NewRequest(q.method, q.path, strings.NewReader(q.body))
		rq.Header.Set("Content-Type", "application/json")
		rq.Header.Set("X-Forwarded-For", "203.0.113.99")
		rq.RemoteAddr = ip
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, rq)
		return response{rec.Code, rec.Header(), rec.Body.Bytes()}
	}(), api.CodeRateLimited, "")

	f.h.Clock.Advance(httpapi.LoginWindow / 2)
	if got := try("wrong-token-0000000000", ip).header.Get("Retry-After"); got != "30" {
		t.Fatalf("Retry-After after 30s = %q", got)
	}
	f.h.Clock.Advance(httpapi.LoginWindow / 2)
	if r := try(enginetest.AdminToken, ip); r.status != http.StatusNoContent {
		t.Fatalf("not freed after the window: %d %s", r.status, r.body)
	}
}

// Behind a trusted reverse proxy, each client the proxy reports in
// X-Forwarded-For gets its own budget; without trusted_proxies the header
// is ignored and every client shares the proxy's budget.
func TestLoginRateLimitBehindTrustedProxy(t *testing.T) {
	const proxy = "10.0.0.5:40000"
	tryFrom := func(f *fixture, xff string) response {
		q := loginReq("wrong-token-0000000000")
		q.remote = proxy
		q.xff = xff
		return f.send(t, q)
	}
	t.Run("trusted", func(t *testing.T) {
		tg := enginetest.NewTelegram(t)
		cfg := enginetest.DefaultConfig(t, tg)
		cfg.TrustedProxies = []string{"10.0.0.0/8"}
		f := newFixtureFrom(t, cfg, enginetest.NewClock(enginetest.T0), tg, httpapi.Options{})
		for range httpapi.LoginMaxFailures {
			wantError(t, tryFrom(f, "203.0.113.1"), api.CodeUnauthorized, "")
		}
		wantError(t, tryFrom(f, "203.0.113.1"), api.CodeRateLimited, "")
		// A spoofed left entry does not escape the client's own budget.
		wantError(t, tryFrom(f, "192.0.2.77, 203.0.113.1"), api.CodeRateLimited, "")
		// Another client behind the same proxy has its own budget.
		wantError(t, tryFrom(f, "203.0.113.2"), api.CodeUnauthorized, "")
	})
	t.Run("not configured", func(t *testing.T) {
		f := newFixture(t, httpapi.Options{})
		for i := range httpapi.LoginMaxFailures {
			wantError(t, tryFrom(f, fmt.Sprintf("203.0.113.%d", i+1)), api.CodeUnauthorized, "")
		}
		wantError(t, tryFrom(f, "203.0.113.99"), api.CodeRateLimited, "")
	})
}

func TestSuccessfulLoginDoesNotCountAsFailure(t *testing.T) {
	f := newFixture(t, httpapi.Options{})
	const ip = "198.51.100.9:4000"
	try := func(token string) response {
		q := loginReq(token)
		q.remote = ip
		return f.send(t, q)
	}
	for i := 0; i < httpapi.LoginMaxFailures-1; i++ {
		try("wrong-token-0000000000")
	}
	for range 3 {
		if r := try(enginetest.AdminToken); r.status != http.StatusNoContent {
			t.Fatalf("login: %d %s", r.status, r.body)
		}
	}
	wantError(t, try("wrong-token-0000000000"), api.CodeUnauthorized, "") // the 5th failure
	wantError(t, try(enginetest.AdminToken), api.CodeRateLimited, "")
}

func TestSessionAuthorizesReadAPI(t *testing.T) {
	f := newFixture(t, httpapi.Options{})
	c := f.login(t)
	if s := f.projects(t, c, ""); s != http.StatusOK {
		t.Fatalf("cookie: %d", s)
	}
	if s := f.projects(t, nil, enginetest.AdminToken); s != http.StatusOK {
		t.Fatalf("bearer: %d", s)
	}
	for name, q := range map[string]req{
		"no auth":        {},
		"homepage token": {bearer: enginetest.HomepageToken},
		"unknown cookie": {cookie: &http.Cookie{Name: httpapi.SessionCookie, Value: "forged-session-value"}},
	} {
		t.Run(name, func(t *testing.T) {
			q.method, q.path = http.MethodGet, "/api/v1/projects/home/issues"
			wantError(t, f.send(t, q), api.CodeUnauthorized, "")
		})
	}
	if r := f.send(t, req{method: http.MethodGet, path: "/api/v1/projects/home/issues", cookie: c}); r.status != http.StatusOK {
		t.Fatalf("issues with cookie: %d %s", r.status, r.body)
	}
	if r := f.send(t, req{method: http.MethodGet, path: "/api/v1/homepage", cookie: c}); r.status != http.StatusOK {
		t.Fatalf("homepage with cookie: %d %s", r.status, r.body)
	}
}

func TestMe(t *testing.T) {
	f := newFixture(t, httpapi.Options{})
	c := f.login(t)
	for name, tc := range map[string]struct {
		q    req
		want string
	}{
		"session": {req{cookie: c}, `{"auth":"session"}`},
		"bearer":  {req{bearer: enginetest.AdminToken}, `{"auth":"bearer"}`},
	} {
		tc.q.method, tc.q.path = http.MethodGet, "/api/v1/me"
		r := f.send(t, tc.q)
		if r.status != http.StatusOK || strings.TrimSpace(string(r.body)) != tc.want {
			t.Fatalf("%s: %d %s", name, r.status, r.body)
		}
	}
	wantError(t, f.send(t, req{method: http.MethodGet, path: "/api/v1/me"}), api.CodeUnauthorized, "")
	wantError(t, f.send(t, req{method: http.MethodGet, path: "/api/v1/me", bearer: enginetest.HomepageToken}), api.CodeUnauthorized, "")
}

func TestLogoutEndsSessionServerSide(t *testing.T) {
	f := newFixture(t, httpapi.Options{})
	c := f.login(t)
	other := f.login(t)
	logout := req{method: http.MethodPost, path: "/api/v1/auth/logout", body: "{}", cookie: c}

	noJSON := logout
	noJSON.contentType = "text/plain"
	wantError(t, f.send(t, noJSON), api.CodeUnsupportedMediaType, "")
	if s := f.projects(t, c, ""); s != http.StatusOK {
		t.Fatalf("a refused logout ended the session: %d", s)
	}

	r := f.send(t, logout)
	if r.status != http.StatusNoContent {
		t.Fatalf("logout: %d %s", r.status, r.body)
	}
	if gone := sessionFrom(t, r); gone.Value != "" || gone.MaxAge >= 0 || !gone.HttpOnly || gone.SameSite != http.SameSiteStrictMode {
		t.Fatalf("logout cookie %+v", gone)
	}
	// The old cookie value is dead on the server, not just in the browser.
	if s := f.projects(t, c, ""); s != http.StatusUnauthorized {
		t.Fatalf("old cookie after logout: %d", s)
	}
	wantError(t, f.send(t, req{method: http.MethodGet, path: "/api/v1/me", cookie: c}), api.CodeUnauthorized, "")
	if s := f.projects(t, other, ""); s != http.StatusOK {
		t.Fatalf("logout ended another session: %d", s)
	}
	// Logout without a session still answers 204.
	if r := f.send(t, req{method: http.MethodPost, path: "/api/v1/auth/logout", body: "{}"}); r.status != http.StatusNoContent {
		t.Fatalf("logout without a session: %d", r.status)
	}
}

func TestExpiredSessionIsRejected(t *testing.T) {
	f := newFixture(t, httpapi.Options{})
	c := f.login(t)
	f.h.Clock.Advance(engine.SessionTTL - time.Second)
	if s := f.projects(t, c, ""); s != http.StatusOK {
		t.Fatalf("session before expiry: %d", s)
	}
	f.h.Clock.Advance(time.Second)
	if s := f.projects(t, c, ""); s != http.StatusUnauthorized {
		t.Fatalf("expired session: %d", s)
	}
}

func TestSessionSurvivesStoreReopen(t *testing.T) {
	tg := enginetest.NewTelegram(t)
	cfg := enginetest.DefaultConfig(t, tg)
	clock := enginetest.NewClock(enginetest.T0)
	f := newFixtureFrom(t, cfg, clock, tg, httpapi.Options{})
	c := f.login(t)
	f.h.Store.Close()

	clock.Advance(time.Hour)
	g := newFixtureFrom(t, cfg, clock, tg, httpapi.Options{})
	if s := g.projects(t, c, ""); s != http.StatusOK {
		t.Fatalf("session after a restart: %d", s)
	}
}

func TestAdminTokenChangeEndsSessions(t *testing.T) {
	tg := enginetest.NewTelegram(t)
	cfg := enginetest.DefaultConfig(t, tg)
	clock := enginetest.NewClock(enginetest.T0)
	f := newFixtureFrom(t, cfg, clock, tg, httpapi.Options{})
	c := f.login(t)
	f.h.Store.Close()

	const rotated = "rotated-admin-token-0123"
	cfg.AdminToken = rotated
	g := newFixtureFrom(t, cfg, clock, tg, httpapi.Options{})
	wantError(t, g.send(t, req{method: http.MethodGet, path: "/api/v1/projects", cookie: c}), api.CodeUnauthorized, "")
	wantError(t, g.send(t, req{method: http.MethodGet, path: "/api/v1/me", cookie: c}), api.CodeUnauthorized, "")
	wantError(t, g.send(t, loginReq(enginetest.AdminToken)), api.CodeUnauthorized, "")
	r := g.send(t, loginReq(rotated))
	if r.status != http.StatusNoContent {
		t.Fatalf("login with the new admin token: %d %s", r.status, r.body)
	}
	if s := g.projects(t, sessionFrom(t, r), ""); s != http.StatusOK {
		t.Fatalf("new session: %d", s)
	}
}

func TestCookieNeverAuthenticatesIngest(t *testing.T) {
	f := newFixture(t, httpapi.Options{})
	c := f.login(t)
	body := func() string {
		raw, _ := io.ReadAll(batchJSON(t, validBatch()))
		return string(raw)
	}
	for _, path := range []string{httpapi.PathIngest, httpapi.PathHeartbeat} {
		wantError(t, f.send(t, req{method: http.MethodPost, path: path, body: body(), cookie: c}), api.CodeUnauthorized, "")
	}
	// The agent bearer works with a stray cookie and no Content-Type: the
	// CSRF rule is for cookie-authenticated routes, which ingest is not.
	r := f.send(t, req{method: http.MethodPost, path: httpapi.PathHeartbeat, contentType: "-", cookie: c, bearer: nasToken,
		body: `{"version":1,"sent_at":"2026-12-11T10:00:00Z","heartbeat":{"agent_version":"0.1.0","hostname":"nas","os":"linux","arch":"amd64","interval_sec":60}}`})
	if r.status != http.StatusOK {
		t.Fatalf("heartbeat with agent bearer and a cookie: %d %s", r.status, r.body)
	}
}

func TestCookieRequestsNeedJSONToChangeState(t *testing.T) {
	f := newFixture(t, httpapi.Options{})
	c := f.login(t)
	// A cross-site form post riding on the cookie is refused before routing.
	wantError(t, f.send(t, req{method: http.MethodPost, path: "/api/v1/projects", body: "a=b",
		contentType: "application/x-www-form-urlencoded", cookie: c}), api.CodeUnsupportedMediaType, "")
	// With JSON it reaches the router (no such mutation on the relay).
	wantError(t, f.send(t, req{method: http.MethodPost, path: "/api/v1/projects", body: "{}", cookie: c}), api.CodeMethodNotAllowed, "")
	// Reads with the cookie need no Content-Type.
	if r := f.send(t, req{method: http.MethodGet, path: "/api/v1/projects", cookie: c}); r.status != http.StatusOK {
		t.Fatalf("GET with cookie: %d", r.status)
	}
	if r := f.send(t, req{method: http.MethodGet, path: "/api/v1/projects", cookie: c}); r.header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("CORS granted")
	}
}
