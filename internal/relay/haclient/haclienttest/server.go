// Package haclienttest is a fake Home Assistant WebSocket API for tests of
// haclient and its users (the collector, the sink, the relay engine). It
// follows the documented protocol: auth_required, auth with the access
// token, then commands with ids counting up from 1, each answered by a
// result message. Its refusals and error messages echo the token, so a
// test that checks errors and logs for the token catches a leak.
//
// It is at least as strict as Home Assistant: every protocol violation by
// the client (a message before or instead of auth, auth after auth, a
// binary frame, a wrong, duplicate or missing id, an unknown command type,
// a call_service that Home Assistant's schema refuses) is recorded and
// fails the test when it ends, even if the test never asks for the
// commands. A test that sends such messages on purpose calls
// Server.AllowViolations and checks Server.Violations itself.
//
// Persistent notifications are stateful like Home Assistant's: a
// successful persistent_notification.create or dismiss changes
// Notifications, a persistent_notification/subscribe command gets the
// current set and every later change, and Restart loses them all.
//
// It is imported by tests only.
package haclienttest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector/collectortest"
	"github.com/zeroaggro/zeroaggro/internal/relay/haclient"
)

// Token is the access token the server accepts unless Behavior.Token says
// otherwise.
const Token = "eyJhbGciOiJIUzI1NiJ9.test-LongLived-T0ken.c2lnbmF0dXJl"

// KnownTypes are the command types the server knows without a script
// (Home Assistant answers them; unscripted ones get unknown_command here
// without counting as a violation). Any scripted type is known too.
var KnownTypes = []string{
	"get_config", "get_states", "get_services", "call_service", "ping",
	"subscribe_events", "unsubscribe_events", SubscribeNotifications,
	"config/entity_registry/list", "config/device_registry/list",
	"config/area_registry/list", "config/label_registry/list",
	"config/floor_registry/list", "repairs/list_issues",
}

// callServiceKeys are the keys Home Assistant's call_service schema
// allows (it refuses any other key with invalid_format).
var callServiceKeys = map[string]bool{
	"id": true, "type": true, "domain": true, "service": true,
	"service_data": true, "target": true, "return_response": true,
}

// Command is a command the server received.
type Command struct {
	ID   int    `json:"id"`
	Type string `json:"type"`
	// Domain, Service and ServiceData are set for call_service.
	Domain      string          `json:"domain"`
	Service     string          `json:"service"`
	ServiceData json.RawMessage `json:"service_data"`
	// Raw is the whole message.
	Raw json.RawMessage `json:"-"`
}

// Response is a handler's answer to a command. Exactly one way applies,
// checked in this order: Drop closes the TCP connection without an answer;
// Raw is sent as is ("%d" is replaced by the command id); Error sends an
// error result with this code (and a message that echoes the token);
// otherwise a successful result with Result.
type Response struct {
	Drop   bool
	Raw    string
	Error  string
	Result any
}

// Behavior scripts the server. Change it with Server.Update.
type Behavior struct {
	// Token is the accepted access token ("" means the package Token).
	Token string
	// UpgradeStatus answers the upgrade with this HTTP status instead (a
	// 3xx carries a Location header; the body echoes the token).
	UpgradeStatus int
	// Stall upgrades and then never sends anything.
	Stall bool
	// AuthReply, when set, is sent as is instead of auth_ok/auth_invalid.
	AuthReply string
	// EchoToken makes auth_invalid's message (and the close reason) echo
	// the received token.
	EchoToken bool
	// IgnoreClose stops reading after auth_ok: the server never answers
	// the client's close frame and keeps the TCP connection open until the
	// test ends (commands sent then get no answer either).
	IgnoreClose bool

	// Handlers answer commands by type; they run under no lock and may be
	// called concurrently by parallel connections.
	Handlers map[string]func(Command) Response
	// Results answers commands by type with a successful result.
	Results map[string]any
	// Errors answers commands by type with an error result of this code.
	Errors map[string]string
	// Reply answers commands by type with this raw text, sent as is ("%d"
	// is replaced by the id; "" sends an empty message).
	Reply map[string]string
	// Drop closes the TCP connection instead of answering this command
	// type.
	Drop string
	// ServiceErrors answers call_service for "domain.service" with an
	// error result of this code; other services succeed.
	ServiceErrors map[string]string
	// LoseReply runs call_service for these "domain.service" names and then
	// closes the TCP connection instead of answering, so the client cannot
	// know whether the call took effect.
	LoseReply map[string]bool
}

