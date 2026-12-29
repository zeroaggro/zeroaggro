package config

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

const haToken2 = "ha-Rotated-T0ken-fedcba9876543210"

// haCollector is a Home Assistant collector "home".
func haCollector(t *testing.T) map[string]any {
	return map[string]any{"id": "home", "home_assistant": haBlock(writeSecret(t, haToken+"\n"))}
}

// withHA returns a config with collectors and sinks.
func withHA(collectors []any, sinks ...any) map[string]any {
	m := withSinks(sinks...)
	m["collectors"] = collectors
	return m
}

func haSink(block map[string]any) map[string]any {
	return map[string]any{"id": "ha", "type": "home_assistant", "route_tags": []any{"home"}, "home_assistant": block}
}

// standaloneHA is a sink block with its own connection.
func standaloneHA(t *testing.T, tok string) map[string]any {
	return map[string]any{"url": "https://ha.home.arpa:8123/", "token_file": writeSecret(t, tok)}
}

func wantHASinkErr(t *testing.T, m map[string]any, substr string) {
	t.Helper()
	_, err := parse(t, m)
	if err == nil || !strings.Contains(err.Error(), substr) {
		t.Fatalf("err = %v, want it to contain %q", err, substr)
	}
	for _, s := range []string{haToken, haToken2} {
		if strings.Contains(err.Error(), s) {
			t.Fatalf("error leaks the token: %v", err)
		}
	}
}

func TestHomeAssistantSinkCollectorRef(t *testing.T) {
	c := mustParse(t, withHA([]any{haCollector(t)},
		haSink(map[string]any{"collector": "home", "notify_service": "notify.mobile_app_pixel_8"})))
	s := c.Sinks[0]
	if s.ID != "home_assistant:ha" || s.Type != SinkHomeAssistant || s.HomeAssistant == nil {
		t.Fatalf("sink = %+v", s)
	}
	h := s.HomeAssistant
	if h.Collector != "home" || h.NotifyService != "notify.mobile_app_pixel_8" {
		t.Fatalf("block = %v", h)
	}
	// The collector's compiled connection itself, not a copy.
	if h.Conn != c.Collectors[0].HomeAssistant.Connection() {
		t.Fatal("connection not reused")
	}
	if got := fmt.Sprint(h); got != `config.HomeAssistantSink{Origin:"https://ha.home.arpa:8123", Collector:"home", NotifyService:"notify.mobile_app_pixel_8"}` {
		t.Fatalf("String = %s", got)
	}
}

func TestHomeAssistantSinkStandalone(t *testing.T) {
	c := mustParse(t, withSinks(haSink(standaloneHA(t, haToken+"\n"))))
	h := c.Sinks[0].HomeAssistant
	if h == nil || h.Collector != "" || h.NotifyService != "" || h.Conn.WebSocketURL() != "https://ha.home.arpa:8123/api/websocket" {
		t.Fatalf("block = %v", h)
	}

	t.Setenv("ZA_TEST_HA_SINK_TOKEN", haToken)
	env := map[string]any{"url": "http://ha.lan:8123", "allow_insecure_http": true, "token_env": "ZA_TEST_HA_SINK_TOKEN"}
	if c := mustParse(t, withSinks(haSink(env))); c.Sinks[0].HomeAssistant.Conn.Origin() != "http://ha.lan:8123" {
		t.Fatalf("env sink = %v", c.Sinks[0].HomeAssistant)
	}
}

func TestHomeAssistantSinkNeverPrintsToken(t *testing.T) {
	c := mustParse(t, withHA([]any{haCollector(t)},
		haSink(map[string]any{"collector": "home"}),
		map[string]any{"id": "ha2", "type": "home_assistant", "home_assistant": standaloneHA(t, haToken2)}))
	var outs []string
	for _, s := range c.Sinks {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
			outs = append(outs, fmt.Sprintf(verb, s), fmt.Sprintf(verb, s.HomeAssistant), fmt.Sprintf(verb, *s.HomeAssistant))
		}
		var buf bytes.Buffer
		slog.New(slog.NewTextHandler(&buf, nil)).Info("x", "block", s.HomeAssistant, "deref", *s.HomeAssistant, "sink", s)
		outs = append(outs, buf.String())
	}
	outs = append(outs, fmt.Sprintf("%+v", c), fmt.Sprintf("%#v", c))
	for _, out := range outs {
		for _, tok := range []string{haToken, haToken2} {
			if strings.Contains(out, tok) || strings.Contains(out, fmt.Sprintf("%x", tok)) {
				t.Fatalf("prints the token: %s", out)
			}
		}
	}
}

