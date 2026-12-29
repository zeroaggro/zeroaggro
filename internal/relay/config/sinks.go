package config

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
	"github.com/zeroaggro/zeroaggro/pkg/mail"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink"
	"github.com/zeroaggro/zeroaggro/pkg/sink/email"
	"github.com/zeroaggro/zeroaggro/pkg/sink/telegram"
	"github.com/zeroaggro/zeroaggro/pkg/sink/webhook"
)

// SinkType is the kind of a sinks[] entry.
type SinkType string

// Sink kinds of sinks[].
const (
	SinkWebhook  SinkType = "webhook"
	SinkEmail    SinkType = "email"
	SinkTelegram SinkType = "telegram"
	SinkNtfy     SinkType = "ntfy"
	SinkGotify   SinkType = "gotify"
	SinkPushover SinkType = "pushover"
)

// sinkTypes are the kind blocks a sink may have (exactly one, matching
// its type), sorted.
var sinkTypes = []string{
	string(SinkEmail), string(SinkGotify), string(SinkHomeAssistant), string(SinkNtfy), string(SinkPushover), string(SinkTelegram), string(SinkWebhook),
}

// sinkFields are the fields every sink has besides its kind block.
var sinkFields = []string{"id", "type", "name", "route_tags", "min_severity"}

// sinkIDPattern is the rule of a sinks[] id. It starts with a letter, so
// "<type>:<id>" never collides with a legacy "telegram:<chat_id>".
var sinkIDPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// Sink is one sinks[] entry. Exactly one kind field is set, the one of
// Type. It never prints or encodes a secret (they are Secrets).
type Sink struct {
	// ID is the relay sink ID, "<type>:<id>" (e.g. "webhook:nas").
	ID string
	// Type is the kind.
	Type SinkType
	// Name is the display name (the config id if unset).
	Name string
	// Route is the routing rule: sorted route tags (empty = every issue)
	// and the severity threshold (info if unset).
	Route sink.Route
	// Webhook, Email, Telegram, Ntfy, Gotify and Pushover are the compiled
	// kind blocks.
	Webhook  *WebhookSink
	Email    *EmailSink
	Telegram *TelegramSink
	Ntfy     *NtfySink
	Gotify   *GotifySink
	Pushover *PushoverSink
	// HomeAssistant is the home_assistant block (sinks_ha.go).
	HomeAssistant *HomeAssistantSink
}

// WebhookSink is a webhook block. The relay targets the LAN, so plain
// http:// is allowed for any host: the HMAC signature still proves
// integrity, but nothing is confidential.
type WebhookSink struct {
	// URL is the endpoint (http or https; webhook.Config.Validate passes).
	URL string
	// Secret is the signing secret (webhook.ValidateSecret passes).
	Secret Secret
	// RootCAs, if set, are the only certificates https trusts (ca_file);
	// nil = the system roots.
	RootCAs *x509.CertPool
}

// EmailSink is an email block: a fixed recipient list and the SMTP server
// that sends to it, always over TLS.
type EmailSink struct {
	// To are the recipients (email.ValidateRecipients passes).
	To []string
	// SMTP is the server; its Password is empty here (see Password).
	SMTP email.SMTPConfig
	// Password authenticates with SMTP.Username; zero when there is none.
	Password Secret
	// RootCAs, if set, are the only certificates the server is verified
	// against (ca_file); nil = the system roots.
	RootCAs *x509.CertPool
	// ServerName is the name the certificate is verified for (server_name,
	// default SMTP.Host).
	ServerName string
}

// MailConfig returns the mail.SMTPConfig of the block, password included.
// Pass it only to mail.NewSMTP.
func (e *EmailSink) MailConfig() mail.SMTPConfig {
	sc := e.SMTP
	sc.Password = e.Password.Reveal()
	mc := sc.MailConfig()
	mc.RootCAs, mc.ServerName = e.RootCAs, e.ServerName
	return mc
}

