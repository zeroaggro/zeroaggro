package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/ratelimit"
	"github.com/zeroaggro/zeroaggro/pkg/sink/telegram"
)

const (
	adminTok    = "admin-token-0123456789"
	homeTok     = "homepage-token-0123456789"
	agentTok    = "agent-token-nas-0123456789"
	agent2Tok   = "agent-token-pi-0123456789"
	botTok      = "123456:ABC-def_secretbot"
	tooShortTok = "short"
)

func sha(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

// base returns a minimal valid config as a map so tests can tweak fields.
func base() map[string]any {
	return map[string]any{
		"db_path":     "relay.db",
		"project_id":  "home",
		"admin_token": adminTok,
		"agents": []any{
			map[string]any{"id": "nas-01", "token": agentTok},
		},
	}
}

func parse(t *testing.T, m map[string]any) (*Config, error) {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return Parse(strings.NewReader(string(b)))
}

func mustParse(t *testing.T, m map[string]any) *Config {
	t.Helper()
	c, err := parse(t, m)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return c
}

func wantErr(t *testing.T, m map[string]any, substr string) {
	t.Helper()
	_, err := parse(t, m)
	if err == nil {
		t.Fatalf("want error containing %q, got nil", substr)
	}
	if !strings.Contains(err.Error(), substr) {
		t.Fatalf("error %q does not contain %q", err, substr)
	}
	for _, secret := range []string{adminTok, homeTok, agentTok, agent2Tok, botTok} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error leaks a token: %q", err)
		}
	}
}

func TestDefaults(t *testing.T) {
	c := mustParse(t, base())
	if c.ListenAddr != "127.0.0.1:8080" || c.DBPath != "relay.db" || c.ProjectID != "home" || c.ProjectName != "home" {
		t.Fatalf("basics: %+v", c)
	}
	if c.Retention.Resolved != 7*24*time.Hour || c.Retention.Metrics != 48*time.Hour || c.DMSCheckInterval != 15*time.Second {
		t.Fatalf("defaults: %+v %v", c.Retention, c.DMSCheckInterval)
	}
	if c.Telegram != nil {
		t.Fatal("Telegram must be off by default")
	}
	if len(c.Agents) != 1 || c.Agents[0].Name != "nas-01" || c.Agents[0].DMSRouteTags == nil {
		t.Fatalf("agent: %+v", c.Agents)
	}
}

func TestFullConfig(t *testing.T) {
	m := base()
	m["listen_addr"] = "0.0.0.0:9000"
	m["project_name"] = "Home"
	delete(m, "admin_token")
	m["admin_token_sha256"] = strings.ToUpper(sha(adminTok))
	m["homepage_token_sha256"] = sha(homeTok)
	m["agents"] = []any{
		map[string]any{"id": "nas-01", "name": "NAS", "token_sha256": sha(agentTok), "dms_route_tags": []string{"ops", "alerts"}},
		map[string]any{"id": "pi", "token": agent2Tok},
	}
	m["disabled_sources"] = []string{"nas-01/smart"}
	m["telegram"] = map[string]any{"bot_token": botTok, "api_base_url": "http://127.0.0.1:1234", "default_chat_id": -100, "routes": map[string]any{"ops": -200}, "refresh_interval_sec": 600}
	m["retention"] = map[string]any{"resolved_days": 3, "metrics_hours": 24}
	m["dms"] = map[string]any{"check_interval_sec": 5}
	c := mustParse(t, m)
	if c.ListenAddr != "0.0.0.0:9000" || c.ProjectName != "Home" {
		t.Fatalf("basics: %+v", c)
	}
	if !reflect.DeepEqual(c.Agents[0].DMSRouteTags, []string{"alerts", "ops"}) || c.Agents[0].Name != "NAS" {
		t.Fatalf("agent: %+v", c.Agents[0])
	}
	if len(c.DisabledSources) != 1 || c.DisabledSources[0] != "nas-01/smart" {
		t.Fatalf("disabled: %v", c.DisabledSources)
	}
	tg := c.Telegram
	if tg == nil || tg.BotToken.Reveal() != botTok || tg.DefaultChatID != -100 || tg.Routes["ops"] != -200 || tg.RefreshInterval != 10*time.Minute || tg.APIBaseURL != "http://127.0.0.1:1234" {
		t.Fatalf("telegram: %+v", tg)
	}
	if c.Retention.Resolved != 72*time.Hour || c.Retention.Metrics != 24*time.Hour || c.DMSCheckInterval != 5*time.Second {
		t.Fatalf("retention/dms: %+v %v", c.Retention, c.DMSCheckInterval)
	}
	if !c.IsAdmin(adminTok) || !c.IsHomepageReader(homeTok) || !c.IsHomepageReader(adminTok) || c.IsAdmin(homeTok) {
		t.Fatal("sha256 tokens do not authenticate")
	}
	if a, ok := c.AuthenticateAgent(agentTok); !ok || a.ID != "nas-01" {
		t.Fatalf("agent sha256 auth: %+v %v", a, ok)
	}
	if a, ok := c.AuthenticateAgent(agent2Tok); !ok || a.ID != "pi" {
		t.Fatalf("agent plaintext auth: %+v %v", a, ok)
	}
	if a, ok := c.Agent("pi"); !ok || a.ID != "pi" {
		t.Fatal("Agent lookup")
	}
	if _, ok := c.Agent("nope"); ok {
		t.Fatal("Agent lookup of unknown id")
	}
}

