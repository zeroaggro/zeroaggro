package config

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

const cloudTok = "za_ag_cloud-token-0123456789"

func withCloud(t *testing.T, over map[string]any) map[string]any {
	t.Helper()
	block := map[string]any{"url": "https://app.example.org/", "token_file": writeSecret(t, cloudTok+"\n")}
	for k, v := range over {
		if v == nil {
			delete(block, k)
		} else {
			block[k] = v
		}
	}
	m := base()
	m["cloud"] = block
	return m
}

func TestCloudIsOffByDefault(t *testing.T) {
	if c := mustParse(t, base()); c.Cloud != nil {
		t.Fatalf("Cloud = %+v without a cloud block", c.Cloud)
	}
}

func TestCloud(t *testing.T) {
	c := mustParse(t, withCloud(t, nil)).Cloud
	if c == nil || c.URL != "https://app.example.org" || c.Token.Reveal() != cloudTok || c.Interval != time.Minute || c.Hostname != "" {
		t.Fatalf("defaults: %+v", c)
	}
	t.Setenv("RELAY_CLOUD_TOKEN", cloudTok)
	c = mustParse(t, withCloud(t, map[string]any{
		"url": "http://127.0.0.1:8081", "allow_insecure_http": true, "token_file": nil, "token_env": "RELAY_CLOUD_TOKEN",
		"interval_sec": 10, "hostname": "attic",
	})).Cloud
	if c.URL != "http://127.0.0.1:8081" || c.Token.Reveal() != cloudTok || c.Interval != 10*time.Second || c.Hostname != "attic" {
		t.Fatalf("full: %+v", c)
	}
	for _, s := range []string{fmt.Sprintf("%v", c), fmt.Sprintf("%+v", *c), fmt.Sprintf("%#v", *c)} {
		if strings.Contains(s, cloudTok) {
			t.Fatalf("printing the config leaks the token: %s", s)
		}
	}
}

func TestCloudErrors(t *testing.T) {
	cases := []struct {
		name string
		over map[string]any
		want string
	}{
		{"no url", map[string]any{"url": nil}, "cloud.url"},
		{"plain http", map[string]any{"url": "http://app.example.org"}, "allow_insecure_http"},
		{"other scheme", map[string]any{"url": "ftp://app.example.org", "allow_insecure_http": true}, "cloud.url"},
		{"credentials in url", map[string]any{"url": "https://u:" + cloudTok + "@app.example.org"}, "cloud.url"},
		{"query", map[string]any{"url": "https://app.example.org/?t=" + cloudTok}, "cloud.url"},
		{"no token", map[string]any{"token_file": nil}, "cloud.token"},
		{"both tokens", map[string]any{"token_env": "X"}, "cloud.token"},
		{"inline token", map[string]any{"token": cloudTok}, "use token_file or token_env"},
		{"short token", map[string]any{"token_file": writeSecret(t, "short")}, "cloud.token"},
		{"token with a space", map[string]any{"token_file": writeSecret(t, "za_ag_0123456789 abcdef")}, "cloud.token"},
		{"token of an agent", map[string]any{"token_file": writeSecret(t, agentTok)}, "cloud.token"},
		{"interval too short", map[string]any{"interval_sec": 9}, "cloud.interval_sec"},
		{"interval too long", map[string]any{"interval_sec": 3601}, "cloud.interval_sec"},
		{"long hostname", map[string]any{"hostname": strings.Repeat("h", 256)}, "cloud.hostname"},
		{"control character", map[string]any{"hostname": "a\nb"}, "cloud.hostname"},
		{"unknown field", map[string]any{"tokn_file": "x"}, "tokn_file"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := withCloud(t, c.over)
			wantErr(t, m, c.want)
			if _, err := parse(t, m); strings.Contains(err.Error(), cloudTok) {
				t.Fatalf("error leaks the token: %v", err)
			}
		})
	}
}
