// Package haclient is the relay's one Home Assistant WebSocket API client,
// shared by the Home Assistant collector (hacoll) and the Home Assistant
// sink (issue #147). The long-lived access token never leaves the relay.
//
//   - Config / Settings: url, allow_insecure_http, ca_file, server_name and
//     the resolved token_file | token_env secret, validated once.
//   - Client.Do: one short-lived connection per call: dial
//     <url>/api/websocket (https with certificate verification, or http
//     only with allow_insecure_http; no proxy, no redirects, no connection
//     reuse), authenticate, run fn, close.
//   - Client.WatchNotifications: one long-lived connection that follows the
//     persistent notifications (notifications.go).
//   - Conn: Command (a read-only command such as get_states), CallService
//     and CheckRunning (get_config: the instance has started).
//
// Every failure is an *Error with a Kind; its text never holds the token
// or text from Home Assistant (only HTTP status codes and short error
// codes).
package haclient

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// MaxMessageBytes bounds one WebSocket message from Home Assistant (the
// library's default of 32 KiB is far too small for get_states).
const MaxMessageBytes = 16 << 20

// closeTimeout bounds the wait for the close handshake after a successful
// call, so a server that stops answering does not hold the result. The
// library ends the handshake on its own within 10 s.
const closeTimeout = 2 * time.Second

// Client connects to the Home Assistant instance of one Settings. It is
// safe for concurrent use; every Do opens its own connection.
type Client struct {
	s    *Settings
	http *http.Client
	// pingEvery and pingTimeout find a dead long-lived connection.
	pingEvery, pingTimeout time.Duration
}

// New returns a client for s.
func New(s *Settings) *Client {
	return &Client{s: s, http: newHTTPClient(s.tlsConfig), pingEvery: 30 * time.Second, pingTimeout: 10 * time.Second}
}

// String, GoString and Format print only the origin (the Settings field
// holds the token).
func (c *Client) String() string   { return "haclient.Client{" + c.s.origin + "}" }
func (c *Client) GoString() string { return c.String() }
func (c *Client) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, c.String())
}

