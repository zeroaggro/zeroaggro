package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
)

// DefaultBaseURL is the Telegram Bot API endpoint.
const DefaultBaseURL = "https://api.telegram.org"

// defaultTimeout bounds each Bot API request when the caller supplies no
// http.Client.
const defaultTimeout = 10 * time.Second

// maxResponseBytes caps how much of a Bot API response is read.
const maxResponseBytes = 1 << 20

// ClientConfig configures a Client.
type ClientConfig struct {
	// BotToken is the token from @BotFather. Required.
	BotToken string
	// BaseURL is the Bot API endpoint; DefaultBaseURL if empty.
	BaseURL string
	// HTTPClient sends the requests; a client with a 10s timeout if nil.
	HTTPClient *http.Client
}

// Client calls the Telegram Bot API. It is safe for concurrent use.
type Client struct {
	token string
	base  string
	http  *http.Client
}

// NewClient returns a Client for cfg. It rejects an empty or malformed token
// and an invalid base URL. Errors never contain the token.
func NewClient(cfg ClientConfig) (*Client, error) {
	if cfg.BotToken == "" {
		return nil, errors.New("telegram: bot token is required")
	}
	if !validToken(cfg.BotToken) {
		return nil, errors.New("telegram: bot token contains invalid characters")
	}
	base := cfg.BaseURL
	if base == "" {
		base = DefaultBaseURL
	}
	if err := ValidateBaseURL(base); err != nil {
		return nil, err
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: defaultTimeout}
	}
	return &Client{token: cfg.BotToken, base: strings.TrimRight(base, "/"), http: hc}, nil
}

// ValidateBaseURL returns an error unless s can serve as
// ClientConfig.BaseURL: an absolute http(s) URL with a host and an optional
// path, and no user info, query or fragment. The client appends
// "/bot<token>/<method>" to it, so a query or fragment would swallow the
// method or carry the token into the query string. Configs check an override
// with it at load time, so a typo fails startup instead of every delivery.
func ValidateBaseURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(s, "#") {
		return errors.New("telegram: base URL must be an absolute http(s) URL without user info, query or fragment")
	}
	return nil
}

// validToken accepts the characters Telegram tokens use ("123456:ABC-def_"),
// so the token can sit in a URL path without escaping.
func validToken(s string) bool {
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == ':' || r == '_' || r == '-':
		default:
			return false
		}
	}
	return true
}

// APIError is a failed Bot API call. Its message never contains the bot
// token or the request URL.
type APIError struct {
	// Method is the Bot API method, e.g. "sendMessage".
	Method string
	// StatusCode is the HTTP status code.
	StatusCode int
	// ErrorCode is Telegram's error_code (0 if the body was not a Bot API
	// response).
	ErrorCode int
	// Description is Telegram's description.
	Description string
	// RetryAfter is Telegram's flood-control delay (parameters.retry_after);
	// zero if none.
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	code := e.ErrorCode
	if code == 0 {
		code = e.StatusCode
	}
	s := fmt.Sprintf("telegram: %s: %d %s", e.Method, code, e.Description)
	if e.RetryAfter > 0 {
		s += fmt.Sprintf(" (retry after %s)", e.RetryAfter)
	}
	return s
}

// Temporary reports whether a retry may succeed: flood control (429), a
// server error (5xx), or a response that is not a genuine Bot API error
// (ErrorCode 0, e.g. an HTML page or "{}" from a proxy). Only a reply in
// which Telegram itself refused the call is permanent; for anything else the
// call's outcome is unknown.
func (e *APIError) Temporary() bool {
	return e.ErrorCode == 0 ||
		e.StatusCode == http.StatusTooManyRequests || e.ErrorCode == http.StatusTooManyRequests ||
		e.StatusCode >= 500 || e.ErrorCode >= 500
}