func TestAuthRejects(t *testing.T) {
	c := mustParse(t, base())
	for _, tok := range []string{"", "wrong-token-0123456789", agentTok + "x", adminTok[:len(adminTok)-1]} {
		if c.IsAdmin(tok) {
			t.Errorf("IsAdmin(%q)", tok)
		}
		if c.IsHomepageReader(tok) {
			t.Errorf("IsHomepageReader(%q)", tok)
		}
		if _, ok := c.AuthenticateAgent(tok); ok {
			t.Errorf("AuthenticateAgent(%q)", tok)
		}
	}
	if c.IsAdmin(agentTok) || c.IsHomepageReader(agentTok) {
		t.Error("agent token must not be admin or homepage reader")
	}
	if _, ok := c.AuthenticateAgent(adminTok); ok {
		t.Error("admin token must not authenticate as agent")
	}
	// No homepage token configured: only the admin reads the homepage.
	if c.IsHomepageReader(homeTok) {
		t.Error("unconfigured homepage token accepted")
	}
}

func TestValidationErrors(t *testing.T) {
	type tweak func(m map[string]any)
	agent := func(fields map[string]any) tweak {
		return func(m map[string]any) {
			a := map[string]any{"id": "nas-01", "token": agentTok}
			for k, v := range fields {
				if v == nil {
					delete(a, k)
				} else {
					a[k] = v
				}
			}
			m["agents"] = []any{a}
		}
	}
	cases := []struct {
		name string
		fn   tweak
		want string
	}{
		{"missing db_path", func(m map[string]any) { delete(m, "db_path") }, "db_path: is required"},
		{"missing project_id", func(m map[string]any) { delete(m, "project_id") }, "project_id"},
		{"bad project_id", func(m map[string]any) { m["project_id"] = "a:b" }, "project_id"},
		{"no admin token", func(m map[string]any) { delete(m, "admin_token") }, "admin_token or admin_token_sha256 is required"},
		{"both admin tokens", func(m map[string]any) { m["admin_token_sha256"] = sha(adminTok) }, "not both"},
		{"short admin token", func(m map[string]any) { m["admin_token"] = tooShortTok }, "admin_token: must be 16"},
		{"bad admin sha", func(m map[string]any) { delete(m, "admin_token"); m["admin_token_sha256"] = "abc" }, "admin_token_sha256: must be 64 hex"},
		{"non-hex admin sha", func(m map[string]any) { delete(m, "admin_token"); m["admin_token_sha256"] = strings.Repeat("z", 64) }, "64 hex"},
		{"both homepage tokens", func(m map[string]any) { m["homepage_token"] = homeTok; m["homepage_token_sha256"] = sha(homeTok) }, "not both"},
		{"short homepage token", func(m map[string]any) { m["homepage_token"] = tooShortTok }, "homepage_token"},
		{"homepage equals admin", func(m map[string]any) { m["homepage_token"] = adminTok }, "unique"},
		{"homepage sha equals admin", func(m map[string]any) { m["homepage_token_sha256"] = sha(adminTok) }, "unique"},
		{"agent equals admin", agent(map[string]any{"token": adminTok}), "agents[0].token: token is also used by admin_token"},
		{"agent sha equals homepage", func(m map[string]any) {
			m["homepage_token"] = homeTok
			agent(map[string]any{"token": nil, "token_sha256": sha(homeTok)})(m)
		}, "unique"},
		{"two agents share a token", func(m map[string]any) {
			m["agents"] = []any{
				map[string]any{"id": "a", "token": agentTok},
				map[string]any{"id": "b", "token": agentTok},
			}
		}, "agents[1].token"},
		{"duplicate agent id", func(m map[string]any) {
			m["agents"] = []any{
				map[string]any{"id": "a", "token": agentTok},
				map[string]any{"id": "a", "token": agent2Tok},
			}
		}, "duplicate agent id"},
		// Agent IDs are checked by protocol.AgentID.Validate.
		{"empty agent id", agent(map[string]any{"id": ""}), "agents[0].id"},
		{"agent id with colon", agent(map[string]any{"id": "a:b"}), "agents[0].id"},
		{"agent id with slash", agent(map[string]any{"id": "rack/nas"}), "agents[0].id"},
		{"agent id dot-dot", agent(map[string]any{"id": ".."}), "agents[0].id"},
		{"agent id too long", agent(map[string]any{"id": strings.Repeat("a", 115)}), "agents[0].id"},
		{"agent without token", agent(map[string]any{"token": nil}), "token or token_sha256 is required"},
		{"agent both tokens", agent(map[string]any{"token_sha256": sha(agentTok)}), "not both"},
		{"agent short token", agent(map[string]any{"token": tooShortTok}), "agents[0].token: must be 16"},
		{"bad route tag", agent(map[string]any{"dms_route_tags": []string{"Ops"}}), "agents[0].dms_route_tags[0]"},
		{"duplicate route tag", agent(map[string]any{"dms_route_tags": []string{"ops", "ops"}}), "dms_route_tags[1]"},
		{"too many route tags", agent(map[string]any{"dms_route_tags": []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"}}), "agents[0].dms_route_tags: must have at most 8"},
		{"disabled reserved", func(m map[string]any) { m["disabled_sources"] = []string{"zeroaggro/dms/nas-01"} }, "reserved"},
		{"disabled reserved mixed case", func(m map[string]any) { m["disabled_sources"] = []string{"ZeroAggro/x"} }, "reserved"},
		{"disabled invalid", func(m map[string]any) { m["disabled_sources"] = []string{"a b"} }, "disabled_sources[0]"},
		{"disabled duplicate", func(m map[string]any) { m["disabled_sources"] = []string{"x", "x"} }, "disabled_sources[1]: duplicate"},
		{"telegram no chat", func(m map[string]any) { m["telegram"] = map[string]any{"bot_token": botTok} }, "default_chat_id or at least one route"},
		{"telegram bad token", func(m map[string]any) { m["telegram"] = map[string]any{"bot_token": "a b", "default_chat_id": 1} }, "telegram.bot_token"},
		{"telegram bad url", func(m map[string]any) {
			m["telegram"] = map[string]any{"bot_token": botTok, "default_chat_id": 1, "api_base_url": "ftp://x"}
		}, "api_base_url"},
		{"telegram bad route tag", func(m map[string]any) {
			m["telegram"] = map[string]any{"bot_token": botTok, "routes": map[string]any{"Bad Tag": 1}}
		}, "invalid route tag"},
		{"telegram zero route chat", func(m map[string]any) {
			m["telegram"] = map[string]any{"bot_token": botTok, "routes": map[string]any{"ops": 0}}
		}, "chat ID must be non-zero"},
		{"telegram refresh too low", func(m map[string]any) {
			m["telegram"] = map[string]any{"bot_token": botTok, "default_chat_id": 1, "refresh_interval_sec": 10}
		}, "refresh_interval_sec"},
		{"telegram refresh too high", func(m map[string]any) {
			m["telegram"] = map[string]any{"bot_token": botTok, "default_chat_id": 1, "refresh_interval_sec": 5 * 3600}
		}, "refresh_interval_sec"},
		{"resolved_days 0", func(m map[string]any) { m["retention"] = map[string]any{"resolved_days": 0} }, "retention.resolved_days"},
		{"metrics_hours too low", func(m map[string]any) { m["retention"] = map[string]any{"metrics_hours": 23} }, "retention.metrics_hours"},
		{"dms interval 0", func(m map[string]any) { m["dms"] = map[string]any{"check_interval_sec": 0} }, "dms.check_interval_sec"},
		{"unknown field", func(m map[string]any) { m["admin_tokn"] = "x" }, "unknown field"},
		{"unknown agent field", agent(map[string]any{"secret": "x"}), "unknown field"},
		{"wrong type", func(m map[string]any) { m["admin_token"] = 12345678901234567 }, "admin_token"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := base()
			c.fn(m)
			wantErr(t, m, c.want)
		})
	}
}

func TestTelegramWithoutBotToken(t *testing.T) {
	m := base()
	m["telegram"] = map[string]any{}
	if c := mustParse(t, m); c.Telegram != nil {
		t.Fatal("an empty telegram block must leave Telegram off")
	}
	for name, block := range map[string]map[string]any{
		"default chat": {"default_chat_id": 5},
		"routes":       {"routes": map[string]any{"ops": -1}},
		"empty token":  {"bot_token": "", "default_chat_id": 5},
		"refresh only": {"refresh_interval_sec": 900},
		"api base url": {"api_base_url": "http://127.0.0.1:1"},
	} {
		t.Run(name, func(t *testing.T) {
			m := base()
			m["telegram"] = block
			wantErr(t, m, "telegram.bot_token: is required")
		})
	}
}

func TestTelegramRefreshBounds(t *testing.T) {
	for _, c := range []struct {
		sec int
		ok  bool
	}{{59, false}, {60, true}, {900, true}, {3600, true}, {3601, false}, {4 * 3600, false}} {
		m := base()
		m["telegram"] = map[string]any{"bot_token": botTok, "default_chat_id": 1, "refresh_interval_sec": c.sec}
		if !c.ok {
			wantErr(t, m, "telegram.refresh_interval_sec")
			continue
		}
		if got := mustParse(t, m).Telegram.RefreshInterval; got != time.Duration(c.sec)*time.Second {
			t.Fatalf("refresh %d: got %v", c.sec, got)
		}
	}
	m := base()
	m["telegram"] = map[string]any{"bot_token": botTok, "default_chat_id": 1}
	if got := mustParse(t, m).Telegram.RefreshInterval; got != 900*time.Second {
		t.Fatalf("default refresh: %v", got)
	}
}

// Rotation (telegram.DefaultRotateAfter) plus the longest refresh interval
// must leave at least 2 hours of slack before Telegram's 48-hour delete
// limit (review P2-2).
func TestTelegramRefreshLeavesDeleteMargin(t *testing.T) {
	const deleteLimit = 48 * time.Hour // Telegram's deleteMessage limit
	worst := telegram.DefaultRotateAfter + MaxTelegramRefreshSec*time.Second
	if margin := deleteLimit - worst; margin < 2*time.Hour {
		t.Fatalf("rotation by %v leaves only %v before the %v delete limit", worst, margin, deleteLimit)
	}
}

func TestTrailingDataAndSize(t *testing.T) {
	b, _ := json.Marshal(base())
	if _, err := Parse(strings.NewReader(string(b) + `{}`)); err == nil {
		t.Fatal("trailing data accepted")
	}
	if _, err := Parse(strings.NewReader(`{"db_path":"` + strings.Repeat("a", 1<<20) + `"}`)); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("oversized config: %v", err)
	}
}

func TestTypeErrorDoesNotEchoValue(t *testing.T) {
	_, err := Parse(strings.NewReader(`{"admin_token": ["` + adminTok + `"]}`))
	if err == nil || strings.Contains(err.Error(), adminTok) {
		t.Fatalf("err = %v", err)
	}
}

func TestSecretsNeverPrinted(t *testing.T) {
	m := base()
	m["homepage_token"] = homeTok
	m["telegram"] = map[string]any{"bot_token": botTok, "default_chat_id": 1}
	c := mustParse(t, m)
	js, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	outputs := []string{
		fmt.Sprintf("%v", c), fmt.Sprintf("%+v", c), fmt.Sprintf("%#v", c), fmt.Sprintf("%s", c.Telegram.BotToken),
		fmt.Sprintf("%+v", *c.Telegram), fmt.Sprintf("%#v", *c.Telegram), fmt.Sprintf("%v", c.Agents), fmt.Sprintf("%x", c.Telegram.BotToken),
		string(js),
	}
	secrets := []string{adminTok, homeTok, agentTok, botTok, sha(adminTok), sha(homeTok), sha(agentTok)}
	for _, out := range outputs {
		for _, s := range secrets {
			if strings.Contains(out, s) {
				t.Fatalf("output leaks a secret: %s", out)
			}
		}
	}
	if !strings.Contains(string(js), "[REDACTED]") {
		t.Fatalf("telegram token not redacted in JSON: %s", js)
	}
	if c.Telegram.BotToken.IsZero() || NewSecret("").IsZero() == false {
		t.Fatal("IsZero")
	}
}

func TestLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "relay.json")
	b, _ := json.Marshal(base())
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil || c.ProjectID != "home" {
		t.Fatalf("Load: %v", err)
	}
	if _, err := Load(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Fatal("Load of a missing file succeeded")
	}
}

