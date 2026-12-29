package config

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/zeroaggro/zeroaggro/pkg/mail"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Fixed secrets of the sink tests; no error may contain them.
const (
	whSecret   = "whsec_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	smtpPass   = "smtp-Pa55word-0123"
	sinkBotTok = "424242:sink-bot-token_ABC"
)

func withSinks(sinks ...any) map[string]any {
	m := base()
	m["sinks"] = sinks
	return m
}

func webhookSink(t *testing.T) map[string]any {
	return map[string]any{
		"id": "nas", "type": "webhook",
		"webhook": map[string]any{"url": "http://192.168.1.20:8080/hook", "secret_file": writeSecret(t, whSecret+"\n")},
	}
}

func emailSink(t *testing.T) map[string]any {
	return map[string]any{
		"id": "ops-mail", "type": "email", "min_severity": "warn", "route_tags": []any{"ops"},
		"email": map[string]any{
			"to": []any{"ops@example.org"},
			"smtp": map[string]any{
				"host": "smtp.home.arpa", "port": 587, "tls": "starttls", "username": "relay",
				"password_file": writeSecret(t, smtpPass+"\r\n"), "from": "ZeroAggro <relay@home.example>",
			},
		},
	}
}

func telegramSink(t *testing.T) map[string]any {
	return map[string]any{
		"id": "family", "type": "telegram", "min_severity": "critical",
		"telegram": map[string]any{"bot_token_file": writeSecret(t, sinkBotTok), "chat_id": -1001},
	}
}

// wantSinkErr checks that the config fails with substr and that no error
// text contains a sink secret.
func wantSinkErr(t *testing.T, m map[string]any, substr string) {
	t.Helper()
	_, err := parse(t, m)
	if err == nil || !strings.Contains(err.Error(), substr) {
		t.Fatalf("err = %v, want it to contain %q", err, substr)
	}
	for _, s := range []string{whSecret, smtpPass, sinkBotTok} {
		if strings.Contains(err.Error(), s) {
			t.Fatalf("error leaks a secret: %v", err)
		}
	}
}

func TestSinksParse(t *testing.T) {
	c := mustParse(t, withSinks(webhookSink(t), emailSink(t), telegramSink(t)))
	if len(c.Sinks) != 3 {
		t.Fatalf("sinks: %+v", c.Sinks)
	}
	wh, em, tg := c.Sinks[0], c.Sinks[1], c.Sinks[2]
	if wh.ID != "webhook:nas" || wh.Name != "nas" || wh.Webhook == nil || wh.Webhook.Secret.Reveal() != whSecret ||
		wh.Route.MinSeverity != protocol.SeverityInfo || len(wh.Route.Tags) != 0 {
		t.Fatalf("webhook: %+v", wh)
	}
	if em.ID != "email:ops-mail" || em.Email == nil || em.Route.MinSeverity != protocol.SeverityWarn ||
		!slices.Equal(em.Route.Tags, []string{"ops"}) {
		t.Fatalf("email: %+v", em)
	}
	mc := em.Email.MailConfig()
	if mc.Password != smtpPass || mc.Username != "relay" || mc.Addr != "smtp.home.arpa:587" || mc.TLS != mail.TLSStartTLS ||
		mc.ServerName != "smtp.home.arpa" {
		t.Fatalf("email mail config: addr %s tls %s server %s", mc.Addr, mc.TLS, mc.ServerName)
	}
	if tg.ID != "telegram:family" || tg.Telegram == nil || tg.Telegram.BotToken.Reveal() != sinkBotTok || tg.Telegram.ChatID != -1001 {
		t.Fatalf("telegram: %+v", tg)
	}
	if s, ok := c.Sink("email:ops-mail"); !ok || s.ID != em.ID {
		t.Fatalf("Sink lookup: %+v %v", s, ok)
	}
	// Secrets never print.
	for _, s := range c.Sinks {
		if out := fmt.Sprintf("%+v %#v", s, s); strings.Contains(out, whSecret) || strings.Contains(out, sinkBotTok) {
			t.Fatalf("sink prints a secret: %s", out)
		}
	}
	if out := fmt.Sprintf("%+v", *c.Sinks[1].Email); strings.Contains(out, smtpPass) {
		t.Fatalf("email block prints its password: %s", out)
	}
}