// TelegramSink is a telegram block: one chat of one bot.
type TelegramSink struct {
	// BotToken is the @BotFather token; Reveal it only to build the client.
	BotToken Secret
	// ChatID is the chat the messages go to (non-zero).
	ChatID int64
	// APIBaseURL is the Bot API endpoint ("" = the Telegram default).
	APIBaseURL string
}

type rawSink struct {
	ID          string           `json:"id"`
	Type        string           `json:"type"`
	Name        string           `json:"name"`
	RouteTags   []string         `json:"route_tags"`
	MinSeverity string           `json:"min_severity"`
	Webhook     *rawWebhookSink  `json:"webhook"`
	Email       *rawEmailSink    `json:"email"`
	Telegram    *rawTelegramSink `json:"telegram"`
	Ntfy        *rawNtfySink     `json:"ntfy"`
	Gotify      *rawGotifySink   `json:"gotify"`
	Pushover    *rawPushoverSink `json:"pushover"`
	// HomeAssistant is the home_assistant block (sinks_ha.go).
	HomeAssistant *rawHomeAssistantSink `json:"home_assistant"`
}

type rawWebhookSink struct {
	URL        string `json:"url"`
	SecretFile string `json:"secret_file"`
	SecretEnv  string `json:"secret_env"`
	CAFile     string `json:"ca_file"`
}

type rawEmailSink struct {
	To   []string     `json:"to"`
	SMTP *rawSMTPSink `json:"smtp"`
}

type rawSMTPSink struct {
	Host         string `json:"host"`
	Port         int    `json:"port"`
	TLS          string `json:"tls"`
	Username     string `json:"username"`
	PasswordFile string `json:"password_file"`
	PasswordEnv  string `json:"password_env"`
	From         string `json:"from"`
	CAFile       string `json:"ca_file"`
	ServerName   string `json:"server_name"`
}

type rawTelegramSink struct {
	BotTokenFile string `json:"bot_token_file"`
	BotTokenEnv  string `json:"bot_token_env"`
	ChatID       int64  `json:"chat_id"`
	APIBaseURL   string `json:"api_base_url"`
}

// inlineSinkSecrets are the secret fields that may only be given as a
// reference: the path of the block (below the sink) and the field.
var inlineSinkSecrets = []struct {
	block []string
	field string
}{
	{[]string{"webhook"}, "secret"},
	{[]string{"email", "smtp"}, "password"},
	{[]string{"telegram"}, "bot_token"},
	{[]string{"ntfy"}, "token"},
	{[]string{"gotify"}, "app_token"},
	{[]string{"pushover"}, "user_key"},
	{[]string{"pushover"}, "api_token"},
}

// parseSinks validates the sinks[] entries. collectors are the parsed
// collectors[] (a home_assistant sink may reuse one's connection).
func parseSinks(raws []json.RawMessage, collectors []Collector) ([]Sink, error) {
	var out []Sink
	ids := map[string]bool{}
	for i, raw := range raws {
		path := fmt.Sprintf("sinks[%d]", i)
		s, bare, err := parseSink(path, raw, collectors)
		if err != nil {
			return nil, err
		}
		if ids[bare] {
			return nil, fieldErr(path+".id", "duplicate sink id %q", bare)
		}
		ids[bare] = true
		out = append(out, s)
	}
	return out, nil
}

