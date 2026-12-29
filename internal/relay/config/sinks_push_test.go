package config

import (
	"encoding/pem"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zeroaggro/zeroaggro/pkg/sink/push"
	"github.com/zeroaggro/zeroaggro/pkg/sink/pushover"
)

// Fixed secrets of the push sink tests; no error may contain them.
const (
	ntfyTok     = "tk_ntfyAccessToken0123456789"
	gotifyTok   = "AgotifyAppToken.42"
	poUserKey   = "uQiRzpo4DXghDmr9QzzfQu27cmVRsG"
	poAPIToken  = "azGDORePK8gMaC0QOYAMyEEuzJnyUi"
	poUserKey2  = "uQiRzpo4DXghDmr9QzzfQu27cmVRsH"
	poAPIToken2 = "azGDORePK8gMaC0QOYAMyEEuzJnyUj"
)

var pushSecrets = []string{ntfyTok, gotifyTok, poUserKey, poAPIToken}

func ntfySink(t *testing.T) map[string]any {
	return map[string]any{
		"id": "phone", "type": "ntfy",
		"ntfy": map[string]any{"server_url": "http://ntfy.home.arpa:8090/", "topic": "za-home_1", "token_file": writeSecret(t, ntfyTok+"\n")},
	}
}

func gotifySink(t *testing.T) map[string]any {
	return map[string]any{
		"id": "gotify", "type": "gotify", "min_severity": "warn",
		"gotify": map[string]any{"server_url": "https://gotify.home.arpa", "app_token_file": writeSecret(t, gotifyTok)},
	}
}

func pushoverSink(t *testing.T) map[string]any {
	return map[string]any{
		"id": "po", "type": "pushover",
		"pushover": map[string]any{"user_key_file": writeSecret(t, poUserKey+"\n"), "api_token_file": writeSecret(t, poAPIToken)},
	}
}

// wantPushErr checks that the config fails with substr and that no error
// text contains a push secret.
func wantPushErr(t *testing.T, m map[string]any, substr string) {
	t.Helper()
	_, err := parse(t, m)
	if err == nil || !strings.Contains(err.Error(), substr) {
		t.Fatalf("err = %v, want it to contain %q", err, substr)
	}
	for _, s := range pushSecrets {
		if strings.Contains(err.Error(), s) {
			t.Fatalf("error leaks a secret: %v", err)
		}
	}
}

func TestPushSinksParseWithDefaults(t *testing.T) {
	c := mustParse(t, withSinks(ntfySink(t), gotifySink(t), pushoverSink(t)))
	if len(c.Sinks) != 3 {
		t.Fatalf("sinks: %+v", c.Sinks)
	}
	nt, gt, po := c.Sinks[0], c.Sinks[1], c.Sinks[2]
	if nt.ID != "ntfy:phone" || nt.Type != SinkNtfy || nt.Ntfy == nil {
		t.Fatalf("ntfy: %+v", nt)
	}
	nc := nt.Ntfy.Config()
	if nc.ServerURL != "http://ntfy.home.arpa:8090/" || nc.Topic != "za-home_1" || nc.Token != ntfyTok ||
		nc.Priorities != (push.Priorities{Info: 3, Warn: 4, Critical: 5}) || nt.Ntfy.RootCAs != nil {
		t.Fatalf("ntfy config: %+v", nt.Ntfy)
	}
	if gt.ID != "gotify:gotify" || gt.Gotify == nil {
		t.Fatalf("gotify: %+v", gt)
	}
	gc := gt.Gotify.Config()
	if gc.ServerURL != "https://gotify.home.arpa" || gc.AppToken != gotifyTok || gc.Priorities != (push.Priorities{Info: 2, Warn: 5, Critical: 8}) {
		t.Fatalf("gotify config: %+v", gt.Gotify)
	}
	if po.ID != "pushover:po" || po.Pushover == nil {
		t.Fatalf("pushover: %+v", po)
	}
	pc := po.Pushover.Config()
	if pc.UserKey != poUserKey || pc.APIToken != poAPIToken || pc.Device != "" || pc.Emergency != nil ||
		pc.Priorities != (push.Priorities{Info: -1, Warn: 0, Critical: 1}) {
		t.Fatalf("pushover config: device %q emergency %v priorities %+v", pc.Device, pc.Emergency, pc.Priorities)
	}
	// Secrets never print, nor does the ntfy topic (on a public server it
	// is the read credential).
	for _, s := range c.Sinks {
		out := fmt.Sprintf("%+v %#v", s, s)
		switch {
		case s.Ntfy != nil:
			out += fmt.Sprintf("%v %+v %#v %s", *s.Ntfy, *s.Ntfy, *s.Ntfy, s.Ntfy)
			if strings.Contains(out, "za-home_1") {
				t.Fatalf("ntfy sink prints its topic: %s", out)
			}
		case s.Gotify != nil:
			out += fmt.Sprintf("%+v %#v", *s.Gotify, *s.Gotify)
		case s.Pushover != nil:
			out += fmt.Sprintf("%+v %#v", *s.Pushover, *s.Pushover)
		}
		for _, sec := range pushSecrets {
			if strings.Contains(out, sec) {
				t.Fatalf("sink %s prints a secret: %s", s.ID, out)
			}
		}
	}
}