// The methods below classify an *APIError for the shared sink helpers
// (sink.IsPermanent, sink.IsUnavailable, sink.IsRateLimited,
// sink.RetryAfter, sink.IsTargetGone). Only a reply in which Telegram
// itself refused the call is permanent; transport failures (redactedError)
// are unavailable; everything else (a local error, a cancellation, an
// invalid message ID) stays unclassified. sink.ErrInvalidMessageID is a
// separate condition; check it with errors.Is.

// IsPermanent reports whether Telegram itself refused the call (not
// Temporary, e.g. 400 chat not found, 401 revoked token, 403 bot kicked).
func (e *APIError) IsPermanent() bool { return !e.Temporary() }

// IsUnavailable reports whether the Bot API failed rather than refused the
// call (429 flood control, 5xx, a reply that is not a Bot API answer, an
// unreadable result).
func (e *APIError) IsUnavailable() bool { return e.Temporary() }

// IsRateLimited reports a 429 (flood control), with or without retry_after.
func (e *APIError) IsRateLimited() bool {
	return e.StatusCode == http.StatusTooManyRequests || e.ErrorCode == http.StatusTooManyRequests
}

// RetryDelay returns Telegram's flood-control delay (parameters.retry_after),
// if the reply carried one.
func (e *APIError) RetryDelay() (time.Duration, bool) { return e.RetryAfter, e.RetryAfter > 0 }

// IsTargetGone reports a refusal of the bot or the chat rather than of one
// message: a revoked token (401), a bot without access (403: kicked,
// blocked, not a member) or a chat that is gone. Every further call for the
// sink would be refused the same way.
func (e *APIError) IsTargetGone() bool {
	if e.Temporary() {
		return false
	}
	code := e.ErrorCode
	if code == 0 {
		code = e.StatusCode
	}
	switch code {
	case http.StatusUnauthorized, http.StatusForbidden:
		return true
	case http.StatusBadRequest:
		d := strings.ToLower(e.Description)
		return strings.Contains(d, "chat not found") || strings.Contains(d, "group chat was upgraded") || strings.Contains(d, "chat_id is empty")
	}
	return false
}

// SinkErrorKind classifies the Bot API's answer for sink.ErrorKindOf:
// 429 is rate_limited; a reply that is not a Bot API answer and 5xx are
// server_error; 401 and 403 (revoked token, bot kicked or blocked) are
// auth_failed; 404 and a chat that is gone are not_found; any other
// refusal is rejected.
func (e *APIError) SinkErrorKind() api.SinkErrorKind {
	code := e.ErrorCode
	if code == 0 {
		code = e.StatusCode
	}
	switch {
	case e.IsRateLimited():
		return api.SinkRateLimited
	case e.ErrorCode == 0 || code >= 500:
		return api.SinkServerError
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return api.SinkAuthFailed
	case code == http.StatusNotFound || e.IsTargetGone():
		return api.SinkNotFound
	}
	return api.SinkRejected
}

// temporary reports whether err may go away on retry. Errors other than a
// permanent *APIError (transport failures, cancellation, unreadable
// responses) count as temporary: the call's outcome is unknown.
func temporary(err error) bool {
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.Temporary()
	}
	return true
}

// hasDescription reports whether err is an *APIError whose description
// contains substr (case-insensitive). Telegram signals specific conditions
// ("message is not modified", ...) only through the description.
func hasDescription(err error, substr string) bool {
	var ae *APIError
	return errors.As(err, &ae) && strings.Contains(strings.ToLower(ae.Description), substr)
}

// Telegram descriptions this package reacts to (lower case).
const (
	descNotModified    = "message is not modified"
	descEditNotFound   = "message to edit not found"
	descDeleteNotFound = "message to delete not found"
)

type apiResponse struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	ErrorCode   int             `json:"error_code"`
	Description string          `json:"description"`
	Parameters  *struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