func TestSecureCookies(t *testing.T) {
	if mustParse(t, base()).SecureCookies {
		t.Fatal("secure_cookies defaults to true")
	}
	m := base()
	m["secure_cookies"] = true
	if !mustParse(t, m).SecureCookies {
		t.Fatal("secure_cookies: true not applied")
	}
	m["secure_cookies"] = "yes"
	wantErr(t, m, "secure_cookies")
}

func TestTrustedProxies(t *testing.T) {
	c := mustParse(t, base())
	if len(c.ClientIP.Trusted) != 0 || c.ClientIP.Header != ratelimit.HeaderXForwardedFor {
		t.Fatalf("default ClientIP = %+v, want no trusted proxy and X-Forwarded-For", c.ClientIP)
	}
	m := base()
	m["trusted_proxies"] = []any{"127.0.0.1", "10.0.0.0/8", "2001:db8::/48"}
	c = mustParse(t, m)
	var got []string
	for _, p := range c.ClientIP.Trusted {
		got = append(got, p.String())
	}
	if want := []string{"127.0.0.1/32", "10.0.0.0/8", "2001:db8::/48"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("trusted proxies = %v, want %v", got, want)
	}
	for _, bad := range []any{[]any{"10.0.0.0/8", "nope"}, []any{""}, []any{"10.0.0.0/33"}, "10.0.0.0/8", []any{8}, []any{"::/0"}} {
		m["trusted_proxies"] = bad
		wantErr(t, m, "trusted_proxies")
	}
	m["trusted_proxies"] = []any{"10.0.0.0/8", "garbage"}
	wantErr(t, m, "trusted_proxies[1]")
}