func TestPushSinksParseFull(t *testing.T) {
	srv := httptest.NewTLSServer(nil)
	defer srv.Close()
	ca := writeSecret(t, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})))
	t.Setenv("ZA_TEST_NTFY_TOKEN", ntfyTok)
	t.Setenv("ZA_TEST_GOTIFY_TOKEN", gotifyTok)
	t.Setenv("ZA_TEST_PO_USER", poUserKey)
	t.Setenv("ZA_TEST_PO_TOKEN", poAPIToken)
	nt := map[string]any{"id": "phone", "type": "ntfy", "ntfy": map[string]any{
		"server_url": "https://ntfy.sh", "topic": "t", "token_env": "ZA_TEST_NTFY_TOKEN", "ca_file": ca,
		"priorities": map[string]any{"info": 1, "warn": 2, "critical": 5},
	}}
	gt := map[string]any{"id": "g", "type": "gotify", "gotify": map[string]any{
		"server_url": "http://10.0.0.5", "app_token_env": "ZA_TEST_GOTIFY_TOKEN", "ca_file": ca,
		"priorities": map[string]any{"info": 0, "warn": 4, "critical": 10},
	}}
	po := map[string]any{"id": "po", "type": "pushover", "pushover": map[string]any{
		"user_key_env": "ZA_TEST_PO_USER", "api_token_env": "ZA_TEST_PO_TOKEN", "device": "pixel_8-a",
		"priorities": map[string]any{"info": -2, "warn": 1, "critical": 1},
		"emergency":  map[string]any{"retry_sec": 60, "expire_sec": 3600},
	}}
	c := mustParse(t, withSinks(nt, gt, po))
	if n := c.Sinks[0].Ntfy; n.Config().Token != ntfyTok || n.RootCAs == nil || n.Config().Priorities != (push.Priorities{Info: 1, Warn: 2, Critical: 5}) {
		t.Fatalf("ntfy: %+v", n)
	}
	if g := c.Sinks[1].Gotify; g.Config().AppToken != gotifyTok || g.RootCAs == nil || g.Config().Priorities != (push.Priorities{Info: 0, Warn: 4, Critical: 10}) {
		t.Fatalf("gotify: %+v", g)
	}
	pc := c.Sinks[2].Pushover.Config()
	if pc.UserKey != poUserKey || pc.APIToken != poAPIToken || pc.Device != "pixel_8-a" ||
		pc.Emergency == nil || *pc.Emergency != (pushover.Emergency{RetrySec: 60, ExpireSec: 3600}) ||
		pc.Priorities != (push.Priorities{Info: -2, Warn: 1, Critical: 1}) {
		t.Fatalf("pushover: %+v", pc)
	}
}

