package matrix

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxTokenLen bounds an access token. Synapse ("syt_…") and MAS ("mat_…")
// tokens are well under 100 characters.
const maxTokenLen = 4096

// maxEventIDLen is the spec's limit on an event ID, in bytes.
const maxEventIDLen = 255

// maxRoomIDLen is the spec's limit on a room ID, in bytes.
const maxRoomIDLen = 255

// roomIDPattern is a room ID: "!" + opaque local part, then ":" + server
// name. Rooms of room version 12 and later have no server part: their ID is
// "!" + the unpadded URL-safe base64 hash of the create event.
var roomIDPattern = regexp.MustCompile(`^![^:\s]{1,255}(:[^\s]{1,255})?$`)

// Config says where a Sink posts: one room on one homeserver, as one user.
// Its String, GoString, MarshalJSON and LogValue hide the access token, so
// printing, JSON-encoding or logging a Config never leaks it.
type Config struct {
	// HomeserverURL is the client-server API base, e.g.
	// https://matrix.example.org or https://example.org/matrix behind a
	// reverse proxy. It is used as given: no .well-known discovery.
	HomeserverURL string
	// RoomID is the room's ID ("!opaque:server", or "!hash" from room
	// version 12 on); aliases ("#name:server") are refused.
	RoomID string
	// AccessToken is the posting user's access token, sent as
	// "Authorization: Bearer <token>".
	AccessToken string
}

func (c Config) String() string {
	return "matrix room " + c.RoomID + " on " + c.HomeserverURL
}

// GoString hides the token from %#v as well.
func (c Config) GoString() string { return c.String() }

// redactedToken stands in for the access token in JSON and logs.
const redactedToken = "[redacted]"

// MarshalJSON encodes c with the access token redacted.
func (c Config) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		HomeserverURL string `json:"homeserver_url"`
		RoomID        string `json:"room_id"`
		AccessToken   string `json:"access_token"`
	}{c.HomeserverURL, c.RoomID, redactedToken})
}

// LogValue implements slog.LogValuer: the access token is redacted.
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("homeserver_url", c.HomeserverURL),
		slog.String("room_id", c.RoomID),
		slog.String("access_token", redactedToken),
	)
}

// Validate checks cfg. A plain-http homeserver is accepted only if
// allowPlainHTTP is set (see Options.AllowPlainHTTP). Its errors never
// contain the access token.
func (cfg Config) Validate(allowPlainHTTP bool) error {
	if _, err := parseHomeserverURL(cfg.HomeserverURL, allowPlainHTTP); err != nil {
		return err
	}
	if err := ValidateRoomID(cfg.RoomID); err != nil {
		return err
	}
	if !validToken(cfg.AccessToken) {
		return errors.New("matrix: access token is missing or malformed")
	}
	return nil
}

// ValidateRoomID returns an error unless id is a room ID of at most 255
// bytes ("!opaque:server", or "!hash" from room version 12 on). A room
// alias gets its own error, because it is the most likely mistake.
func ValidateRoomID(id string) error {
	if strings.HasPrefix(id, "#") {
		return errors.New("matrix: room aliases (#name:server) are not supported; use the room ID (!…) from the room's settings")
	}
	if len(id) > maxRoomIDLen || !utf8.ValidString(id) || hasSpaceOrControl(id) || !roomIDPattern.MatchString(id) {
		return errors.New("matrix: room ID must look like !opaque:server or !hash, at most 255 bytes")
	}
	return nil
}

// ValidateHomeserverURL returns an error unless raw can serve as
// Config.HomeserverURL: https (http only if allowPlainHTTP), a host, an
// optional path prefix without escapes, and no user info, query or
// fragment.
func ValidateHomeserverURL(raw string, allowPlainHTTP bool) error {
	_, err := parseHomeserverURL(raw, allowPlainHTTP)
	return err
}

// parseHomeserverURL returns raw's canonical base without trailing slashes.
func parseHomeserverURL(raw string, allowPlainHTTP bool) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") ||
		u.RawPath != "" || hasSpaceOrControl(raw) || strings.Contains(raw, "\\") {
		return "", errors.New("matrix: homeserver URL must be an absolute URL with a host and no user info, query or fragment")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !allowPlainHTTP {
			return "", errors.New("matrix: homeserver URL must use https")
		}
	default:
		return "", errors.New("matrix: homeserver URL must use https")
	}
	return u.Scheme + "://" + u.Host + strings.TrimRight(u.Path, "/"), nil
}

// validToken accepts 1 to maxTokenLen bytes of printable ASCII without
// spaces, so the token is a valid header value.
func validToken(s string) bool {
	if len(s) < 1 || len(s) > maxTokenLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] <= ' ' || s[i] > '~' {
			return false
		}
	}
	return true
}

// validEventID accepts "$" + 1 to 254 more bytes of valid UTF-8 without
// whitespace or control characters.
func validEventID(s string) bool {
	return len(s) >= 2 && len(s) <= maxEventIDLen && s[0] == '$' &&
		utf8.ValidString(s) && !hasSpaceOrControl(s)
}

// hasSpaceOrControl reports whether s holds a whitespace or control
// character (Unicode's definitions, not only ASCII).
func hasSpaceOrControl(s string) bool {
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return true
		}
	}
	return false
}