func TestClientIPHeader(t *testing.T) {
	m := base()
	m["client_ip_header"] = "forwarded"
	wantErr(t, m, "client_ip_header") // without trusted_proxies it would do nothing
	m["trusted_proxies"] = []any{"192.0.2.1"}
	for in, want := range map[string]ratelimit.ClientIPHeader{
		"x-forwarded-for": ratelimit.HeaderXForwardedFor,
		"forwarded":       ratelimit.HeaderForwarded,
		"Forwarded":       ratelimit.HeaderForwarded,
	} {
		m["client_ip_header"] = in
		if got := mustParse(t, m).ClientIP.Header; got != want {
			t.Errorf("client_ip_header %q = %v, want %v", in, got, want)
		}
	}
	for _, bad := range []any{"x-real-ip", 1} {
		m["client_ip_header"] = bad
		wantErr(t, m, "client_ip_header")
	}
}

func TestSessionBinding(t *testing.T) {
	plain := mustParse(t, base())
	m := base()
	delete(m, "admin_token")
	m["admin_token_sha256"] = sha(adminTok)
	hashed := mustParse(t, m)
	if plain.SessionBinding() != hashed.SessionBinding() {
		t.Fatal("the binding depends on how the admin token is given")
	}
	m = base()
	m["admin_token"] = "another-admin-token-0123"
	if plain.SessionBinding() == mustParse(t, m).SessionBinding() {
		t.Fatal("another admin token has the same binding")
	}
	// Domain-separated: neither the token nor its plain SHA-256.
	b := plain.SessionBinding()
	if hex.EncodeToString(b[:]) == sha(adminTok) || strings.Contains(string(b[:]), adminTok) {
		t.Fatal("the binding is the token or its plain SHA-256")
	}
	want := sha256.Sum256(append([]byte("zeroaggro/session-binding/v1\x00"), plain.admin[:]...))
	if b != want {
		t.Fatalf("binding = %x, want sha256(tag || admin digest) %x", b, want)
	}
}

// update_feed (issue #115) is passed through as it is: fleet.NewFeedCache
// validates the URL and interval at startup. Unknown keys are rejected
// like everywhere else.
func TestUpdateFeed(t *testing.T) {
	if c := mustParse(t, base()); c.UpdateFeed != (UpdateFeed{}) {
		t.Fatalf("default update_feed = %+v, want zero (feed on, defaults)", c.UpdateFeed)
	}
	m := base()
	m["update_feed"] = map[string]any{"url": "https://updates.example.org/feed", "check_interval_sec": 7200, "disabled": true}
	want := UpdateFeed{URL: "https://updates.example.org/feed", CheckInterval: 2 * time.Hour, Disabled: true}
	if c := mustParse(t, m); c.UpdateFeed != want {
		t.Fatalf("update_feed = %+v, want %+v", c.UpdateFeed, want)
	}
	m["update_feed"] = map[string]any{"interval": 60}
	wantErr(t, m, "interval")
}