func TestSinksEnvSecretsAndEmailWithoutAuth(t *testing.T) {
	t.Setenv("ZA_TEST_WH_SECRET", whSecret)
	wh := webhookSink(t)
	wh["webhook"] = map[string]any{"url": "https://hooks.example.org/x", "secret_env": "ZA_TEST_WH_SECRET"}
	em := emailSink(t)
	smtp := em["email"].(map[string]any)["smtp"].(map[string]any)
	delete(smtp, "username")
	delete(smtp, "password_file")
	smtp["tls"] = "tls"
	smtp["port"] = 465
	c := mustParse(t, withSinks(wh, em))
	if c.Sinks[0].Webhook.Secret.Reveal() != whSecret {
		t.Fatal("secret_env not read")
	}
	if !c.Sinks[1].Email.Password.IsZero() || c.Sinks[1].Email.MailConfig().Username != "" {
		t.Fatal("email without auth got credentials")
	}
}

func TestSinksErrors(t *testing.T) {
	set := func(m map[string]any, path []string, v any) map[string]any {
		cur := m
		for _, p := range path[:len(path)-1] {
			cur = cur[p].(map[string]any)
		}
		if v == nil {
			delete(cur, path[len(path)-1])
		} else {
			cur[path[len(path)-1]] = v
		}
		return m
	}
	cases := []struct {
		name   string
		sinks  func(t *testing.T) []any
		substr string
	}{
		{"inline webhook secret", func(t *testing.T) []any {
			return []any{set(webhookSink(t), []string{"webhook", "secret"}, whSecret)}
		}, "sinks[0].webhook.secret: inline secrets are not accepted; use secret_file or secret_env"},
		{"inline smtp password", func(t *testing.T) []any {
			return []any{set(emailSink(t), []string{"email", "smtp", "password"}, smtpPass)}
		}, "sinks[0].email.smtp.password: inline secrets are not accepted"},
		{"inline bot token", func(t *testing.T) []any {
			return []any{set(telegramSink(t), []string{"telegram", "bot_token"}, sinkBotTok)}
		}, "sinks[0].telegram.bot_token: inline secrets are not accepted"},
		{"both file and env", func(t *testing.T) []any {
			return []any{set(webhookSink(t), []string{"webhook", "secret_env"}, "ZA_X")}
		}, "sinks[0].webhook.secret: set either secret_file or secret_env, not both"},
		{"no secret", func(t *testing.T) []any {
			return []any{set(webhookSink(t), []string{"webhook", "secret_file"}, nil)}
		}, "sinks[0].webhook.secret: secret_file or secret_env is required"},
		{"missing secret file", func(t *testing.T) []any {
			return []any{set(webhookSink(t), []string{"webhook", "secret_file"}, t.TempDir()+"/nope")}
		}, "sinks[0].webhook.secret_file:"},
		{"both file and env (telegram)", func(t *testing.T) []any {
			return []any{set(telegramSink(t), []string{"telegram", "bot_token_env"}, "ZA_TEST_UNSET_VAR_144")}
		}, "sinks[0].telegram.bot_token: set either bot_token_file or bot_token_env, not both"},
		{"unset env", func(t *testing.T) []any {
			tg := set(telegramSink(t), []string{"telegram", "bot_token_file"}, nil)
			return []any{set(tg, []string{"telegram", "bot_token_env"}, "ZA_TEST_UNSET_VAR_144")}
		}, "sinks[0].telegram.bot_token_env: environment variable ZA_TEST_UNSET_VAR_144 is not set"},
		{"wrong webhook secret format", func(t *testing.T) []any {
			return []any{set(webhookSink(t), []string{"webhook", "secret_file"}, writeSecret(t, "not-a-whsec"))}
		}, "sinks[0].webhook.secret: webhook: secret must start with"},
		{"short webhook secret", func(t *testing.T) []any {
			return []any{set(webhookSink(t), []string{"webhook", "secret_file"}, writeSecret(t, "whsec_abc"))}
		}, "sinks[0].webhook.secret: webhook: secret must be"},
		{"bad url", func(t *testing.T) []any {
			return []any{set(webhookSink(t), []string{"webhook", "url"}, "ftp://nas/hook")}
		}, "sinks[0].webhook.url: webhook: URL must use https"},
		{"bad id", func(t *testing.T) []any { return []any{set(webhookSink(t), []string{"id"}, "1nas")} }, "sinks[0].id: must match"},
		{"upper-case id", func(t *testing.T) []any { return []any{set(webhookSink(t), []string{"id"}, "Nas")} }, "sinks[0].id: must match"},
		{"long id", func(t *testing.T) []any {
			return []any{set(webhookSink(t), []string{"id"}, "a"+strings.Repeat("b", 32))}
		}, "sinks[0].id: must match"},
		{"duplicate id", func(t *testing.T) []any {
			return []any{webhookSink(t), set(telegramSink(t), []string{"id"}, "nas")}
		}, `sinks[1].id: duplicate sink id "nas"`},
		{"kind block mismatch", func(t *testing.T) []any { return []any{set(webhookSink(t), []string{"type"}, "email")} }, `sinks[0].webhook: does not match type "email"`},
		{"unknown type", func(t *testing.T) []any { return []any{set(webhookSink(t), []string{"type"}, "sms")} }, "sinks[0].type: must be one of"},
		{"two kind blocks", func(t *testing.T) []any {
			return []any{set(webhookSink(t), []string{"email"}, map[string]any{})}
		}, "sinks[0]: needs exactly one sink kind block"},
		{"no kind block", func(t *testing.T) []any { return []any{set(webhookSink(t), []string{"webhook"}, nil)} }, "sinks[0]: needs exactly one sink kind block"},
		{"unknown field", func(t *testing.T) []any { return []any{set(webhookSink(t), []string{"enabled"}, true)} }, `unknown field or sink kind "enabled"`},
		{"unknown kind field", func(t *testing.T) []any {
			return []any{set(webhookSink(t), []string{"webhook", "headers"}, map[string]any{})}
		}, `sinks[0]: json: unknown field "headers"`},
		{"bad min_severity", func(t *testing.T) []any {
			return []any{set(webhookSink(t), []string{"min_severity"}, "error")}
		}, `sinks[0].min_severity: must be "info", "warn" or "critical"`},
		{"bad route tag", func(t *testing.T) []any {
			return []any{set(webhookSink(t), []string{"route_tags"}, []any{"Not A Tag"})}
		}, "sinks[0].route_tags[0]"},
		{"too many recipients", func(t *testing.T) []any {
			to := make([]any, mail.MaxRecipients+1)
			for i := range to {
				to[i] = fmt.Sprintf("u%d@example.org", i)
			}
			return []any{set(emailSink(t), []string{"email", "to"}, to)}
		}, "sinks[0].email.to: email: invalid recipients: at most"},
		{"plaintext smtp", func(t *testing.T) []any {
			return []any{set(emailSink(t), []string{"email", "smtp", "tls"}, "none")}
		}, "sinks[0].email.smtp: email: SMTP tls must be"},
		{"password without username", func(t *testing.T) []any {
			return []any{set(emailSink(t), []string{"email", "smtp", "username"}, nil)}
		}, "sinks[0].email.smtp.username: is required with a password"},
		{"username without password", func(t *testing.T) []any {
			return []any{set(emailSink(t), []string{"email", "smtp", "password_file"}, nil)}
		}, "sinks[0].email.smtp.password: password_file or password_env is required"},
		{"bad smtp ca_file", func(t *testing.T) []any {
			return []any{set(emailSink(t), []string{"email", "smtp", "ca_file"}, writeSecret(t, "no pem"))}
		}, "sinks[0].email.smtp.ca_file:"},
		{"bad webhook ca_file", func(t *testing.T) []any {
			return []any{set(webhookSink(t), []string{"webhook", "ca_file"}, writeSecret(t, "no pem"))}
		}, "sinks[0].webhook.ca_file:"},
		{"zero chat", func(t *testing.T) []any { return []any{set(telegramSink(t), []string{"telegram", "chat_id"}, 0)} }, "sinks[0].telegram.chat_id: is required"},
		{"bad bot token", func(t *testing.T) []any {
			return []any{set(telegramSink(t), []string{"telegram", "bot_token_file"}, writeSecret(t, "bad token!"))}
		}, "sinks[0].telegram.bot_token: must only contain"},
		{"not an object", func(t *testing.T) []any { return []any{"webhook:nas"} }, "sinks[0]: must be an object"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wantSinkErr(t, withSinks(c.sinks(t)...), c.substr)
		})
	}
}

// The legacy telegram block and sinks[] coexist, and a sinks[] ID can never
// be a legacy one.
func TestSinksCoexistWithLegacyTelegram(t *testing.T) {
	m := withSinks(telegramSink(t))
	m["telegram"] = map[string]any{"bot_token": botTok, "default_chat_id": -1001}
	c := mustParse(t, m)
	if c.Telegram == nil || len(c.Sinks) != 1 || c.Sinks[0].ID == "telegram:-1001" {
		t.Fatalf("coexistence: %+v %+v", c.Telegram, c.Sinks)
	}
	if c.RefreshInterval() != c.Telegram.RefreshInterval {
		t.Fatal("refresh interval is not the legacy block's")
	}
	if d := mustParse(t, withSinks(telegramSink(t))).RefreshInterval(); d != DefaultTelegramRefreshSec*1e9 {
		t.Fatalf("default refresh interval = %v", d)
	}
}