// Server is a fake Home Assistant. Commands without an answer get the
// error code unknown_command, like Home Assistant. call_service succeeds
// unless ServiceErrors (or a handler, Errors, Reply or Drop for
// "call_service") says otherwise.
type Server struct {
	t   testing.TB
	srv *httptest.Server
	// CA signed the server certificate (nil for plain HTTP).
	CA *collectortest.CA

	// ctx ends every connection when the test ends; wg counts them.
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu       sync.Mutex
	b        Behavior
	commands []Command
	failures []string // protocol violations by the client
	allow    bool     // AllowViolations was called

	notifications notifications
}

// New starts a server over TLS (with a test CA) or plain HTTP. It answers
// get_config with a RUNNING Home Assistant until Results["get_config"] is
// changed. The server stops at the end of the test, and the test fails if
// the client violated the protocol (see AllowViolations).
func New(t testing.TB, useTLS bool) *Server {
	t.Helper()
	s := &Server{t: t}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.b.Results = map[string]any{
		"get_config": map[string]any{"state": "RUNNING", "version": "2026.12.0", "components": []any{}},
	}
	s.srv = httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	if useTLS {
		s.CA = collectortest.NewCA(t)
		s.srv.TLS = s.CA.ServerTLS()
		s.srv.StartTLS()
	} else {
		s.srv.Start()
	}
	t.Cleanup(func() {
		s.cancel()
		s.srv.Close()
		s.wg.Wait() // every violation is recorded now
		s.mu.Lock()
		defer s.mu.Unlock()
		if len(s.failures) > 0 && !s.allow {
			t.Errorf("haclienttest: client protocol violations: %q", s.failures)
		}
	})
	return s
}

// AllowViolations stops protocol violations from failing the test, for a
// test that sends invalid messages on purpose (check them with
// Violations).
func (s *Server) AllowViolations() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.allow = true
}

// Violations returns the client's protocol violations so far.
func (s *Server) Violations() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.failures...)
}

// URL returns the server's base URL (the url of a config).
func (s *Server) URL() string { return s.srv.URL }

// Config returns a connection config for the server: the CA pinned over
// TLS, allow_insecure_http over plain HTTP.
func (s *Server) Config() haclient.Config {
	c := haclient.Config{URL: s.URL()}
	if s.CA != nil {
		c.CAFile = s.CA.File
	} else {
		c.AllowInsecureHTTP = true
	}
	return c
}

// Update changes the behavior under the server's lock. Nil maps are
// created first, so fn can assign to them.
func (s *Server) Update(fn func(b *Behavior)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.b.Handlers == nil {
		s.b.Handlers = map[string]func(Command) Response{}
	}
	if s.b.Results == nil {
		s.b.Results = map[string]any{}
	}
	if s.b.Errors == nil {
		s.b.Errors = map[string]string{}
	}
	if s.b.Reply == nil {
		s.b.Reply = map[string]string{}
	}
	if s.b.ServiceErrors == nil {
		s.b.ServiceErrors = map[string]string{}
	}
	if s.b.LoseReply == nil {
		s.b.LoseReply = map[string]bool{}
	}
	fn(&s.b)
}

// Commands returns the commands received so far, in order (invalid ones
// included), and fails the test at once if the client violated the
// protocol (unless AllowViolations was called).
func (s *Server) Commands() []Command {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.failures) > 0 && !s.allow {
		s.t.Errorf("haclienttest: client protocol violations: %q", s.failures)
	}
	return append([]Command(nil), s.commands...)
}

// Types returns the types of Commands.
func (s *Server) Types() []string {
	var out []string
	for _, c := range s.Commands() {
		out = append(out, c.Type)
	}
	return out
}

// ServiceCalls returns the call_service commands received so far.
func (s *Server) ServiceCalls() []Command {
	var out []Command
	for _, c := range s.Commands() {
		if c.Type == "call_service" {
			out = append(out, c)
		}
	}
	return out
}

func (s *Server) fail(format string, args ...any) {
	s.mu.Lock()
	s.failures = append(s.failures, fmt.Sprintf(format, args...))
	s.mu.Unlock()
}

// snapshot copies the behavior for one connection step.
func (s *Server) snapshot() Behavior {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.b
	b.Handlers = maps.Clone(s.b.Handlers)
	b.Results = maps.Clone(s.b.Results)
	b.Errors = maps.Clone(s.b.Errors)
	b.Reply = maps.Clone(s.b.Reply)
	b.ServiceErrors = maps.Clone(s.b.ServiceErrors)
	b.LoseReply = maps.Clone(s.b.LoseReply)
	if b.Token == "" {
		b.Token = Token
	}
	return b
}

