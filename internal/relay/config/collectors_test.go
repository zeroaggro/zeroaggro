package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const imapPass = "imap-Pa55word-0123"

// writeSecret writes content to a temp file and returns its path.
func writeSecret(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func imapBlock(pwFile string) map[string]any {
	return map[string]any{
		"host":          "imap.example.org",
		"username":      "alerts@example.org",
		"password_file": pwFile,
		"rules": []any{map[string]any{
			"name": "backup-failed", "subject_regex": `^Backup (?P<job>\S+) failed`,
			"severity": "critical", "title": "Backup {job} failed", "stable_key": "backup:{job}",
		}},
	}
}

func withCollector(c map[string]any) map[string]any {
	m := base()
	m["collectors"] = []any{c}
	return m
}

// wantCollectorErr checks that the config fails with substr and that no
// error text contains the IMAP password.
func wantCollectorErr(t *testing.T, m map[string]any, substr string) {
	t.Helper()
	_, err := parse(t, m)
	if err == nil || !strings.Contains(err.Error(), substr) {
		t.Fatalf("err = %v, want it to contain %q", err, substr)
	}
	if strings.Contains(err.Error(), imapPass) {
		t.Fatalf("error leaks the secret: %v", err)
	}
}

func TestCollectorDefaults(t *testing.T) {
	pw := writeSecret(t, imapPass+"\n")
	c := mustParse(t, withCollector(map[string]any{"id": "mail", "imap": imapBlock(pw)}))
	if len(c.Collectors) != 1 {
		t.Fatalf("collectors = %+v", c.Collectors)
	}
	got := c.Collectors[0]
	if got.ID != "mail" || got.Name != "mail" || got.Interval != 300*time.Second || got.IMAP == nil {
		t.Fatalf("collector = %+v", got)
	}
	if got.IMAP.Addr() != "imap.example.org:993" {
		t.Fatalf("addr = %s", got.IMAP.Addr())
	}
	outs := []string{fmt.Sprintf("%v", c), fmt.Sprintf("%+v", got), fmt.Sprintf("%#v", got)}
	// The compiled imap block holds the real Secret in an unexported field,
	// where fmt cannot call its redacting methods.
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
		outs = append(outs, fmt.Sprintf(verb, got.IMAP), fmt.Sprintf(verb, *got.IMAP))
	}
	for _, out := range outs {
		if strings.Contains(out, imapPass) {
			t.Fatalf("config prints the password: %s", out)
		}
	}
}

func TestCollectorFull(t *testing.T) {
	t.Setenv("ZA_TEST_IMAP_PW", imapPass)
	block := imapBlock("")
	delete(block, "password_file")
	block["password_env"] = "ZA_TEST_IMAP_PW"
	block["tls"] = "starttls"
	block["folders"] = []any{"INBOX", "Backups"}
	c := mustParse(t, withCollector(map[string]any{
		"id": "mail", "name": "Mailbox", "interval_sec": 120, "route_tags": []any{"ops", "mail"}, "imap": block,
	}))
	got := c.Collectors[0]
	if got.Name != "Mailbox" || got.Interval != 2*time.Minute || strings.Join(got.RouteTags, ",") != "mail,ops" {
		t.Fatalf("collector = %+v", got)
	}
	if got.IMAP.Addr() != "imap.example.org:143" || strings.Join(got.IMAP.Folders(), ",") != "INBOX,Backups" {
		t.Fatalf("imap = %s %v", got.IMAP.Addr(), got.IMAP.Folders())
	}
}

func TestSecretRefFile(t *testing.T) {
	for _, tc := range []struct {
		name, content string
		ok            bool
		want          string
	}{
		{"plain", imapPass, true, ""},
		{"trailing LF", imapPass + "\n", true, ""},
		{"trailing CRLF", imapPass + "\r\n", true, ""},
		{"two newlines", imapPass + "\n\n", false, "control characters"},
		{"empty", "", false, "is empty"},
		{"only newline", "\n", false, "is empty"},
		{"inner newline", "abc\n" + imapPass, false, "control characters"},
		{"too long", strings.Repeat("x", MaxSecretFileBytes+1), false, "more than 4096 bytes"},
		{"max", strings.Repeat("x", MaxSecretFileBytes) + "\r\n", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := writeSecret(t, tc.content)
			m := withCollector(map[string]any{"id": "mail", "imap": imapBlock(p)})
			if tc.ok {
				mustParse(t, m)
				v, err := readSecretFile(p)
				if err != nil || strings.ContainsAny(v, "\r\n") {
					t.Fatalf("readSecretFile = %q, %v", v, err)
				}
				return
			}
			wantCollectorErr(t, m, "collectors[0].imap.password_file: ")
			wantCollectorErr(t, m, tc.want)
			wantCollectorErr(t, m, p) // names the file
		})
	}
	m := withCollector(map[string]any{"id": "mail", "imap": imapBlock(filepath.Join(t.TempDir(), "missing"))})
	wantCollectorErr(t, m, "collectors[0].imap.password_file: ")
}

