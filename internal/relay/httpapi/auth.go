package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/engine"
	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/ratelimit"
)

// Browser sessions (ADR 0003 "Browser sessions")
//
// The SPA never holds the admin token in JS: it posts it once to
// /api/v1/auth/login and gets an HttpOnly, SameSite=Strict session cookie
// (Secure when the request came over TLS, or always with the config's
// secure_cookies, for a relay behind a TLS-terminating reverse proxy). The read API accepts that cookie
// or the admin bearer; /api/v1/homepage also accepts the homepage bearer.
// Ingest and heartbeat look at the agent bearer only and ignore cookies.
//
// CSRF: SameSite=Strict, plus every state-changing request that carries the
// session cookie, and login and logout always, must be
// Content-Type: application/json or gets 415. A cross-site form cannot send
// that type, and a cross-site fetch with it needs a CORS preflight, which
// the relay never grants.
//
// Brute force (public/pkg/ratelimit): a client (config ClientIP: the TCP
// peer, or behind a configured trusted_proxies reverse proxy the address it
// reports in client_ip_header; see ratelimit.ClientResolver) gets
// LoginMaxFailures login attempts per LoginWindow that did not succeed;
// after that, login answers 429 with Retry-After before it looks at the
// token. Each attempt is reserved atomically before the token comparison,
// so concurrent requests cannot exceed the limit. A success, a malformed
// body or a server-side error releases the reservation; a wrong token keeps
// it. Without trusted_proxies, X-Forwarded-For is NOT trusted, so behind a
// reverse proxy every client shares the proxy's budget. Residual risk: about 65,536 fresh
// client keys per minute (one IPv6 /48 holds 65,536 /64s) fill the
// limiter, and then every login from a new client gets 429 until room
// appears (see the ratelimit package doc).

// SessionCookie is the session cookie's name. Unlike the cloud's
// __Host-za_session it has no __Host- prefix: the relay often serves plain
// HTTP on a LAN, and browsers accept __Host- only with Secure.
const SessionCookie = "za_session"

// Login brute-force limit: the ratelimit defaults (its memory bound and
// full-map rule included).
const (
	LoginMaxFailures = ratelimit.DefaultMax
	LoginWindow      = ratelimit.DefaultWindow
)

// maxLoginBodyBytes caps the login body: one token of at most
// config.MaxTokenLen bytes plus JSON framing.
const maxLoginBodyBytes = 8 << 10

// loginRequest is the body of POST /api/v1/auth/login.
type loginRequest struct {
	AdminToken string `json:"admin_token"`
}

// AuthKind says how a request to the read API authenticated.
type AuthKind string

const (
	AuthSession AuthKind = "session"
	AuthBearer  AuthKind = "bearer"
)

// MeResponse is the body of GET /api/v1/me.
type MeResponse struct {
	Auth AuthKind `json:"auth"`
}

func (h *handler) login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !requireJSON(w, r) {
		return
	}
	client := h.cfg.ClientIP.Key(r)
	res, wait := h.logins.Reserve(client)
	if wait > 0 {
		api.SetRetryAfter(w, wait)
		api.WriteError(w, api.CodeRateLimited, "too many failed logins, retry later", "")
		return
	}
	var in loginRequest
	if !decodeJSON(w, r, &in, maxLoginBodyBytes) {
		res.Release() // no token was compared
		return
	}
	if !h.loginCheck(in.AdminToken) {
		// The reservation stays: it is this failure.
		h.log.Info("login failed", "client", client.String())
		api.WriteError(w, api.CodeUnauthorized, "unknown admin token", "")
		return
	}
	sess, err := h.eng.CreateSession(r.Context())
	if err != nil {
		res.Release() // our failure, not the client's
		h.log.Error("create session failed", "err", err)
		unavailable(w)
		return
	}
	res.Release()
	http.SetCookie(w, h.sessionCookie(r, sess.Token, sess.ExpiresAt, int(engine.SessionTTL/time.Second)))
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) logout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !requireJSON(w, r) {
		return
	}
	if c, err := r.Cookie(SessionCookie); err == nil && c.Value != "" {
		if err := h.eng.DeleteSession(r.Context(), c.Value); err != nil {
			h.log.Error("delete session failed", "err", err)
			unavailable(w)
			return
		}
	}
	http.SetCookie(w, h.sessionCookie(r, "", time.Unix(0, 0), -1))
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) me(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	kind, err := h.adminAuth(r)
	if err != nil {
		h.reply(w, r, nil, err)
		return
	}
	if kind == "" {
		unauthorized(w, "zeroaggro")
		return
	}
	api.WriteJSON(w, http.StatusOK, MeResponse{Auth: kind})
}

// adminAuth works out whether r carries a live session cookie (checked
// first) or the admin bearer; "" means neither.
func (h *handler) adminAuth(r *http.Request) (AuthKind, error) {
	if c, err := r.Cookie(SessionCookie); err == nil && c.Value != "" {
		ok, err := h.eng.SessionValid(r.Context(), c.Value)
		if err != nil {
			return "", err
		}
		if ok {
			return AuthSession, nil
		}
	}
	if h.cfg.IsAdmin(bearer(r)) {
		return AuthBearer, nil
	}
	return "", nil
}

// sessionCookie builds the session cookie. It is Secure when r came over
// TLS, or always with the secure_cookies config (a TLS-terminating proxy in
// front of the relay, which then sees plain HTTP).
func (h *handler) sessionCookie(r *http.Request, value string, expires time.Time, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     SessionCookie,
		Value:    value,
		Path:     "/",
		Expires:  expires,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   r.TLS != nil || h.cfg.SecureCookies,
		SameSite: http.SameSiteStrictMode,
	}
}

// isJSON reports whether contentType is application/json (parameters such
// as charset allowed).
func isJSON(contentType string) bool {
	mt, _, err := mime.ParseMediaType(contentType)
	return err == nil && mt == "application/json"
}

// requireJSON answers 415 unless r is application/json.
func requireJSON(w http.ResponseWriter, r *http.Request) bool {
	if isJSON(r.Header.Get("Content-Type")) {
		return true
	}
	api.WriteError(w, api.CodeUnsupportedMediaType, "Content-Type must be application/json", "")
	return false
}

// stateChanging reports whether method may change state (CSRF rule).
func stateChanging(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	return true
}

// decodeJSON decodes exactly one JSON object with known fields only into v,
// from at most limit bytes; on failure it answers 400 invalid_request.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil {
		if _, terr := dec.Token(); terr != io.EOF {
			err = errors.New("unexpected data after the JSON object")
		}
	}
	if err != nil {
		var mbe *http.MaxBytesError
		msg := "body must be one JSON object with known fields"
		if errors.As(err, &mbe) {
			msg = "body too large"
		}
		api.WriteError(w, api.CodeInvalidRequest, msg, "")
		return false
	}
	return true
}