// call POSTs params as JSON to method and decodes the result into out (if
// not nil).
func (c *Client) call(ctx context.Context, method string, params, out any) error {
	body, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("telegram: %s: encode request: %w", method, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/bot"+c.token+"/"+method, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("telegram: %s: build request: %s", method, c.redact(err.Error()))
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return c.transportError(method, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return c.transportError(method, err)
	}
	var ar apiResponse
	if err := json.Unmarshal(raw, &ar); err != nil {
		return &APIError{Method: method, StatusCode: resp.StatusCode, Description: "unreadable response: " + http.StatusText(resp.StatusCode)}
	}
	if !ar.OK {
		ae := &APIError{Method: method, StatusCode: resp.StatusCode, ErrorCode: ar.ErrorCode, Description: c.redact(ar.Description)}
		if ar.Parameters != nil && ar.Parameters.RetryAfter > 0 {
			ae.RetryAfter = time.Duration(ar.Parameters.RetryAfter) * time.Second
		}
		return ae
	}
	if out != nil {
		if err := json.Unmarshal(ar.Result, out); err != nil {
			return &APIError{Method: method, StatusCode: resp.StatusCode, Description: "unreadable result"}
		}
	}
	return nil
}

// transportError strips the request URL (which contains the token) from err.
// Every failure of the HTTP round trip goes through it, so
// sink.IsUnavailable recognises them by its type.
// The returned error still wraps the cause, so errors.Is(err,
// context.Canceled) and friends keep working.
func (c *Client) transportError(method string, err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return &redactedError{msg: fmt.Sprintf("telegram: %s: %s", method, c.redact(err.Error())), err: err}
}

// redact removes the token from s as a defence in depth.
func (c *Client) redact(s string) string {
	return strings.ReplaceAll(s, c.token, "<redacted>")
}

type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.err }

// IsUnavailable reports a failed round trip to the Bot API (connection
// refused or dropped, DNS, TLS, timeout); sink.IsUnavailable excludes a
// cancellation by the caller.
func (e *redactedError) IsUnavailable() bool { return true }

// Bot API request and result types (only the fields this package uses).

type linkPreviewOptions struct {
	IsDisabled bool `json:"is_disabled"`
}

type sendMessageParams struct {
	ChatID              int64              `json:"chat_id"`
	Text                string             `json:"text"`
	ParseMode           string             `json:"parse_mode"`
	DisableNotification bool               `json:"disable_notification"`
	LinkPreviewOptions  linkPreviewOptions `json:"link_preview_options"`
}

type editMessageTextParams struct {
	ChatID             int64              `json:"chat_id"`
	MessageID          int64              `json:"message_id"`
	Text               string             `json:"text"`
	ParseMode          string             `json:"parse_mode"`
	LinkPreviewOptions linkPreviewOptions `json:"link_preview_options"`
}

type deleteMessageParams struct {
	ChatID    int64 `json:"chat_id"`
	MessageID int64 `json:"message_id"`
}

type message struct {
	MessageID int64 `json:"message_id"`
}

const parseModeHTML = "HTML"

func (c *Client) sendMessage(ctx context.Context, chatID int64, text string, silent bool) (int64, error) {
	var m message
	err := c.call(ctx, "sendMessage", sendMessageParams{
		ChatID: chatID, Text: text, ParseMode: parseModeHTML,
		DisableNotification: silent, LinkPreviewOptions: linkPreviewOptions{IsDisabled: true},
	}, &m)
	if err != nil {
		return 0, err
	}
	if m.MessageID <= 0 {
		return 0, &APIError{Method: "sendMessage", StatusCode: http.StatusOK, Description: "result has no message_id"}
	}
	return m.MessageID, nil
}

func (c *Client) editMessageText(ctx context.Context, chatID, msgID int64, text string) error {
	return c.call(ctx, "editMessageText", editMessageTextParams{
		ChatID: chatID, MessageID: msgID, Text: text, ParseMode: parseModeHTML,
		LinkPreviewOptions: linkPreviewOptions{IsDisabled: true},
	}, nil)
}

func (c *Client) deleteMessage(ctx context.Context, chatID, msgID int64) error {
	return c.call(ctx, "deleteMessage", deleteMessageParams{ChatID: chatID, MessageID: msgID}, nil)
}