func TestSecretRefEnv(t *testing.T) {
	envBlock := func(name string) map[string]any {
		b := imapBlock("")
		delete(b, "password_file")
		b["password_env"] = name
		return withCollector(map[string]any{"id": "mail", "imap": b})
	}
	t.Setenv("ZA_TEST_EMPTY", "")
	wantCollectorErr(t, envBlock("ZA_TEST_EMPTY"), "collectors[0].imap.password_env: environment variable ZA_TEST_EMPTY is empty")
	wantCollectorErr(t, envBlock("ZA_TEST_SURELY_UNSET_9f2c"), "environment variable ZA_TEST_SURELY_UNSET_9f2c is not set")

	t.Setenv("ZA_TEST_PW", imapPass)
	both := imapBlock(writeSecret(t, imapPass))
	both["password_env"] = "ZA_TEST_PW"
	wantCollectorErr(t, withCollector(map[string]any{"id": "mail", "imap": both}), "set either password_file or password_env, not both")

	none := imapBlock("")
	delete(none, "password_file")
	wantCollectorErr(t, withCollector(map[string]any{"id": "mail", "imap": none}), "password_file or password_env is required")

	inline := imapBlock(writeSecret(t, imapPass))
	inline["password"] = imapPass
	wantCollectorErr(t, withCollector(map[string]any{"id": "mail", "imap": inline}), "collectors[0].imap.password: inline secrets are not accepted; use password_file or password_env")
}

