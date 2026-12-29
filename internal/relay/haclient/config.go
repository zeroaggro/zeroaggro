package haclient

import (
	"crypto/tls"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"unicode"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
)

// wsPath is the WebSocket API path below the configured URL.
const wsPath = "/api/websocket"

// InlineTokenFields are the field names of an inline access token. A
// relay config block that takes a Config rejects them by name before its
// strict decode, so the error says to use token_file or token_env (and
// never echoes the value).
var InlineTokenFields = []string{"token", "access_token"}

// Config is the connection part of a Home Assistant block in the relay
// config (strict JSON). The access token is a secret reference (token_file
// or token_env) that the config package resolves; pass the result to
// Compile.
type Config struct {
	URL               string `json:"url"`
	AllowInsecureHTTP bool   `json:"allow_insecure_http"`
	CAFile            string `json:"ca_file"`
	ServerName        string `json:"server_name"`
	TokenFile         string `json:"token_file"`
	TokenEnv          string `json:"token_env"`
}

// Settings is a compiled, validated connection to one Home Assistant
// instance. Build it with Config.Compile.
type Settings struct {
	origin    string // scheme://host[:port], for String
	wsURL     string // http(s)://host[:port]/prefix/api/websocket
	tlsConfig *tls.Config
	token     collector.Secret
}

// String, GoString, Format and LogValue print only the scheme and host:
// Go's fmt cannot reach the token's own redacting methods through an
// unexported field, so Settings must never be printed field by field.
// They have value receivers so a dereferenced Settings is covered too.
func (s Settings) String() string   { return "haclient.Settings{" + s.origin + "}" }
func (s Settings) GoString() string { return s.String() }
func (s Settings) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, s.String())
}
func (s Settings) LogValue() slog.Value { return slog.StringValue(s.String()) }

// Origin returns scheme://host[:port] of the configured URL (lowercase).
func (s *Settings) Origin() string { return s.origin }

// WebSocketURL returns the normalized URL of the WebSocket API (http or
// https scheme, lowercase host, no trailing slash, ending in
// /api/websocket). Two configs that reach the same API have the same
// WebSocketURL.
func (s *Settings) WebSocketURL() string { return s.wsURL }

// configErr names a field relative to the Home Assistant block.
func configErr(field, format string, args ...any) error {
	return fmt.Errorf("%s: %s", field, fmt.Sprintf(format, args...))
}

// Compile validates c and compiles it. token is the resolved token_file /
// token_env secret. Errors name the field relative to the block ("url",
// "ca_file", "server_name", "token") and never contain the token.
func (c Config) Compile(token collector.Secret) (*Settings, error) {
	s := &Settings{token: token}
	if err := s.compileURL(c); err != nil {
		return nil, err
	}
	if token == nil || token.IsZero() {
		return nil, configErr("token", "token_file or token_env is required")
	}
	return s, nil
}

// compileURL validates url, allow_insecure_http, ca_file and server_name.
func (s *Settings) compileURL(c Config) error {
	if strings.TrimSpace(c.URL) == "" {
		return configErr("url", "is required")
	}
	u, err := url.Parse(c.URL)
	if err != nil || strings.ContainsFunc(c.URL, unicode.IsSpace) || strings.ContainsFunc(c.URL, unicode.IsControl) {
		return configErr("url", "must be an absolute http(s) URL")
	}
	switch {
	case u.Scheme != "https" && u.Scheme != "http":
		return configErr("url", "scheme must be https (or http with allow_insecure_http)")
	case u.Opaque != "" || u.Host == "" || u.Hostname() == "":
		return configErr("url", "must be an absolute URL with a host")
	case u.User != nil:
		return configErr("url", "must not contain user info; the token comes from token_file or token_env")
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(c.URL, "#"):
		return configErr("url", "must not have a query or fragment")
	}
	if p := u.Port(); p != "" {
		var n int
		if _, err := fmt.Sscanf(p, "%d", &n); err != nil || n < 1 || n > 65535 || fmt.Sprint(n) != p {
			return configErr("url", "port must be in [1, 65535]")
		}
	}
	prefix := strings.TrimRight(u.EscapedPath(), "/")
	prefix = strings.TrimSuffix(prefix, wsPath)
	if strings.Contains("/"+prefix+"/", "/../") || strings.Contains("/"+prefix+"/", "/./") {
		return configErr("url", "path must not contain . or .. segments")
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Host)
	s.origin = scheme + "://" + host
	s.wsURL = s.origin + prefix + wsPath

	if scheme == "http" {
		if !c.AllowInsecureHTTP {
			return configErr("url", "http sends the token in cleartext; use https, or set allow_insecure_http to true")
		}
		if c.CAFile != "" {
			return configErr("ca_file", "is only valid with an https url")
		}
		if c.ServerName != "" {
			return configErr("server_name", "is only valid with an https url")
		}
		return nil
	}
	serverName := c.ServerName
	if serverName == "" {
		serverName = u.Hostname()
	}
	cfg, err := collector.TLSConfig(serverName, c.CAFile)
	if err != nil {
		return err
	}
	// The WebSocket upgrade is HTTP/1.1 only.
	cfg.NextProtos = []string{"http/1.1"}
	s.tlsConfig = cfg
	return nil
}
