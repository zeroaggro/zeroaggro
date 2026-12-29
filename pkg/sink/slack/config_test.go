package slack

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

const (
	botToken   = "xoxb-1234-SECRETBOT"
	channelID  = "C0123ABCD45"
	teamID     = "T0001AAA"
	hookID     = "B0002BBB"
	hookSecret = "SECRETHOOK0123456789abcdef"
)

var hookURL = "https://hooks.slack.com/services/" + teamID + "/" + hookID + "/" + hookSecret

func TestParseWebhookURL(t *testing.T) {
	w, err := ParseWebhookURL(hookURL)
	if err != nil {
		t.Fatal(err)
	}
	if w != (WebhookPath{Team: teamID, Hook: hookID, Secret: hookSecret}) {
		t.Fatalf("parsed %+v", w)
	}
	if _, err := ParseWebhookURL("https://HOOKS.slack.com/services/" + teamID + "/" + hookID + "/" + hookSecret); err != nil {
		t.Errorf("upper-case host: %v", err)
	}
	p := "/services/" + teamID + "/" + hookID + "/" + hookSecret
	bad := []string{
		"",
		"http://hooks.slack.com" + p,
		"https://hooks.slack.com:443" + p,
		"https://hooks.slack.com:" + p,
		"https://user@hooks.slack.com" + p,
		"https://user:pw@hooks.slack.com" + p,
		"https://hooks.slack.com" + p + "?x=1",
		"https://hooks.slack.com" + p + "?",
		"https://hooks.slack.com" + p + "#f",
		"https://hooks.slack.com" + p + "#",
		"https://hooks.slack.com" + p + "/",
		"https://evil.com" + p,
		"https://hooks.slack.com.evil.com" + p,
		"https://slack.com" + p,
		"https://hooks.slack.com/services/" + teamID + "/" + hookID,
		"https://hooks.slack.com/services/" + teamID + "/" + hookID + "/" + hookSecret + "/x",
		"https://hooks.slack.com/services//" + teamID + "/" + hookID + "/" + hookSecret,
		"https://hooks.slack.com/workflows/" + teamID + "/" + hookID + "/" + hookSecret,
		"https://hooks.slack.com/services/t0001/" + hookID + "/" + hookSecret,
		"https://hooks.slack.com/services/T/" + hookID + "/" + hookSecret,
		"https://hooks.slack.com/services/" + hookID + "/" + teamID + "/" + hookSecret,
		"https://hooks.slack.com/services/" + teamID + "/" + hookID + "/sec-ret",
		"https://hooks.slack.com/services/" + teamID + "/" + hookID + "/" + strings.Repeat("a", 65),
		"https://hooks.slack.com/services/" + teamID + "/" + hookID + "/%41bc",
		"https://hooks.slack.com/services/" + teamID + "/" + hookID + "%2F" + hookSecret,
		"https://hooks.slack.com/services/" + teamID + "/../" + hookID + "/" + hookSecret,
		"hooks.slack.com" + p,
	}
	for _, raw := range bad {
		_, err := ParseWebhookURL(raw)
		if err == nil {
			t.Errorf("ParseWebhookURL(%q) accepted", raw)
			continue
		}
		if strings.Contains(err.Error(), hookSecret) || strings.Contains(err.Error(), teamID) || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("error quotes the URL: %v", err)
		}
	}
}

func TestConfigValidate(t *testing.T) {
	good := []Config{
		{Bot: &Bot{Token: botToken, ChannelID: channelID}},
		{Bot: &Bot{Token: botToken, ChannelID: "G01234567"}},
		{Bot: &Bot{Token: botToken, ChannelID: "D0123ABCD"}},
		{Webhook: &WebhookPath{Team: teamID, Hook: hookID, Secret: hookSecret}},
	}
	for _, c := range good {
		if err := c.Validate(); err != nil {
			t.Errorf("%v: %v", c, err)
		}
	}
	bad := []Config{
		{},
		{Bot: &Bot{Token: botToken, ChannelID: channelID}, Webhook: &WebhookPath{Team: teamID, Hook: hookID, Secret: hookSecret}},
		{Bot: &Bot{Token: "", ChannelID: channelID}},
		{Bot: &Bot{Token: "xoxb-", ChannelID: channelID}},
		{Bot: &Bot{Token: "xoxp-1234-SECRETBOT", ChannelID: channelID}},
		{Bot: &Bot{Token: "xoxe.xoxb-1-SECRETBOT", ChannelID: channelID}},
		{Bot: &Bot{Token: "xoxb-12 34", ChannelID: channelID}},
		{Bot: &Bot{Token: "xoxb-1234\r\nX: y", ChannelID: channelID}},
		{Bot: &Bot{Token: "xoxb-1234\x00", ChannelID: channelID}},
		{Bot: &Bot{Token: "xoxb-ü", ChannelID: channelID}},
		{Bot: &Bot{Token: "xoxb-" + strings.Repeat("a", 300), ChannelID: channelID}},
		{Bot: &Bot{Token: botToken, ChannelID: ""}},
		{Bot: &Bot{Token: botToken, ChannelID: "#general"}},
		{Bot: &Bot{Token: botToken, ChannelID: "general"}},
		{Bot: &Bot{Token: botToken, ChannelID: "C0123ABC"}}, // 7 after the prefix
		{Bot: &Bot{Token: botToken, ChannelID: "c0123abcd45"}},
		{Bot: &Bot{Token: botToken, ChannelID: "U0123ABCD45"}},
		{Bot: &Bot{Token: botToken, ChannelID: "C0123ABCD45/x"}},
		{Webhook: &WebhookPath{Team: "X0001", Hook: hookID, Secret: hookSecret}},
		{Webhook: &WebhookPath{Team: teamID, Hook: "B", Secret: hookSecret}},
		{Webhook: &WebhookPath{Team: teamID, Hook: hookID, Secret: ""}},
		{Webhook: &WebhookPath{Team: teamID, Hook: hookID, Secret: "a/b"}},
	}
	for i, c := range bad {
		err := c.Validate()
		if err == nil {
			t.Errorf("config %d accepted", i)
			continue
		}
		for _, secret := range []string{"SECRETBOT", hookSecret, "1234"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("config %d: error quotes a secret: %v", i, err)
			}
		}
	}
}