// newHTTPClient returns the client of the WebSocket upgrade: the TLS
// config (nil for http), no proxy, no redirects, no connection reuse.
// Timeouts come from the ctx of Do.
func newHTTPClient(tlsConfig *tls.Config) *http.Client {
	tr := &http.Transport{
		DialContext:       (&net.Dialer{}).DialContext,
		DisableKeepAlives: true,
	}
	if tlsConfig != nil {
		tr.TLSClientConfig = tlsConfig.Clone()
	}
	return &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Do dials the WebSocket API, authenticates, and runs fn on the
// connection. It closes the connection afterwards: with a close handshake
// (bounded to a few seconds) when fn succeeded and ctx is live, else at
// once. It returns fn's error unchanged, or an *Error from connecting.
// fn must not keep conn.
func (c *Client) Do(ctx context.Context, fn func(conn *Conn) error) error {
	conn, err := c.connect(ctx)
	if err != nil {
		return err
	}
	if err := fn(conn); err != nil {
		_ = conn.c.CloseNow()
		return err
	}
	conn.close(ctx)
	return nil
}

// Conn is an authenticated WebSocket API connection. Commands run one
// after another (ids from 1); a Conn is not safe for concurrent use.
type Conn struct {
	c      *websocket.Conn
	lastID int
}

// connect dials the WebSocket API and authenticates.
func (c *Client) connect(ctx context.Context) (*Conn, error) {
	ws, resp, err := websocket.Dial(ctx, c.s.wsURL, &websocket.DialOptions{HTTPClient: c.http})
	if err != nil {
		return nil, dialErr(ctx, c.s.origin, resp, err)
	}
	ws.SetReadLimit(MaxMessageBytes)
	conn := &Conn{c: ws}
	if err := conn.auth(ctx, c.s.token.Reveal()); err != nil {
		_ = ws.CloseNow()
		return nil, err
	}
	return conn, nil
}

// envelope is any message from Home Assistant. Its free-text fields
// ("message", error.message) are never decoded: they may echo what the
// client sent and must not reach logs.
type envelope struct {
	ID      *int            `json:"id"`
	Type    string          `json:"type"`
	Success *bool           `json:"success"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code string `json:"code"`
	} `json:"error"`
	Event json.RawMessage `json:"event"`
}

func (w *Conn) auth(ctx context.Context, token string) error {
	const stage = "authenticate"
	env, err := w.read(ctx, stage)
	if err != nil {
		return err
	}
	if env.Type != "auth_required" {
		return newErr(KindProtocol, stage, nil, "%s: expected auth_required, got message type %s", stage, safeCode(env.Type))
	}
	msg, err := json.Marshal(struct {
		Type        string `json:"type"`
		AccessToken string `json:"access_token"`
	}{"auth", token})
	if err != nil {
		return localErr(KindProtocol, stage, "%s: encode request", stage)
	}
	if err := w.c.Write(ctx, websocket.MessageText, msg); err != nil {
		return connErr(ctx, stage, err)
	}
	if env, err = w.read(ctx, stage); err != nil {
		return err
	}
	switch env.Type {
	case "auth_ok":
		return nil
	case "auth_invalid":
		return newErr(KindAuth, stage, nil, "%s: Home Assistant refused the access token (auth_invalid)", stage)
	}
	return newErr(KindProtocol, stage, nil, "%s: expected auth_ok, got message type %s", stage, safeCode(env.Type))
}

// Command sends {"id":N,"type":typ} and decodes the result into out. typ
// must be a constant command type (it appears in error texts).
func (w *Conn) Command(ctx context.Context, typ string, out any) error {
	env, err := w.roundTrip(ctx, typ, func(id int) any {
		return struct {
			ID   int    `json:"id"`
			Type string `json:"type"`
		}{id, typ}
	})
	if err != nil {
		return err
	}
	if len(env.Result) == 0 || string(env.Result) == "null" {
		return newErr(KindProtocol, typ, nil, "%s: reply has no result", typ)
	}
	if err := json.Unmarshal(env.Result, out); err != nil {
		return newErr(KindProtocol, typ, nil, "%s: result is not in the expected format", typ)
	}
	return nil
}

// serviceNameRe is the alphabet of Home Assistant domains and services.
// 255 is Home Assistant's bound for an entity id; service names such as
// notify.mobile_app_<device name> can be long.
var serviceNameRe = regexp.MustCompile(`^[a-z0-9_]{1,255}$`)

// CallService calls domain.service with data as service_data (a typed
// struct the caller marshals; nil sends none) and waits for its result.
// The result's content is ignored. Data that does not marshal to a JSON
// object (a typed nil pointer or nil map gives null, a slice an array) is
// refused locally as KindRejected: Home Assistant would refuse it with
// invalid_format, and the caller could not tell its own bug from that.
func (w *Conn) CallService(ctx context.Context, domain, service string, data any) error {
	const stage = "call_service"
	if !serviceNameRe.MatchString(domain) || !serviceNameRe.MatchString(service) {
		return localErr(KindRejected, stage, "%s: invalid service name", stage)
	}
	var raw json.RawMessage
	if data != nil {
		b, err := json.Marshal(data)
		if err != nil {
			return localErr(KindProtocol, stage, "%s: encode service data", stage)
		}
		if len(b) == 0 || b[0] != '{' {
			return localErr(KindRejected, stage, "%s: service data must be a JSON object", stage)
		}
		raw = b
	}
	_, err := w.roundTrip(ctx, stage, func(id int) any {
		return struct {
			ID          int             `json:"id"`
			Type        string          `json:"type"`
			Domain      string          `json:"domain"`
			Service     string          `json:"service"`
			ServiceData json.RawMessage `json:"service_data,omitempty"`
		}{id, stage, domain, service, raw}
	})
	return err
}

// haRunning is get_config's state once Home Assistant has started.
const haRunning = "RUNNING"

// CheckRunning fails as KindUnreachable unless Home Assistant has started:
// while it starts (or stops), integrations that have not loaded show
// restored "unavailable" placeholders or are missing, and their services
// do not exist yet. Recovery mode and safe mode reach RUNNING with
// (custom) integrations not loaded, so they fail too. Older versions send
// no state; they count as running.
func (w *Conn) CheckRunning(ctx context.Context) error {
	const stage = "get_config"
	var cfg struct {
		State        LooseString `json:"state"`
		RecoveryMode bool        `json:"recovery_mode"`
		SafeMode     bool        `json:"safe_mode"`
	}
	if err := w.Command(ctx, stage, &cfg); err != nil {
		return err
	}
	switch {
	case cfg.State != "" && cfg.State != haRunning:
		return newErr(KindUnreachable, stage, nil, "home assistant is not running yet (state %s)",
			safeCode(strings.ToLower(string(cfg.State))))
	case cfg.RecoveryMode:
		return newErr(KindUnreachable, stage, nil, "home assistant runs in recovery mode")
	case cfg.SafeMode:
		return newErr(KindUnreachable, stage, nil, "home assistant runs in safe mode")
	}
	return nil
}

// roundTrip sends the request req(id) with the next id and reads its
// successful result envelope.
func (w *Conn) roundTrip(ctx context.Context, stage string, req func(id int) any) (*envelope, error) {
	w.lastID++
	id := w.lastID
	msg, err := json.Marshal(req(id))
	if err != nil {
		return nil, localErr(KindProtocol, stage, "%s: encode request", stage)
	}
	if err := w.c.Write(ctx, websocket.MessageText, msg); err != nil {
		return nil, connErr(ctx, stage, err)
	}
	env, err := w.read(ctx, stage)
	if err != nil {
		return nil, err
	}
	if env.Type != "result" || env.ID == nil || *env.ID != id || env.Success == nil {
		return nil, newErr(KindProtocol, stage, nil, "%s: unexpected reply (message type %s)", stage, safeCode(env.Type))
	}
	if !*env.Success {
		code := "invalid"
		if env.Error != nil {
			code = safeCode(env.Error.Code)
		}
		return nil, resultErr(stage, code)
	}
	return env, nil
}

// read reads one JSON text message.
func (w *Conn) read(ctx context.Context, stage string) (*envelope, error) {
	typ, data, err := w.c.Read(ctx)
	if err != nil {
		return nil, connErr(ctx, stage, err)
	}
	if typ != websocket.MessageText {
		return nil, newErr(KindProtocol, stage, nil, "%s: unexpected binary message", stage)
	}
	var env envelope
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, newErr(KindProtocol, stage, nil, "%s: message is not a JSON object", stage)
	}
	return &env, nil
}

// close ends the connection: with a close handshake (bounded by
// closeTimeout) while ctx is live, else at once.
func (w *Conn) close(ctx context.Context) {
	if ctx.Err() != nil {
		_ = w.c.CloseNow()
		return
	}
	done := make(chan struct{})
	go func() {
		_ = w.c.Close(websocket.StatusNormalClosure, "")
		close(done)
	}()
	t := time.NewTimer(closeTimeout)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	case <-ctx.Done():
	}
}

// LooseString is a JSON string; null or a non-string value decodes as "".
// Home Assistant sends more fields and odder values than its docs say:
// LooseString fields keep one odd attribute from failing a whole read.
type LooseString string

func (l *LooseString) UnmarshalJSON(b []byte) error {
	if len(b) == 0 || b[0] != '"' {
		*l = ""
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	*l = LooseString(s)
	return nil
}