// A priorities block may set only some severities; the others keep the
// kind's defaults.
func TestPushSinksPartialPriorities(t *testing.T) {
	nt := ntfySink(t)
	nt["ntfy"].(map[string]any)["priorities"] = map[string]any{"critical": 4}
	c := mustParse(t, withSinks(nt))
	if p := c.Sinks[0].Ntfy.Config().Priorities; p != (push.Priorities{Info: 3, Warn: 4, Critical: 4}) {
		t.Fatalf("priorities %+v", p)
	}
}

// ntfy's token is optional.
func TestNtfySinkWithoutToken(t *testing.T) {
	nt := ntfySink(t)
	delete(nt["ntfy"].(map[string]any), "token_file")
	c := mustParse(t, withSinks(nt))
	if !c.Sinks[0].Ntfy.Token.IsZero() || c.Sinks[0].Ntfy.Config().Token != "" {
		t.Fatal("ntfy without a token got one")
	}
}

func TestPushSinksErrors(t *testing.T) {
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
		// Inline secrets.
		{"inline ntfy token", func(t *testing.T) []any {
			return []any{set(ntfySink(t), []string{"ntfy", "token"}, ntfyTok)}
		}, "sinks[0].ntfy.token: inline secrets are not accepted; use token_file or token_env"},
		{"inline gotify app_token", func(t *testing.T) []any {
			return []any{set(gotifySink(t), []string{"gotify", "app_token"}, gotifyTok)}
		}, "sinks[0].gotify.app_token: inline secrets are not accepted; use app_token_file or app_token_env"},
		{"inline pushover user_key", func(t *testing.T) []any {
			return []any{set(pushoverSink(t), []string{"pushover", "user_key"}, poUserKey)}
		}, "sinks[0].pushover.user_key: inline secrets are not accepted; use user_key_file or user_key_env"},
		{"inline pushover api_token", func(t *testing.T) []any {
			return []any{set(pushoverSink(t), []string{"pushover", "api_token"}, poAPIToken)}
		}, "sinks[0].pushover.api_token: inline secrets are not accepted; use api_token_file or api_token_env"},

		// Both _file and _env.
		{"ntfy token both", func(t *testing.T) []any {
			return []any{set(ntfySink(t), []string{"ntfy", "token_env"}, "ZA_X")}
		}, "sinks[0].ntfy.token: set either token_file or token_env, not both"},
		{"gotify token both", func(t *testing.T) []any {
			return []any{set(gotifySink(t), []string{"gotify", "app_token_env"}, "ZA_X")}
		}, "sinks[0].gotify.app_token: set either app_token_file or app_token_env, not both"},
		{"pushover user key both", func(t *testing.T) []any {
			return []any{set(pushoverSink(t), []string{"pushover", "user_key_env"}, "ZA_X")}
		}, "sinks[0].pushover.user_key: set either user_key_file or user_key_env, not both"},
		{"pushover api token both", func(t *testing.T) []any {
			return []any{set(pushoverSink(t), []string{"pushover", "api_token_env"}, "ZA_X")}
		}, "sinks[0].pushover.api_token: set either api_token_file or api_token_env, not both"},

		// Missing required secrets.
		{"gotify no token", func(t *testing.T) []any {
			return []any{set(gotifySink(t), []string{"gotify", "app_token_file"}, nil)}
		}, "sinks[0].gotify.app_token: app_token_file or app_token_env is required"},
		{"pushover no user key", func(t *testing.T) []any {
			return []any{set(pushoverSink(t), []string{"pushover", "user_key_file"}, nil)}
		}, "sinks[0].pushover.user_key: user_key_file or user_key_env is required"},
		{"pushover no api token", func(t *testing.T) []any {
			return []any{set(pushoverSink(t), []string{"pushover", "api_token_file"}, nil)}
		}, "sinks[0].pushover.api_token: api_token_file or api_token_env is required"},
		{"ntfy unset token env", func(t *testing.T) []any {
			nt := set(ntfySink(t), []string{"ntfy", "token_file"}, nil)
			return []any{set(nt, []string{"ntfy", "token_env"}, "ZA_TEST_UNSET_VAR_145")}
		}, "sinks[0].ntfy.token_env: environment variable ZA_TEST_UNSET_VAR_145 is not set"},
		{"gotify missing token file", func(t *testing.T) []any {
			return []any{set(gotifySink(t), []string{"gotify", "app_token_file"}, t.TempDir()+"/nope")}
		}, "sinks[0].gotify.app_token_file:"},

		// Secret formats.
		{"ntfy token with a space", func(t *testing.T) []any {
			return []any{set(ntfySink(t), []string{"ntfy", "token_file"}, writeSecret(t, "tk with space"))}
		}, "sinks[0].ntfy.token: must be at most"},
		{"pushover short user key", func(t *testing.T) []any {
			return []any{set(pushoverSink(t), []string{"pushover", "user_key_file"}, writeSecret(t, "uShort"))}
		}, "sinks[0].pushover.user_key: must be 30 of"},
		{"pushover bad api token", func(t *testing.T) []any {
			return []any{set(pushoverSink(t), []string{"pushover", "api_token_file"}, writeSecret(t, strings.Repeat("-", 30)))}
		}, "sinks[0].pushover.api_token: must be 30 of"},

		// Targets.
		{"ntfy bad topic", func(t *testing.T) []any {
			return []any{set(ntfySink(t), []string{"ntfy", "topic"}, "no/slashes")}
		}, "sinks[0].ntfy.topic: must be 1 to 64 of"},
		{"ntfy empty topic", func(t *testing.T) []any { return []any{set(ntfySink(t), []string{"ntfy", "topic"}, nil)} }, "sinks[0].ntfy.topic: must be"},
		{"ntfy long topic", func(t *testing.T) []any {
			return []any{set(ntfySink(t), []string{"ntfy", "topic"}, strings.Repeat("a", 65))}
		}, "sinks[0].ntfy.topic: must be"},
		{"ntfy no server", func(t *testing.T) []any { return []any{set(ntfySink(t), []string{"ntfy", "server_url"}, nil)} }, "sinks[0].ntfy.server_url: is required"},
		{"ntfy server with query", func(t *testing.T) []any {
			return []any{set(ntfySink(t), []string{"ntfy", "server_url"}, "https://ntfy.sh/?auth=x")}
		}, "sinks[0].ntfy.server_url: must not contain a query"},
		{"gotify ftp server", func(t *testing.T) []any {
			return []any{set(gotifySink(t), []string{"gotify", "server_url"}, "ftp://gotify")}
		}, "sinks[0].gotify.server_url: must use https"},
		{"gotify server with userinfo", func(t *testing.T) []any {
			return []any{set(gotifySink(t), []string{"gotify", "server_url"}, "https://u:p@gotify")}
		}, "sinks[0].gotify.server_url: must not contain userinfo"},
		{"pushover bad device", func(t *testing.T) []any {
			return []any{set(pushoverSink(t), []string{"pushover", "device"}, "my phone")}
		}, "sinks[0].pushover.device: must be at most 25 of"},
		{"pushover long device", func(t *testing.T) []any {
			return []any{set(pushoverSink(t), []string{"pushover", "device"}, strings.Repeat("d", 26))}
		}, "sinks[0].pushover.device: must be"},

		// Priorities.
		{"ntfy priority too high", func(t *testing.T) []any {
			return []any{set(ntfySink(t), []string{"ntfy", "priorities"}, map[string]any{"critical": 6})}
		}, "sinks[0].ntfy.priorities.critical: must be between 1 and 5"},
		{"ntfy priority zero", func(t *testing.T) []any {
			return []any{set(ntfySink(t), []string{"ntfy", "priorities"}, map[string]any{"info": 0})}
		}, "sinks[0].ntfy.priorities.info: must be between 1 and 5"},
		{"gotify priority too high", func(t *testing.T) []any {
			return []any{set(gotifySink(t), []string{"gotify", "priorities"}, map[string]any{"warn": 11})}
		}, "sinks[0].gotify.priorities.warn: must be between 0 and 10"},
		{"gotify priority negative", func(t *testing.T) []any {
			return []any{set(gotifySink(t), []string{"gotify", "priorities"}, map[string]any{"info": -1})}
		}, "sinks[0].gotify.priorities.info: must be between 0 and 10"},
		{"pushover emergency priority", func(t *testing.T) []any {
			return []any{set(pushoverSink(t), []string{"pushover", "priorities"}, map[string]any{"critical": 2})}
		}, "sinks[0].pushover.priorities.critical: must be between -2 and 1"},
		{"pushover priority too low", func(t *testing.T) []any {
			return []any{set(pushoverSink(t), []string{"pushover", "priorities"}, map[string]any{"info": -3})}
		}, "sinks[0].pushover.priorities.info: must be between -2 and 1"},
		{"unknown priority", func(t *testing.T) []any {
			return []any{set(ntfySink(t), []string{"ntfy", "priorities"}, map[string]any{"error": 3})}
		}, `json: unknown field "error"`},

		// Emergency.
		{"emergency retry too low", func(t *testing.T) []any {
			return []any{set(pushoverSink(t), []string{"pushover", "emergency"}, map[string]any{"retry_sec": 29, "expire_sec": 600})}
		}, "sinks[0].pushover.emergency.retry_sec: must be between 30 and 3600"},
		{"emergency retry too high", func(t *testing.T) []any {
			return []any{set(pushoverSink(t), []string{"pushover", "emergency"}, map[string]any{"retry_sec": 3601, "expire_sec": 10800})}
		}, "sinks[0].pushover.emergency.retry_sec: must be between 30 and 3600"},
		{"emergency expire below retry", func(t *testing.T) []any {
			return []any{set(pushoverSink(t), []string{"pushover", "emergency"}, map[string]any{"retry_sec": 60, "expire_sec": 59})}
		}, "sinks[0].pushover.emergency.expire_sec: must be between retry_sec and 10800"},
		{"emergency expire too high", func(t *testing.T) []any {
			return []any{set(pushoverSink(t), []string{"pushover", "emergency"}, map[string]any{"retry_sec": 60, "expire_sec": 10801})}
		}, "sinks[0].pushover.emergency.expire_sec: must be between retry_sec and 10800"},
		{"emergency empty", func(t *testing.T) []any {
			return []any{set(pushoverSink(t), []string{"pushover", "emergency"}, map[string]any{})}
		}, "sinks[0].pushover.emergency.retry_sec: must be between 30 and 3600"},

		// Fields that are not the kind's.
		{"pushover has no server_url", func(t *testing.T) []any {
			return []any{set(pushoverSink(t), []string{"pushover", "server_url"}, "https://api.pushover.net")}
		}, `sinks[0]: json: unknown field "server_url"`},
		{"pushover has no ca_file", func(t *testing.T) []any {
			return []any{set(pushoverSink(t), []string{"pushover", "ca_file"}, "/x.pem")}
		}, `sinks[0]: json: unknown field "ca_file"`},
		{"bad ntfy ca_file", func(t *testing.T) []any {
			return []any{set(ntfySink(t), []string{"ntfy", "ca_file"}, writeSecret(t, "no pem"))}
		}, "sinks[0].ntfy.ca_file:"},
		{"bad gotify ca_file", func(t *testing.T) []any {
			return []any{set(gotifySink(t), []string{"gotify", "ca_file"}, writeSecret(t, "no pem"))}
		}, "sinks[0].gotify.ca_file:"},

		// IDs and blocks.
		{"duplicate id across push kinds", func(t *testing.T) []any {
			return []any{ntfySink(t), set(pushoverSink(t), []string{"id"}, "phone")}
		}, `sinks[1].id: duplicate sink id "phone"`},
		{"duplicate id with a webhook", func(t *testing.T) []any {
			return []any{webhookSink(t), set(gotifySink(t), []string{"id"}, "nas")}
		}, `sinks[1].id: duplicate sink id "nas"`},
		{"kind block mismatch", func(t *testing.T) []any { return []any{set(ntfySink(t), []string{"type"}, "gotify")} }, `sinks[0].ntfy: does not match type "gotify"`},
		{"null block", func(t *testing.T) []any {
			return []any{map[string]any{"id": "x", "type": "gotify", "gotify": nil}}
		}, "sinks[0].gotify: must be an object"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wantPushErr(t, withSinks(c.sinks(t)...), c.substr)
		})
	}
}
