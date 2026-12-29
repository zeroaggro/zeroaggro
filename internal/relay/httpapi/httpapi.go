// Package httpapi is the zeroaggro-relay HTTP layer: routing, bearer and
// session auth, decoding and the ADR 0003 error envelope. All behaviour lives in the
// engine; handlers only translate.
//
// Routes:
//
//	POST /api/v1/ingest                              agent token (ADR 0002)
//	POST /api/v1/heartbeat                           agent token, heartbeat-only batch
//	GET  /api/v1/server                              no auth → api.ServerInfo
//	POST /api/v1/auth/login                          {"admin_token"} → 204 + session cookie
//	POST /api/v1/auth/logout                         ends the session, 204
//	GET  /api/v1/me                                  session or admin token → {"auth"}
//	GET  /api/v1/projects                            session or admin token
//	GET  /api/v1/projects/{p}/issues                 session or admin token
//	GET  /api/v1/projects/{p}/nodes                  session or admin token
//	GET  /api/v1/projects/{p}/nodes/{node}/metrics   session or admin token
//	GET  /api/v1/projects/{p}/sources                session or admin token
//	GET  /api/v1/projects/{p}/sinks                  session or admin token
//	GET  /api/v1/homepage                            session, admin or homepage token
//	GET  /healthz                                    no auth
//	GET  /readyz                                     no auth (ADR 0010)
//	GET  /                                           the SPA (or a placeholder page)
//
// Every API error uses the envelope {"error":{"code","message","field"?}}
// with the status of api.ErrorCode.HTTPStatus: unknown /api paths are 404
// not_found, another method on a known path is 405 method_not_allowed.
// Ingest answers 413 batch_too_large over protocol.MaxBatchBytes, 400
// invalid_batch / unsupported_version (a version newer than
// protocol.Version), 426 upgrade_required (body min_protocol_version = the
// oldest accepted version, plus a best-effort Upgrade header) for a version
// older than the relay accepts (ADR 0002 §3), 403 for source claims, and 503
// unavailable with Retry-After when the store fails (e.g. the database is
// busy). Tokens and session values are never logged. Sessions, the CSRF
// rule and the login rate limit are described in auth.go.
package httpapi

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/config"
	"github.com/zeroaggro/zeroaggro/internal/relay/engine"
	"github.com/zeroaggro/zeroaggro/pkg/api"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/ratelimit"
	"github.com/zeroaggro/zeroaggro/pkg/webui"
)

// RetryAfter is the Retry-After sent with 503 unavailable.
const RetryAfter = 5 * time.Second

// maxBodyBytes caps the body of every request except ingest and heartbeat
// (the read API takes no body).
const maxBodyBytes = 64 << 10

// Paths.
const (
	PathIngest    = "/api/v1/ingest"
	PathHeartbeat = "/api/v1/heartbeat"
)

// Options configures the handler.
type Options struct {
	// Now is the clock for the ingest acknowledgement and the receiver
	// time of a batch; time.Now if nil. Use the engine's clock.
	Now func() time.Time
	// Logger receives server-side failures; slog.Default() if nil.
	Logger *slog.Logger
	// UI is the built SPA (index.html at its root), or nil to serve a
	// placeholder page.
	UI fs.FS
	// Ready is the readiness check of GET /readyz (store.Store.Ready); nil
	// answers 503.
	Ready func(context.Context) error
	// MinProtocolVersion is the oldest protocol version ingest accepts;
	// older batches get 426 upgrade_required. 0 means
	// protocol.MinSupportedVersion. A test seam: it lets tests exercise the
	// cutoff without changing the production protocol versions.
	MinProtocolVersion int
}

type handler struct {
	eng *engine.Engine
	cfg *config.Config
	now func() time.Time
	log *slog.Logger
	ui  *webui.Handler

	// minProto is the oldest protocol version ingest accepts.
	minProto int

	logins *ratelimit.Limiter
	// loginCheck compares a login's admin token; cfg.IsAdmin outside tests.
	loginCheck func(token string) bool
}