func TestPrintingHidesSecrets(t *testing.T) {
	b := Bot{Token: botToken, ChannelID: channelID}
	w := WebhookPath{Team: teamID, Hook: hookID, Secret: hookSecret}
	cfgs := []any{b, &b, w, &w, Config{Bot: &b}, Config{Webhook: &w}}
	for _, v := range cfgs {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
			s := fmt.Sprintf(verb, v)
			if strings.Contains(s, "SECRETBOT") || strings.Contains(s, hookSecret) {
				t.Errorf("%s of %T leaks a secret: %s", verb, v, s)
			}
		}
	}
	if !strings.Contains(b.String(), channelID) || !strings.Contains(w.String(), teamID+"/"+hookID) {
		t.Errorf("String lost the public parts: %s, %s", b, w)
	}
}

func TestConfigErrorsNameUnsupportedTargets(t *testing.T) {
	err := Config{Bot: &Bot{Token: "xoxe.xoxb-1-SECRETBOT", ChannelID: channelID}}.Validate()
	if err == nil || !strings.Contains(err.Error(), "token rotation") || strings.Contains(err.Error(), "SECRETBOT") {
		t.Errorf("rotating token: %v", err)
	}
	_, err = ParseWebhookURL("https://hooks.slack-gov.com/services/" + teamID + "/" + hookID + "/" + hookSecret)
	if err == nil || !strings.Contains(err.Error(), "only hooks.slack.com is supported, not GovSlack") {
		t.Errorf("GovSlack: %v", err)
	}
}

// TestJSONAndLogsHideSecrets encodes the configs with encoding/json and
// logs them with both slog handlers.
func TestJSONAndLogsHideSecrets(t *testing.T) {
	b := Bot{Token: botToken, ChannelID: channelID}
	w := WebhookPath{Team: teamID, Hook: hookID, Secret: hookSecret}
	vals := []any{b, &b, w, &w, Config{Bot: &b}, Config{Webhook: &w}, &Config{Bot: &b}}
	leaks := func(s string) bool {
		return strings.Contains(s, "SECRET") || strings.Contains(s, "xoxb") || strings.Contains(s, "/services/")
	}
	for _, v := range vals {
		j, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if leaks(string(j)) {
			t.Errorf("json of %T leaks a secret: %s", v, j)
		}
		for _, h := range []func(*bytes.Buffer) slog.Handler{
			func(buf *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(buf, nil) },
			func(buf *bytes.Buffer) slog.Handler { return slog.NewTextHandler(buf, nil) },
		} {
			var buf bytes.Buffer
			slog.New(h(&buf)).Info("sink", "cfg", v)
			if leaks(buf.String()) || !strings.Contains(buf.String(), "redacted") {
				t.Errorf("log of %T: %s", v, buf.String())
			}
		}
	}
	j, _ := json.Marshal(b)
	if want := `{"channel_id":"` + channelID + `","token":"[redacted]"}`; string(j) != want {
		t.Errorf("json = %s, want %s", j, want)
	}
	j, _ = json.Marshal(w)
	if want := `{"team":"` + teamID + `","hook":"` + hookID + `","secret":"[redacted]"}`; string(j) != want {
		t.Errorf("json = %s, want %s", j, want)
	}
}

func TestValidTS(t *testing.T) {
	for _, s := range []string{"1700000000.000100", "1.1", "123456789012.123456789"} {
		if !validTS(s) {
			t.Errorf("validTS(%q) = false", s)
		}
	}
	for _, s := range []string{"", ".", "1.", ".1", "1", "1.1.1", "a.1", "1.a", "-1.1", "1234567890123.1", "1.1234567890", " 1.1", "1.1 "} {
		if validTS(s) {
			t.Errorf("validTS(%q) = true", s)
		}
	}
}