func TestCollectorErrors(t *testing.T) {
	pw := writeSecret(t, imapPass)
	mod := func(f func(c, imap map[string]any)) map[string]any {
		block := imapBlock(pw)
		c := map[string]any{"id": "mail", "imap": block}
		f(c, block)
		return withCollector(c)
	}
	cases := []struct {
		name string
		m    map[string]any
		want string
	}{
		{"unknown kind", mod(func(c, _ map[string]any) { delete(c, "imap"); c["zigbee"] = map[string]any{} }),
			`collectors[0]: unknown field or collector kind "zigbee" (kinds: home_assistant, imap)`},
		{"no kind", mod(func(c, _ map[string]any) { delete(c, "imap") }), "collectors[0]: needs exactly one collector kind block (one of: home_assistant, imap)"},
		{"two kinds", mod(func(c, _ map[string]any) { c["home_assistant"] = map[string]any{} }), "collectors[0]: needs exactly one collector kind block"},
		{"null kind", mod(func(c, _ map[string]any) { c["imap"] = nil }), "collectors[0].imap: must be an object"},
		{"not an object", withCollector(nil), "collectors[0]: must be an object"},
		{"unknown imap field", mod(func(_, b map[string]any) { b["hots"] = "x" }), `collectors[0]: json: unknown field "hots"`},
		{"bad id", mod(func(c, _ map[string]any) { c["id"] = "a/b" }), "collectors[0].id: "},
		{"interval low", mod(func(c, _ map[string]any) { c["interval_sec"] = 59 }), "collectors[0].interval_sec: must be in [60, 86400]"},
		{"interval high", mod(func(c, _ map[string]any) { c["interval_sec"] = 86401 }), "collectors[0].interval_sec"},
		{"route tag", mod(func(c, _ map[string]any) { c["route_tags"] = []any{"Ops"} }), "collectors[0].route_tags[0]"},
		{"type error", mod(func(_, b map[string]any) { b["port"] = imapPass }), `field "imap.port"`},
		{"bad regex", mod(func(_, b map[string]any) {
			b["rules"] = []any{map[string]any{"name": "x", "subject_regex": "(", "severity": "info", "title": "t"}}
		}), "collectors[0].imap.rules[0].subject_regex: invalid regular expression"},
		{"unknown placeholder", mod(func(_, b map[string]any) {
			b["rules"] = []any{map[string]any{"name": "x", "subject_regex": "a", "severity": "info", "title": "{nope}"}}
		}), "collectors[0].imap.rules[0].title: unknown placeholder {nope}"},
		{"unknown rule field", mod(func(_, b map[string]any) {
			b["rules"] = []any{map[string]any{"name": "x", "subject_regex": "a", "severity": "info", "title": "t", "colour": "red"}}
		}), `unknown field "colour"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { wantCollectorErr(t, tc.m, tc.want) })
	}

	two := base()
	two["collectors"] = []any{
		map[string]any{"id": "mail", "imap": imapBlock(pw)},
		map[string]any{"id": "mail", "imap": imapBlock(pw)},
	}
	wantCollectorErr(t, two, `collectors[1].id: duplicate collector id "mail"`)
}

const haToken = "ha-LongLived-T0ken-abcdef0123456789"

func haBlock(tokFile string) map[string]any {
	return map[string]any{
		"url":        "https://ha.home.arpa:8123",
		"token_file": tokFile,
		"presets":    map[string]any{"unavailable": map[string]any{}},
	}
}

// wantHAErr checks that the config fails with substr and that no error
// text contains the token.
func wantHAErr(t *testing.T, block map[string]any, substr string) {
	t.Helper()
	_, err := parse(t, withCollector(map[string]any{"id": "home", "home_assistant": block}))
	if err == nil || !strings.Contains(err.Error(), substr) {
		t.Fatalf("err = %v, want it to contain %q", err, substr)
	}
	if strings.Contains(err.Error(), haToken) {
		t.Fatalf("error leaks the token: %v", err)
	}
}

func TestHomeAssistantCollector(t *testing.T) {
	tok := writeSecret(t, haToken+"\n")
	c := mustParse(t, withCollector(map[string]any{"id": "home", "route_tags": []any{"home"}, "home_assistant": haBlock(tok)}))
	got := c.Collectors[0]
	if got.HomeAssistant == nil || got.IMAP != nil {
		t.Fatalf("collector = %+v", got)
	}
	if got.HomeAssistant.Origin() != "https://ha.home.arpa:8123" || got.HomeAssistant.WebSocketURL() != "https://ha.home.arpa:8123/api/websocket" {
		t.Fatalf("urls = %s %s", got.HomeAssistant.Origin(), got.HomeAssistant.WebSocketURL())
	}
	// The compiled block holds the real Secret in an unexported field,
	// where fmt cannot call its redacting methods.
	outs := []string{fmt.Sprintf("%v", c), fmt.Sprintf("%+v", c), fmt.Sprintf("%#v", c), fmt.Sprintf("%+v", got), fmt.Sprintf("%#v", got)}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
		outs = append(outs, fmt.Sprintf(verb, got.HomeAssistant), fmt.Sprintf(verb, *got.HomeAssistant), fmt.Sprintf(verb, got))
	}
	for _, out := range outs {
		if strings.Contains(out, haToken) || strings.Contains(out, fmt.Sprintf("%x", haToken)) {
			t.Fatalf("config prints the token: %s", out)
		}
	}

	t.Setenv("ZA_TEST_HA_TOKEN", haToken)
	env := haBlock("")
	delete(env, "token_file")
	env["token_env"] = "ZA_TEST_HA_TOKEN"
	if c := mustParse(t, withCollector(map[string]any{"id": "home", "home_assistant": env})); c.Collectors[0].HomeAssistant == nil {
		t.Fatal("token_env: no settings")
	}
}

func TestHomeAssistantCollectorErrors(t *testing.T) {
	tok := writeSecret(t, haToken)
	mod := func(f func(b map[string]any)) map[string]any {
		b := haBlock(tok)
		f(b)
		return b
	}
	cases := []struct {
		name string
		b    map[string]any
		want string
	}{
		{"inline token", mod(func(b map[string]any) { b["token"] = haToken }),
			"collectors[0].home_assistant.token: inline secrets are not accepted; use token_file or token_env"},
		{"inline access_token", mod(func(b map[string]any) { b["access_token"] = haToken }),
			"collectors[0].home_assistant.access_token: inline secrets are not accepted"},
		{"no token", mod(func(b map[string]any) { delete(b, "token_file") }),
			"collectors[0].home_assistant.token: token_file or token_env is required"},
		{"both token refs", mod(func(b map[string]any) { b["token_env"] = "X" }), "set either token_file or token_env, not both"},
		{"missing env", mod(func(b map[string]any) { delete(b, "token_file"); b["token_env"] = "ZA_TEST_UNSET_VAR_53" }),
			"collectors[0].home_assistant.token_env: environment variable ZA_TEST_UNSET_VAR_53 is not set"},
		{"http", mod(func(b map[string]any) { b["url"] = "http://ha.local:8123" }), "collectors[0].home_assistant.url: http sends the token in cleartext"},
		{"unknown field", mod(func(b map[string]any) { b["verify"] = false }), `json: unknown field "verify"`},
		{"bad rule", mod(func(b map[string]any) {
			b["rules"] = []any{map[string]any{"name": "x", "select": map[string]any{}, "condition": map[string]any{"states": []any{"on"}}, "severity": "warn", "title": "t"}}
		}), "collectors[0].home_assistant.rules[0].select: needs at least one of"},
		{"unknown rule field", mod(func(b map[string]any) {
			b["rules"] = []any{map[string]any{"name": "x", "when": 1}}
		}), `unknown field "when"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { wantHAErr(t, tc.b, tc.want) })
	}
}