func parseSink(path string, raw json.RawMessage, collectors []Collector) (Sink, string, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return Sink{}, "", fieldErr(path, "must be an object")
	}
	names := make([]string, 0, len(fields))
	for k := range fields {
		names = append(names, k)
	}
	slices.Sort(names)
	var kinds []string
	for _, k := range names {
		switch {
		case slices.Contains(sinkTypes, k):
			kinds = append(kinds, k)
		case !slices.Contains(sinkFields, k):
			return Sink{}, "", fieldErr(path, "unknown field or sink kind %q (kinds: %s)", k, strings.Join(sinkTypes, ", "))
		}
	}
	if len(kinds) != 1 {
		return Sink{}, "", fieldErr(path, "needs exactly one sink kind block (one of: %s)", strings.Join(sinkTypes, ", "))
	}

	// Inline secrets are rejected by name before the strict decode, so the
	// error says what to use instead (and never echoes the value).
	for _, in := range inlineSinkSecrets {
		if hasField(fields, in.block, in.field) {
			field := path + "." + strings.Join(in.block, ".") + "." + in.field
			return Sink{}, "", fieldErr(field, "inline secrets are not accepted; use %s_file or %s_env", in.field, in.field)
		}
	}

	if err := checkHABlockFields(path, fields); err != nil {
		return Sink{}, "", err
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var rs rawSink
	if err := dec.Decode(&rs); err != nil {
		return Sink{}, "", fieldErr(path, "%v", sanitizeDecodeErr(err))
	}

	if !sinkIDPattern.MatchString(rs.ID) {
		return Sink{}, "", fieldErr(path+".id", "must match %s (a lower-case letter, then up to 31 of [a-z0-9_-])", sinkIDPattern)
	}
	if !slices.Contains(sinkTypes, rs.Type) {
		return Sink{}, "", fieldErr(path+".type", "must be one of: %s", strings.Join(sinkTypes, ", "))
	}
	if kinds[0] != rs.Type {
		return Sink{}, "", fieldErr(path+"."+kinds[0], "does not match type %q; the kind block must be %q", rs.Type, rs.Type)
	}
	s := Sink{ID: rs.Type + ":" + rs.ID, Type: SinkType(rs.Type), Name: rs.Name}
	if s.Name == "" {
		s.Name = rs.ID
	}
	if strings.ContainsFunc(s.Name, unicode.IsControl) {
		return Sink{}, "", fieldErr(path+".name", "must not contain control characters")
	}
	tags, err := validRouteTags(path+".route_tags", rs.RouteTags)
	if err != nil {
		return Sink{}, "", err
	}
	s.Route = sink.Route{Tags: tags, MinSeverity: protocol.SeverityInfo}
	if rs.MinSeverity != "" {
		sev := protocol.Severity(rs.MinSeverity)
		if !sev.Valid() {
			return Sink{}, "", fieldErr(path+".min_severity", "must be %q, %q or %q", protocol.SeverityInfo, protocol.SeverityWarn, protocol.SeverityCritical)
		}
		s.Route.MinSeverity = sev
	}

	block := path + "." + rs.Type
	switch s.Type {
	case SinkWebhook:
		s.Webhook, err = compileBlock(block, rs.Webhook, (*rawWebhookSink).compile)
	case SinkEmail:
		s.Email, err = compileBlock(block, rs.Email, (*rawEmailSink).compile)
	case SinkTelegram:
		s.Telegram, err = compileBlock(block, rs.Telegram, (*rawTelegramSink).compile)
	case SinkNtfy:
		s.Ntfy, err = compileBlock(block, rs.Ntfy, (*rawNtfySink).compile)
	case SinkGotify:
		s.Gotify, err = compileBlock(block, rs.Gotify, (*rawGotifySink).compile)
	case SinkPushover:
		s.Pushover, err = compileBlock(block, rs.Pushover, (*rawPushoverSink).compile)
	case SinkHomeAssistant:
		s.HomeAssistant, err = compileBlock(block, rs.HomeAssistant, func(r *rawHomeAssistantSink, b string) (*HomeAssistantSink, error) {
			return r.compile(b, collectors)
		})
	}
	if err != nil {
		return Sink{}, "", err
	}
	return s, rs.ID, nil
}

// compileBlock compiles the kind block raw at block, which is nil when
// the JSON value was null.
func compileBlock[R, C any](block string, raw *R, compile func(*R, string) (*C, error)) (*C, error) {
	if raw == nil {
		return nil, fieldErr(block, "must be an object")
	}
	return compile(raw, block)
}

// loadCAFile loads the optional ca_file of block.
func loadCAFile(block, path string) (*x509.CertPool, error) {
	if path == "" {
		return nil, nil
	}
	pool, err := collector.LoadCAFile(path)
	if err != nil {
		return nil, fieldErr(block+".ca_file", "%v", err)
	}
	return pool, nil
}