// New returns the relay's HTTP handler.
func New(eng *engine.Engine, cfg *config.Config, opts Options) http.Handler {
	return newHandler(eng, cfg, opts, cfg.IsAdmin)
}

func newHandler(eng *engine.Engine, cfg *config.Config, opts Options, loginCheck func(string) bool) http.Handler {
	h := &handler{eng: eng, cfg: cfg, now: opts.Now, log: opts.Logger, loginCheck: loginCheck, minProto: opts.MinProtocolVersion}
	if h.minProto <= 0 {
		h.minProto = protocol.MinSupportedVersion
	}
	if h.now == nil {
		h.now = time.Now
	}
	h.logins = ratelimit.New(ratelimit.Config{Now: h.now})
	if h.log == nil {
		h.log = slog.Default()
	}
	var err error
	if h.ui, err = webui.New(opts.UI, []byte(placeholderHTML)); err != nil {
		h.log.Error("ui: the build has no index.html; serving the placeholder", "err", err)
	}
	mux := http.NewServeMux()
	route := func(method, path string, fn http.HandlerFunc) {
		mux.HandleFunc(method+" "+path, fn)
		// The same path without a method catches every other method.
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Allow", allow(method))
			api.WriteError(w, api.CodeMethodNotAllowed, "use "+method, "")
		})
	}
	route(http.MethodPost, PathIngest, h.ingest(false))
	route(http.MethodPost, PathHeartbeat, h.ingest(true))
	route(http.MethodGet, "/api/v1/server", serverInfo)
	route(http.MethodPost, "/api/v1/auth/login", h.login)
	route(http.MethodPost, "/api/v1/auth/logout", h.logout)
	route(http.MethodGet, "/api/v1/me", h.me)
	route(http.MethodGet, "/api/v1/projects", h.admin(h.projects))
	route(http.MethodGet, "/api/v1/projects/{p}/issues", h.admin(h.issues))
	route(http.MethodGet, "/api/v1/projects/{p}/nodes", h.admin(h.nodes))
	route(http.MethodGet, "/api/v1/projects/{p}/nodes/{node}/metrics", h.admin(h.metrics))
	route(http.MethodGet, "/api/v1/projects/{p}/sources", h.admin(h.sources))
	route(http.MethodGet, "/api/v1/projects/{p}/sinks", h.admin(h.sinks))
	route(http.MethodGet, "/api/v1/homepage", h.homepage)
	route(http.MethodGet, "/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		api.WriteJSON(w, http.StatusOK, struct {
			Status string `json:"status"`
		}{"ok"})
	})
	ready := opts.Ready
	if ready == nil {
		ready = func(context.Context) error { return errors.New("no readiness check") }
	}
	// The host updater's health check (ADR 0010): the same contract as the
	// cloud's, 200 {"status":"ok"} or 503 {"status":"unavailable"}.
	mux.Handle("/readyz", api.NewReadiness(api.ReadyOK, ready, h.now))
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		api.WriteError(w, api.CodeNotFound, "not found", "")
	})
	mux.Handle("/", h.ui)
	return limitBodies(mux)
}

// allow lists the methods of a route: GET also serves HEAD.
func allow(method string) string {
	if method == http.MethodGet {
		return "GET, HEAD"
	}
	return method
}

// limitBodies caps every request body, sets the common headers and applies
// the CSRF rule: a state-changing request that carries the session cookie
// must be application/json (415 otherwise). Ingest and heartbeat ignore
// cookies, so the rule does not apply to them; they get one byte more than
// protocol.MaxBatchBytes, so protocol.DecodeBatch's own limit (and its
// ErrBatchTooLarge) decides.
func limitBodies(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		limit := int64(maxBodyBytes)
		if r.URL.Path == PathIngest || r.URL.Path == PathHeartbeat {
			limit = protocol.MaxBatchBytes + 1
		} else if _, err := r.Cookie(SessionCookie); err == nil && stateChanging(r.Method) && !requireJSON(w, r) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		next.ServeHTTP(w, r)
	})
}