// known reports whether the server knows the command type typ.
func known(b Behavior, typ string) bool {
	for _, k := range KnownTypes {
		if k == typ {
			return true
		}
	}
	_, h := b.Handlers[typ]
	_, r := b.Results[typ]
	_, e := b.Errors[typ]
	_, p := b.Reply[typ]
	return h || r || e || p || b.Drop == typ
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.wg.Add(1)
	defer s.wg.Done()
	b := s.snapshot()
	if r.URL.Path != "/api/websocket" {
		http.NotFound(w, r)
		return
	}
	if b.UpgradeStatus != 0 {
		if b.UpgradeStatus >= 300 && b.UpgradeStatus < 400 {
			w.Header().Set("Location", "/elsewhere")
		}
		http.Error(w, "upstream says "+b.Token, b.UpgradeStatus)
		return
	}
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	defer s.notifications.join(c)()
	c.SetReadLimit(1 << 20)
	ctx := s.ctx
	if b.Stall {
		_, _, _ = c.Read(ctx) // until the client gives up
		return
	}
	send := func(v any) bool {
		data, _ := json.Marshal(v)
		return c.Write(ctx, websocket.MessageText, data) == nil
	}
	// read reads one text message; a binary frame is a violation.
	read := func(stage string) ([]byte, bool) {
		typ, data, err := c.Read(ctx)
		if err != nil {
			return nil, false
		}
		if typ != websocket.MessageText {
			s.fail("%s: binary frame", stage)
		}
		return data, true
	}
	if !send(map[string]any{"type": "auth_required", "ha_version": "2026.12.0"}) {
		return
	}
	data, ok := read("auth")
	if !ok {
		return
	}
	token, ok := s.checkAuth(data)
	if !ok {
		// Home Assistant answers a malformed auth message like this.
		send(map[string]any{"type": "auth_invalid", "message": "Auth message incorrectly formatted"})
		_ = c.Close(websocket.StatusPolicyViolation, "")
		return
	}
	switch {
	case b.AuthReply != "":
		_ = c.Write(ctx, websocket.MessageText, []byte(b.AuthReply))
		if token != b.Token {
			return
		}
	case token != b.Token:
		msg := "Invalid access token or password"
		if b.EchoToken {
			msg += ": " + token
		}
		send(map[string]any{"type": "auth_invalid", "message": msg})
		_ = c.Close(websocket.StatusPolicyViolation, msg)
		return
	default:
		if !send(map[string]any{"type": "auth_ok", "ha_version": "2026.12.0"}) {
			return
		}
	}
	if b.IgnoreClose {
		<-ctx.Done()
		return
	}
	for lastID := 0; ; {
		data, ok := read("command")
		if !ok {
			return
		}
		cmd, errCode := s.parseCommand(data, &lastID)
		if errCode != "" {
			id := any(nil)
			if cmd.ID != 0 {
				id = cmd.ID
			}
			send(map[string]any{"id": id, "type": "result", "success": false,
				"error": map[string]any{"code": errCode, "message": "Message incorrectly formatted: " + b.Token}})
			continue
		}
		b := s.snapshot()
		if !known(b, cmd.Type) {
			s.fail("command %d: unknown command type %q", cmd.ID, cmd.Type)
		}
		if raw, ok := b.Reply[cmd.Type]; ok && b.Drop != cmd.Type {
			_ = c.Write(ctx, websocket.MessageText, []byte(strings.ReplaceAll(raw, "%d", jsonInt(cmd.ID))))
			continue
		}
		resp := s.answer(b, cmd)
		if cmd.Type == SubscribeNotifications && !resp.Drop && resp.Raw == "" && resp.Error == "" {
			s.notifications.subscribe(ctx, c, cmd.ID)
			continue
		}
		switch {
		case resp.Drop:
			return
		case resp.Raw != "":
			_ = c.Write(ctx, websocket.MessageText, []byte(strings.ReplaceAll(resp.Raw, "%d", jsonInt(cmd.ID))))
		case resp.Error != "":
			send(map[string]any{"id": cmd.ID, "type": "result", "success": false,
				"error": map[string]any{"code": resp.Error, "message": "Failed: " + b.Token}})
		default:
			send(map[string]any{"id": cmd.ID, "type": "result", "success": true, "result": resp.Result})
		}
	}
}