// hasField reports whether the JSON object fields has field inside the
// nested objects named by block.
func hasField(fields map[string]json.RawMessage, block []string, field string) bool {
	for _, b := range block {
		raw, ok := fields[b]
		if !ok {
			return false
		}
		var inner map[string]json.RawMessage
		if json.Unmarshal(raw, &inner) != nil {
			return false
		}
		fields = inner
	}
	_, ok := fields[field]
	return ok
}

// AllowsPlainHTTP is the relay's AllowPlainHTTP for every HTTP sink kind
// (webhook URLs, ntfy and Gotify server URLs, a test Pushover base URL):
// http:// to any host, since the relay targets the LAN. Anyone on the path
// can then read the requests (a webhook's HMAC signature still keeps
// integrity; an ntfy or Gotify token travels in clear text).
func AllowsPlainHTTP(string) bool { return true }

func (rw *rawWebhookSink) compile(block string) (*WebhookSink, error) {
	secret, err := loadSecretRef(block+".secret", rw.SecretFile, rw.SecretEnv)
	if err != nil {
		return nil, err
	}
	if err := webhook.ValidateSecret(secret.Reveal()); err != nil {
		return nil, fieldErr(block+".secret", "%v (generate one with relay -new-webhook-secret)", err)
	}
	if err := (webhook.Config{URL: rw.URL, Secret: secret.Reveal()}).Validate(AllowsPlainHTTP); err != nil {
		return nil, fieldErr(block+".url", "%v", err)
	}
	w := &WebhookSink{URL: rw.URL, Secret: secret}
	if w.RootCAs, err = loadCAFile(block, rw.CAFile); err != nil {
		return nil, err
	}
	return w, nil
}

func (re *rawEmailSink) compile(block string) (*EmailSink, error) {
	if err := email.ValidateRecipients(re.To); err != nil {
		return nil, fieldErr(block+".to", "%v", err)
	}
	if re.SMTP == nil {
		return nil, fieldErr(block+".smtp", "is required")
	}
	rs := re.SMTP
	smtpPath := block + ".smtp"
	e := &EmailSink{To: slices.Clone(re.To)}
	switch {
	case rs.Username != "":
		pw, err := loadSecretRef(smtpPath+".password", rs.PasswordFile, rs.PasswordEnv)
		if err != nil {
			return nil, err
		}
		e.Password = pw
	case rs.PasswordFile != "" || rs.PasswordEnv != "":
		return nil, fieldErr(smtpPath+".username", "is required with a password; set both or neither")
	}
	e.SMTP = email.SMTPConfig{Host: rs.Host, Port: rs.Port, TLS: mail.TLSMode(rs.TLS), Username: rs.Username, From: rs.From}
	check := e.SMTP
	check.Password = e.Password.Reveal()
	if err := check.Validate(); err != nil {
		return nil, fieldErr(smtpPath, "%v", err)
	}
	serverName := rs.ServerName
	if serverName == "" {
		serverName = rs.Host
	}
	tc, err := collector.TLSConfig(serverName, rs.CAFile)
	if err != nil {
		return nil, fmt.Errorf("config: %s.%w", smtpPath, err)
	}
	e.RootCAs, e.ServerName = tc.RootCAs, tc.ServerName
	return e, nil
}

func (rt *rawTelegramSink) compile(block string) (*TelegramSink, error) {
	tok, err := loadSecretRef(block+".bot_token", rt.BotTokenFile, rt.BotTokenEnv)
	if err != nil {
		return nil, err
	}
	if !validBotToken(tok.Reveal()) {
		return nil, fieldErr(block+".bot_token", "must only contain [A-Za-z0-9:_-]")
	}
	if rt.ChatID == 0 {
		return nil, fieldErr(block+".chat_id", "is required and must be non-zero")
	}
	if rt.APIBaseURL != "" {
		if err := telegram.ValidateBaseURL(rt.APIBaseURL); err != nil {
			return nil, fieldErr(block+".api_base_url", "must be an absolute http(s) URL without user info, query or fragment")
		}
	}
	return &TelegramSink{BotToken: tok, ChatID: rt.ChatID, APIBaseURL: rt.APIBaseURL}, nil
}
