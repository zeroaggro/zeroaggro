package discord

import (
	"fmt"
	"strings"
	"testing"
)

func TestParseWebhookURL(t *testing.T) {
	const tok = "SECRETTOKEN_abc-XYZ09"
	ok := []struct {
		raw string
		id  string
	}{
		{"https://discord.com/api/webhooks/1183920493818347520/" + tok, "1183920493818347520"},
		{"https://discordapp.com/api/webhooks/1/" + tok, "1"},
		{"https://ptb.discord.com/api/v10/webhooks/42/" + tok, "42"},
		{"https://canary.discord.com/api/v9/webhooks/42/" + tok, "42"},
		{"https://Discord.com/api/webhooks/42/" + tok, "42"},
		{"HTTPS://discord.com/api/webhooks/42/" + tok, "42"},
		{"https://discord.com/api/webhooks/18446744073709551615/" + tok, "18446744073709551615"},
	}
	for _, tc := range ok {
		id, token, err := ParseWebhookURL(tc.raw)
		if err != nil || id != tc.id || token != tok {
			t.Errorf("ParseWebhookURL(%q) = %q, %q, %v", tc.raw, id, token, err)
		}
	}
	bad := []string{
		"",
		"http://discord.com/api/webhooks/42/" + tok,
		"https://evil.com/api/webhooks/42/" + tok,
		"https://discord.com.evil.com/api/webhooks/42/" + tok,
		"https://evil.discord.com/api/webhooks/42/" + tok,
		"https://discord.com:443/api/webhooks/42/" + tok,
		"https://user:pw@discord.com/api/webhooks/42/" + tok,
		"https://SECRETTOKEN@discord.com/api/webhooks/42/" + tok,
		"https://discord.com/api/webhooks/42/" + tok + "?wait=true",
		"https://discord.com/api/webhooks/42/" + tok + "?",
		"https://discord.com/api/webhooks/42/" + tok + "#x",
		"https://discord.com/api/webhooks/42/" + tok + "/",
		"https://discord.com/api/webhooks/42/" + tok + "/messages/1",
		"https://discord.com/api/webhooks/042/" + tok,
		"https://discord.com/api/webhooks/0/" + tok,
		"https://discord.com/api/webhooks/abc/" + tok,
		"https://discord.com/api/webhooks/18446744073709551616/" + tok,
		"https://discord.com/api/webhooks/123456789012345678901/" + tok,
		"https://discord.com/api/webhooks/42/",
		"https://discord.com/api/webhooks/42/SECRET.TOKEN",
		"https://discord.com/api/webhooks/42/SECRET%2FTOKEN",
		"https://discord.com/api/webhooks/42/" + strings.Repeat("S", 101),
		"https://discord.com/api/vx/webhooks/42/" + tok,
		"https://discord.com/api/v1000/webhooks/42/" + tok,
		"https://discord.com/webhooks/42/" + tok,
		"https://discord.com/API/webhooks/42/" + tok,
		"https://discord.com//api/webhooks/42/" + tok,
		"discord.com/api/webhooks/42/" + tok,
		" https://discord.com/api/webhooks/42/" + tok,
	}
	for _, raw := range bad {
		_, _, err := ParseWebhookURL(raw)
		if err == nil {
			t.Errorf("ParseWebhookURL(%q) succeeded", raw)
			continue
		}
		if strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "/42/") {
			t.Errorf("error for %q leaks the URL: %v", raw, err)
		}
	}
}

func TestConfigValidate(t *testing.T) {
	good := []Config{
		{Webhook: &Webhook{ID: "42", Token: "SECRETTOKEN"}},
		{Bot: &Bot{Token: "MTE4.SECRET_bot-tok", ChannelID: "1183920493818347520"}},
	}
	for _, c := range good {
		if err := c.Validate(); err != nil {
			t.Errorf("Validate(%v) = %v", c, err)
		}
	}
	bad := []Config{
		{},
		{Webhook: &Webhook{ID: "42", Token: "SECRETTOKEN"}, Bot: &Bot{Token: "SECRETBOT", ChannelID: "1"}},
		{Webhook: &Webhook{ID: "", Token: "SECRETTOKEN"}},
		{Webhook: &Webhook{ID: "42", Token: ""}},
		{Webhook: &Webhook{ID: "42", Token: "SECRET TOKEN"}},
		{Bot: &Bot{Token: "", ChannelID: "1"}},
		{Bot: &Bot{Token: "SECRET BOT", ChannelID: "1"}},
		{Bot: &Bot{Token: "SECRET\nBOT", ChannelID: "1"}},
		{Bot: &Bot{Token: "SECRETBÖT", ChannelID: "1"}},
		{Bot: &Bot{Token: "SECRETBOT", ChannelID: "01"}},
		{Bot: &Bot{Token: "SECRETBOT", ChannelID: ""}},
	}
	for _, c := range bad {
		err := c.Validate()
		if err == nil {
			t.Errorf("Validate(%v) succeeded", c)
			continue
		}
		if strings.Contains(err.Error(), "SECRET") {
			t.Errorf("Validate error leaks a token: %v", err)
		}
	}
}

func TestConfigPrintingHidesTokens(t *testing.T) {
	w := &Webhook{ID: "42", Token: "SECRETTOKEN"}
	b := &Bot{Token: "SECRETBOT", ChannelID: "7"}
	for _, v := range []any{w, *w, b, *b, Config{Webhook: w}, Config{Bot: b}} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
			if s := fmt.Sprintf(verb, v); strings.Contains(s, "SECRET") {
				t.Errorf("Sprintf(%q) = %q leaks a token", verb, s)
			}
		}
	}
}