// checkAuth checks the first client message: exactly {"type":"auth",
// "access_token":"..."}, like Home Assistant's auth schema.
func (s *Server) checkAuth(data []byte) (token string, ok bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(data, &m) != nil || m == nil {
		s.fail("auth: not a JSON object: %s", data)
		return "", false
	}
	var typ string
	if json.Unmarshal(m["type"], &typ) != nil || typ != "auth" {
		s.fail("auth: message before auth: %s", data)
		return "", false
	}
	for k := range m {
		if k != "type" && k != "access_token" {
			s.fail("auth: unknown key %q", k)
			return "", false
		}
	}
	if json.Unmarshal(m["access_token"], &token) != nil || token == "" {
		s.fail("auth: access_token missing or not a string")
		return "", false
	}
	return token, true
}

// parseCommand decodes and checks one command after auth. It records the
// command (valid or not) and every violation. A non-empty errCode is the
// error result Home Assistant answers instead of running the command.
func (s *Server) parseCommand(data []byte, lastID *int) (cmd Command, errCode string) {
	cmd.Raw = append(json.RawMessage(nil), data...)
	defer func() {
		s.mu.Lock()
		s.commands = append(s.commands, cmd)
		s.mu.Unlock()
	}()
	var m map[string]json.RawMessage
	if json.Unmarshal(data, &m) != nil || m == nil {
		s.fail("command: not a JSON object: %s", data)
		return cmd, "invalid_format"
	}
	var id int
	idOK := json.Unmarshal(m["id"], &id) == nil && id > 0
	typOK := json.Unmarshal(m["type"], &cmd.Type) == nil && cmd.Type != ""
	if idOK {
		cmd.ID = id
	}
	switch {
	case !idOK || !typOK:
		s.fail("command: id or type missing or invalid: %s", data)
		return cmd, "invalid_format"
	case cmd.Type == "auth":
		s.fail("command %d: auth after auth", id)
		return cmd, "invalid_format"
	case id <= *lastID:
		s.fail("command %d: id not increasing (last %d)", id, *lastID)
		return cmd, "id_reuse"
	case id != *lastID+1:
		s.fail("command %d: id skips (last %d)", id, *lastID)
	}
	*lastID = id
	if cmd.Type == "call_service" {
		if reason := checkCallService(m, &cmd); reason != "" {
			s.fail("command %d: call_service %s", id, reason)
			return cmd, "invalid_format"
		}
	}
	return cmd, ""
}

// checkCallService checks a call_service against Home Assistant's schema
// and fills in cmd's service fields. It returns why HA would refuse it.
func checkCallService(m map[string]json.RawMessage, cmd *Command) string {
	for k := range m {
		if !callServiceKeys[k] {
			return fmt.Sprintf("has unknown key %q", k)
		}
	}
	if json.Unmarshal(m["domain"], &cmd.Domain) != nil || cmd.Domain == "" {
		return "domain missing, empty or not a string"
	}
	if json.Unmarshal(m["service"], &cmd.Service) != nil || cmd.Service == "" {
		return "service missing, empty or not a string"
	}
	if raw, ok := m["service_data"]; ok {
		cmd.ServiceData = raw
		if !isObject(raw) {
			return "service_data is not a JSON object"
		}
	}
	if raw, ok := m["target"]; ok && !isObject(raw) {
		return "target is not a JSON object"
	}
	if raw, ok := m["return_response"]; ok {
		var b bool
		if json.Unmarshal(raw, &b) != nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return "return_response is not a boolean"
		}
	}
	return ""
}

// isObject reports whether raw is a JSON object (not null).
func isObject(raw json.RawMessage) bool {
	var o map[string]json.RawMessage
	return json.Unmarshal(raw, &o) == nil && o != nil
}

// answer picks the response to cmd.
func (s *Server) answer(b Behavior, cmd Command) Response {
	if b.Drop == cmd.Type {
		return Response{Drop: true}
	}
	if h, ok := b.Handlers[cmd.Type]; ok {
		return h(cmd)
	}
	if code, ok := b.Errors[cmd.Type]; ok {
		return Response{Error: code}
	}
	if cmd.Type == "call_service" {
		if code, ok := b.ServiceErrors[cmd.Domain+"."+cmd.Service]; ok {
			return Response{Error: code}
		}
		s.notifications.serviceCalled(s.ctx, cmd)
		if b.LoseReply[cmd.Domain+"."+cmd.Service] {
			return Response{Drop: true}
		}
		return Response{Result: map[string]any{"context": map[string]any{"id": "01JTEST", "parent_id": nil, "user_id": nil}, "response": nil}}
	}
	if res, ok := b.Results[cmd.Type]; ok {
		return Response{Result: res}
	}
	if cmd.Type == SubscribeNotifications {
		return Response{}
	}
	return Response{Error: "unknown_command"}
}

func jsonInt(i int) string { b, _ := json.Marshal(i); return string(b) }