// bearer extracts the token of "Authorization: Bearer <token>"; the scheme
// is case-insensitive (RFC 9110).
func bearer(r *http.Request) string {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

func unauthorized(w http.ResponseWriter, realm string) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="`+realm+`"`)
	api.WriteError(w, api.CodeUnauthorized, "missing or unknown bearer token or session", "")
}

// admin requires a live session cookie or the admin token.
func (h *handler) admin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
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
		next(w, r)
	}
}

func (h *handler) ingest(heartbeatOnly bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Authenticate before reading the body, so an unknown client never
		// makes the relay parse up to MaxBatchBytes.
		agent, ok := h.cfg.AuthenticateAgent(bearer(r))
		if !ok {
			unauthorized(w, "zeroaggro-ingest")
			return
		}
		if r.ContentLength > protocol.MaxBatchBytes {
			api.WriteError(w, api.CodeBatchTooLarge, protocol.ErrBatchTooLarge.Error(), "")
			return
		}
		batch, err := protocol.DecodeBatchWithRange(r.Body, h.minProto, protocol.Version)
		if errors.Is(err, protocol.ErrUpgradeRequired) {
			h.log.Debug("ingest: protocol version too old", "agent", agent.ID, "err", err)
			// The token authenticated agent, so the refusal is recorded for
			// it (ADR 0002 §8); the store bounds the writes, never creates
			// an agent and never touches liveness. A failure only loses the
			// record: the agent still gets its 426.
			if v, min, ok := protocol.RefusedVersion(err); ok {
				if err := h.eng.RecordRefusal(context.WithoutCancel(r.Context()), agent, v, min, h.now()); err != nil {
					h.log.Warn("ingest: could not record the protocol refusal", "agent", agent.ID, "err", err)
				}
			}
			api.WriteUpgradeRequired(w, err.Error(), h.minProto)
			return
		}
		if err != nil {
			code, msg, field := decodeError(err)
			if code == api.CodeUnavailable {
				// The body could not be read (a read timeout, a dropped
				// connection): transient per ADR 0002, so the agent retries.
				h.log.Debug("ingest body read failed", "agent", agent.ID, "err", err)
				unavailable(w)
				return
			}
			api.WriteError(w, code, msg, field)
			return
		}
		if heartbeatOnly && (len(batch.Snapshots) > 0 || len(batch.Metrics) > 0) {
			api.WriteError(w, api.CodeInvalidBatch,
				PathHeartbeat+" takes a heartbeat-only batch; send snapshots and metrics to "+PathIngest, "")
			return
		}
		now := h.now().UTC().Truncate(time.Microsecond)
		// A client that disconnects must not abort a batch half-way.
		res, err := h.eng.Ingest(context.WithoutCancel(r.Context()), agent, batch, now)
		if err != nil {
			var rej *engine.RejectError
			if errors.As(err, &rej) {
				api.WriteError(w, rej.Code, rej.Message, rej.Field)
				return
			}
			h.log.Error("ingest failed", "agent", agent.ID, "err", err)
			unavailable(w)
			return
		}
		if len(res.Dropped) > 0 || res.MetricsOutOfWindow > 0 {
			h.log.Debug("ingest dropped data", "agent", agent.ID, "disabled_sources", res.Dropped, "metrics_out_of_window", res.MetricsOutOfWindow)
		}
		api.WriteJSON(w, http.StatusOK, api.IngestAck{Accepted: true, ServerTime: now})
	}
}

// decodeError maps a protocol.DecodeBatch error other than
// protocol.ErrUpgradeRequired (426, answered by ingest) to its response.
// api.CodeUnavailable means the body could not be read, which is not the
// sender's fault.
func decodeError(err error) (api.ErrorCode, string, string) {
	var ve *protocol.ValidationError
	var mbe *http.MaxBytesError
	switch {
	case errors.Is(err, protocol.ErrBatchTooLarge), errors.As(err, &mbe):
		return api.CodeBatchTooLarge, protocol.ErrBatchTooLarge.Error(), ""
	case errors.Is(err, protocol.ErrUnsupportedVersion):
		return api.CodeUnsupportedVersion, err.Error(), "version"
	case errors.As(err, &ve):
		return api.CodeInvalidBatch, err.Error(), ve.Field
	case errors.Is(err, protocol.ErrInvalid):
		return api.CodeInvalidBatch, err.Error(), ""
	}
	return api.CodeUnavailable, "could not read the request body", ""
}

func (h *handler) projects(w http.ResponseWriter, _ *http.Request) {
	api.WriteJSON(w, http.StatusOK, h.eng.Projects())
}

func (h *handler) issues(w http.ResponseWriter, r *http.Request) {
	q, err := api.ParseIssueQuery(r.URL.Query().Get("status"), r.URL.Query().Get("limit"))
	if err != nil {
		api.WriteQueryError(w, err)
		return
	}
	res, err := h.eng.Issues(r.Context(), r.PathValue("p"), q)
	h.reply(w, r, res, err)
}

func (h *handler) nodes(w http.ResponseWriter, r *http.Request) {
	res, err := h.eng.Nodes(r.Context(), r.PathValue("p"))
	h.reply(w, r, res, err)
}

// metrics answers the base ranges, and explicit windows (from, to) of at
// most api.RawWindowSpan: the relay stores raw samples for a short retention
// (48h by default) and no rollups, so anything longer would be mostly empty.
// A longer one is 400 invalid_query like any other it does not support, and
// /projects advertises none.
func (h *handler) metrics(w http.ResponseWriter, r *http.Request) {
	q, err := api.ParseWindowQuery(r.URL.Query(), api.BaseRanges(), api.RawWindowSpan, h.now())
	if err != nil {
		api.WriteQueryError(w, err)
		return
	}
	res, err := h.eng.NodeMetrics(r.Context(), r.PathValue("p"), r.PathValue("node"), q)
	h.reply(w, r, res, err)
}

func (h *handler) sources(w http.ResponseWriter, r *http.Request) {
	res, err := h.eng.Sources(r.Context(), r.PathValue("p"))
	h.reply(w, r, res, err)
}

func (h *handler) sinks(w http.ResponseWriter, r *http.Request) {
	res, err := h.eng.Sinks(r.Context(), r.PathValue("p"))
	h.reply(w, r, res, err)
}

func (h *handler) homepage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.cfg.IsHomepageReader(bearer(r)) {
		kind, err := h.adminAuth(r)
		if err != nil {
			h.reply(w, r, nil, err)
			return
		}
		if kind != AuthSession {
			unauthorized(w, "zeroaggro-homepage")
			return
		}
	}
	limit, err := api.ParseHomepageLimit(r.URL.Query().Get("limit"))
	if err != nil {
		api.WriteQueryError(w, err)
		return
	}
	res, err := h.eng.Homepage(r.Context(), limit)
	h.reply(w, r, res, err)
}

// reply writes v, or the response for a read-method error.
func (h *handler) reply(w http.ResponseWriter, r *http.Request, v any, err error) {
	switch {
	case err == nil:
		api.WriteJSON(w, http.StatusOK, v)
	case errors.Is(err, engine.ErrNotFound):
		api.WriteError(w, api.CodeNotFound, "not found", "")
	case r.Context().Err() != nil:
		// The client went away; nobody reads the reply and nothing failed.
		h.log.Debug("read cancelled", "path", r.URL.Path, "err", err)
		unavailable(w)
	default:
		h.log.Error("read failed", "path", r.URL.Path, "err", err)
		unavailable(w)
	}
}

func unavailable(w http.ResponseWriter) {
	api.SetRetryAfter(w, RetryAfter)
	api.WriteError(w, api.CodeUnavailable, "temporarily unavailable, retry later", "")
}

// relayInfo is the fixed body of GET /api/v1/server.
var relayInfo = api.ServerInfo{Kind: api.ServerKindRelay, Login: api.LoginAdminToken, APIVersion: api.APIVersion}

// serverInfo answers GET /api/v1/server without auth: it reads no cookie or
// token and always returns relayInfo.
func serverInfo(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	api.WriteJSON(w, http.StatusOK, relayInfo)
}