func TestHomeAssistantSinkErrors(t *testing.T) {
	imap := map[string]any{"id": "mail", "imap": imapBlock(writeSecret(t, "pw"))}
	cols := []any{haCollector(t), imap}
	const blk = "sinks[0].home_assistant."
	own := func(mod func(b map[string]any)) map[string]any {
		b := standaloneHA(t, haToken)
		mod(b)
		return b
	}
	cases := []struct {
		name  string
		block map[string]any
		want  string
	}{
		{"neither", map[string]any{}, blk + "collector: set collector"},
		{"only notify", map[string]any{"notify_service": "notify.x"}, blk + "collector: set collector"},
		{"both", own(func(b map[string]any) { b["collector"] = "home" }), blk + "url: not allowed with collector"},
		{"collector and allow_insecure_http", map[string]any{"collector": "home", "allow_insecure_http": true}, blk + "allow_insecure_http: not allowed with collector"},
		{"collector and empty url", map[string]any{"collector": "home", "url": ""}, blk + "url: not allowed with collector"},
		{"collector and false allow_insecure_http", map[string]any{"collector": "home", "allow_insecure_http": false}, blk + "allow_insecure_http: not allowed"},
		{"collector and empty token_env", map[string]any{"collector": "home", "token_env": ""}, blk + "token_env: not allowed"},
		{"collector and ca_file", map[string]any{"collector": "home", "ca_file": "/x"}, blk + "ca_file: not allowed"},
		{"collector and server_name", map[string]any{"collector": "home", "server_name": "ha"}, blk + "server_name: not allowed"},
		{"collector and URL", map[string]any{"collector": "home", "URL": "https://other.example:8123"}, blk + "URL: unknown field; field names are case-sensitive, use \"url\""},
		{"Collector and url", map[string]any{"Collector": "home", "url": "https://other.example:8123", "token_file": "/nonexistent"}, blk + "Collector: unknown field; field names are case-sensitive, use \"collector\""},
		{"Token_File", map[string]any{"url": "https://ha.lan", "Token_File": "/x"}, blk + "Token_File: unknown field; field names are case-sensitive, use \"token_file\""},
		{"Notify_Service", map[string]any{"collector": "home", "Notify_Service": "notify.x"}, blk + "Notify_Service: unknown field"},
		{"inline Token", map[string]any{"collector": "home", "Token": haToken}, blk + "Token: unknown field; field names are case-sensitive, use \"token\""},
		{"empty collector and url", map[string]any{"collector": "", "url": "https://ha.lan"}, blk + "url: not allowed with collector"},
		{"unknown collector", map[string]any{"collector": "nope"}, blk + `collector: no collector with id "nope"`},
		{"non-HA collector", map[string]any{"collector": "mail"}, blk + `collector: collector "mail" is not a Home Assistant collector`},
		{"inline token", own(func(b map[string]any) { b["token"] = haToken }), blk + "token: inline secrets are not accepted; use token_file or token_env"},
		{"inline access_token", map[string]any{"collector": "home", "access_token": haToken}, blk + "access_token: inline secrets are not accepted; use token_file or token_env"},
		{"no token", own(func(b map[string]any) { delete(b, "token_file") }), blk + "token: token_file or token_env is required"},
		{"no url", own(func(b map[string]any) { delete(b, "url") }), blk + "url: is required"},
		{"http without opt-in", own(func(b map[string]any) { b["url"] = "http://ha.lan:8123" }), blk + "url: http sends the token in cleartext"},
		{"bad notify charset", map[string]any{"collector": "home", "notify_service": "notify.Mobile-App"}, blk + "notify_service: must be"},
		{"notify other domain", map[string]any{"collector": "home", "notify_service": "light.turn_on"}, blk + "notify_service: must be"},
		{"notify bare", map[string]any{"collector": "home", "notify_service": "mobile_app_pixel"}, blk + "notify_service: must be"},
		{"notify persistent_notification", map[string]any{"collector": "home", "notify_service": "notify.persistent_notification"},
			blk + "notify_service: must not be notify.persistent_notification"},
		{"unknown field", map[string]any{"collector": "home", "service": "notify.x"}, `json: unknown field "service"`},
		{"collector rules field", map[string]any{"collector": "home", "presets": map[string]any{}}, `json: unknown field "presets"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { wantHASinkErr(t, withHA(cols, haSink(tc.block)), tc.want) })
	}
	t.Run("not an object", func(t *testing.T) {
		wantHASinkErr(t, withSinks(map[string]any{"id": "ha", "type": "home_assistant", "home_assistant": nil}), "sinks[0].home_assistant: must be an object")
	})
	t.Run("collector after sinks is still found", func(t *testing.T) {
		// Collectors are parsed first whatever the JSON order.
		mustParse(t, withHA([]any{haCollector(t)}, haSink(map[string]any{"collector": "home"})))
	})
}

func TestHomeAssistantSinkTarget(t *testing.T) {
	ref := mustParse(t, withHA([]any{haCollector(t)}, haSink(map[string]any{"collector": "home", "notify_service": "notify.a"}))).Sinks[0]
	own := mustParse(t, withSinks(haSink(standaloneHA(t, haToken)))).Sinks[0]
	rotated := mustParse(t, withSinks(haSink(map[string]any{"url": "HTTPS://HA.home.arpa:8123", "token_file": writeSecret(t, haToken2)}))).Sinks[0]
	other := mustParse(t, withSinks(haSink(map[string]any{"url": "https://ha2.home.arpa:8123", "token_file": writeSecret(t, haToken)}))).Sinks[0]
	prefixed := mustParse(t, withSinks(haSink(map[string]any{"url": "https://ha.home.arpa:8123/ha/", "token_file": writeSecret(t, haToken)}))).Sinks[0]

	if ref.Target() != own.Target() {
		t.Error("collector reference and own connection to the same URL differ")
	}
	if own.Target() != rotated.Target() {
		t.Error("token rotation (or URL spelling) changed the target")
	}
	if own.Target() == other.Target() || own.Target() == prefixed.Target() {
		t.Error("another instance has the same target")
	}
	if want := targetFingerprint("home_assistant", "https://ha.home.arpa:8123/api/websocket"); own.Target() != want {
		t.Errorf("target %s, want %s", own.Target(), want)
	}
	for _, p := range ref.targetParts() {
		if strings.Contains(p, haToken) || strings.Contains(p, "notify") {
			t.Fatalf("target part %q", p)
		}
	}
}
