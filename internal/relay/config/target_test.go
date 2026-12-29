package config

import (
	"strings"
	"testing"

	"github.com/zeroaggro/zeroaggro/internal/relay/haclient"
	"github.com/zeroaggro/zeroaggro/pkg/sink/email"
	"github.com/zeroaggro/zeroaggro/pkg/sink/telegram"
)

func TestSinkTargets(t *testing.T) {
	tg := func(token, base string, chat int64) string {
		return Sink{Telegram: &TelegramSink{BotToken: NewSecret(token), APIBaseURL: base, ChatID: chat}}.Target()
	}
	hook := func(url, secret string) string {
		return Sink{Webhook: &WebhookSink{URL: url, Secret: NewSecret(secret)}}.Target()
	}
	mail := func(from, host, pw string, to ...string) string {
		return Sink{Email: &EmailSink{To: to, SMTP: email.SMTPConfig{From: from, Host: host}, Password: NewSecret(pw)}}.Target()
	}
	same := []struct {
		name string
		a, b string
	}{
		{"telegram token rotation of the same bot", tg("123:AAA", "", 5), tg("123:BBB", "", 5)},
		{"telegram default base URL", tg("123:AAA", "", 5), tg("123:AAA", telegram.DefaultBaseURL, 5)},
		{"telegram base URL trailing slash", tg("123:AAA", "https://h", 5), tg("123:AAA", "https://h//", 5)},
		{"legacy and sinks[] chat", tg("123:AAA", "", 5), (&Telegram{BotToken: NewSecret("123:CCC")}).ChatTarget(5)},
		{"webhook secret rotation", hook("https://h/x", "s1"), hook("https://h/x", "s2")},
		{"email recipients order and case", mail("r@x", "h", "p", "a@x", "B@x"), mail("r@x", "h", "p", "b@X", "a@x")},
		{"email SMTP server and password", mail("r@x", "h1", "p1", "a@x"), mail("r@x", "h2", "p2", "a@x")},
	}
	for _, c := range same {
		if c.a != c.b {
			t.Errorf("%s: fingerprints differ", c.name)
		}
	}
	differ := []struct {
		name string
		a, b string
	}{
		{"telegram chat", tg("123:AAA", "", 5), tg("123:AAA", "", 6)},
		{"telegram bot", tg("123:AAA", "", 5), tg("124:AAA", "", 5)},
		{"telegram API base URL", tg("123:AAA", "", 5), tg("123:AAA", "http://local", 5)},
		{"webhook URL", hook("https://h/x", "s"), hook("https://h/y", "s")},
		{"email sender", mail("r@x", "h", "p", "a@x"), mail("s@x", "h", "p", "a@x")},
		{"email recipients", mail("r@x", "h", "p", "a@x"), mail("r@x", "h", "p", "a@x", "b@x")},
		{"kinds", hook("x", "s"), mail("x", "h", "p")},
	}
	for _, c := range differ {
		if c.a == c.b {
			t.Errorf("%s: fingerprints are equal", c.name)
		}
	}
	// A token without the bot ID part is never hashed: it fingerprints like
	// an empty bot ID.
	if tg("secrettoken", "", 5) != tg("othersecret", "", 5) {
		t.Error("a token without ':' reached the fingerprint")
	}
	if fp := tg("123:AAA", "", 5); len(fp) != 64 || strings.Trim(fp, "0123456789abcdef") != "" {
		t.Errorf("not a hex SHA-256: %q", fp)
	}
}

func TestPushSinkTargets(t *testing.T) {
	nt := func(server, topic, token string) Sink {
		return Sink{Ntfy: &NtfySink{ServerURL: server, Topic: topic, Token: NewSecret(token)}}
	}
	gt := func(server, token string) Sink {
		return Sink{Gotify: &GotifySink{ServerURL: server, AppToken: NewSecret(token)}}
	}
	po := func(user, token, device string) Sink {
		return Sink{Pushover: &PushoverSink{UserKey: NewSecret(user), APIToken: NewSecret(token), Device: device}}
	}
	same := []struct {
		name string
		a, b Sink
	}{
		{"ntfy token rotation", nt("https://n", "t", "tk1"), nt("https://n", "t", "tk2")},
		{"ntfy token added", nt("https://n", "t", ""), nt("https://n", "t", "tk1")},
		{"ntfy trailing slash", nt("https://n/", "t", ""), nt("https://n", "t", "")},
		{"gotify trailing slash", gt("https://g/x//", "A1"), gt("https://g/x", "A1")},
		{"pushover api token rotation", po(poUserKey, poAPIToken, "d"), po(poUserKey, poAPIToken2, "d")},
	}
	for _, c := range same {
		if c.a.Target() != c.b.Target() {
			t.Errorf("%s: fingerprints differ", c.name)
		}
	}
	differ := []struct {
		name string
		a, b Sink
	}{
		{"ntfy server", nt("https://n", "t", ""), nt("https://m", "t", "")},
		{"ntfy topic", nt("https://n", "t", ""), nt("https://n", "u", "")},
		{"gotify server", gt("https://g", "A"), gt("http://g", "A")},
		{"gotify app token (another application)", gt("https://g", "A1"), gt("https://g", "A2")},
		{"pushover user key", po(poUserKey, poAPIToken, ""), po(poUserKey2, poAPIToken, "")},
		{"pushover device", po(poUserKey, poAPIToken, ""), po(poUserKey, poAPIToken, "phone")},
		{"ntfy vs gotify", nt("https://n", "t", ""), gt("https://n", "")},
	}
	for _, c := range differ {
		if c.a.Target() == c.b.Target() {
			t.Errorf("%s: fingerprints are equal", c.name)
		}
	}
	// The canonical strings hashed into the fingerprints hold no secret:
	// Pushover's user key is itself only hashed in.
	for _, s := range []Sink{nt("https://n", "t", ntfyTok), gt("https://g", gotifyTok), po(poUserKey, poAPIToken, "phone")} {
		parts := strings.Join(s.targetParts(), "|")
		for _, sec := range pushSecrets {
			if strings.Contains(parts, sec) {
				t.Errorf("target parts %q contain a secret", parts)
			}
		}
		if fp := s.Target(); len(fp) != 64 || strings.Trim(fp, "0123456789abcdef") != "" {
			t.Errorf("not a hex SHA-256: %q", fp)
		}
	}
}

// TestTargetFingerprintsPinned freezes every kind's fingerprint. The values
// are stored in sink_targets: a change here makes every upgraded relay
// forget its delivery state and repost every open issue, so it must be a
// deliberate decision, never a refactor. The values of the kinds that
// predate the push kinds (telegram, webhook, email) are those of the
// fingerprint code before #145.
// haSinkTarget is the fingerprint of a home_assistant sink to url.
func haSinkTarget(t *testing.T, url string) string {
	t.Helper()
	conn, err := haclient.Config{URL: url}.Compile(NewSecret(haToken))
	if err != nil {
		t.Fatal(err)
	}
	return Sink{HomeAssistant: &HomeAssistantSink{Conn: conn, NotifyService: "notify.x"}}.Target()
}

func TestTargetFingerprintsPinned(t *testing.T) {
	tg := func(token, base string, chat int64) Sink {
		return Sink{Telegram: &TelegramSink{BotToken: NewSecret(token), APIBaseURL: base, ChatID: chat}}
	}
	cases := []struct {
		name string
		got  string
		want string
	}{
		{"telegram default base URL", tg("123456:AAA-secret", "", -1001234567890).Target(),
			"d6a7a85a77d1349a2bd9684dfaccae2ddc14f902ee40567575addeff1e36905f"},
		{"telegram custom base URL with trailing slash", tg("123456:AAA-secret", "http://tg.local:8081/", 42).Target(),
			"43db930e54f84ffd9bfb91682e1a7334bc6879b976479efedc16dbb18c486b65"},
		{"telegram token without a bot ID", tg("nocolontoken", "", 42).Target(),
			"25979a3c1550adaae06922476179f67288139ca1650f7e90215626edc61e4d4a"},
		{"legacy telegram chat", (&Telegram{BotToken: NewSecret("654321:BBB")}).ChatTarget(7),
			"7f6b9e2d26df84ffb259dbd34fc05e7e68c2a18bfc7ae430cc101a90193ece93"},
		{"webhook", Sink{Webhook: &WebhookSink{URL: "https://nas.lan/hook", Secret: NewSecret("s")}}.Target(),
			"e514c82298d34a20f85d36c495cf0881583cd1220aeb10b0d9b6e251f0d8a223"},
		{"email", Sink{Email: &EmailSink{
			To: []string{"Ops@Example.org", "alice@example.org"}, SMTP: email.SMTPConfig{From: "relay@example.org", Host: "smtp.lan"},
		}}.Target(), "f293ffd1a58970dd0655d16e59790abe9f46f3a9307c6ce4af93e7af7b1d8084"},
		{"ntfy", Sink{Ntfy: &NtfySink{ServerURL: "https://ntfy.lan/", Topic: "zeroaggro-alerts", Token: NewSecret(ntfyTok)}}.Target(),
			"38564ea687fa4fa9c420c6a5c4baa6040a998fed2d167bf30e4fca9ac0ba9fa9"},
		{"gotify", Sink{Gotify: &GotifySink{ServerURL: "https://gotify.lan/", AppToken: NewSecret(gotifyTok)}}.Target(),
			"ed76d2422dcc94eac25a03713c57176d64988ef7a9b3bb9517643e64e32798b2"},
		{"pushover with device", Sink{Pushover: &PushoverSink{UserKey: NewSecret(poUserKey), APIToken: NewSecret(poAPIToken), Device: "phone"}}.Target(),
			"7e355e538c0adfc01eb6f03f7bd1f88170104855c76d2d633338a5291e920946"},
		{"home_assistant", haSinkTarget(t, "https://HA.home.arpa:8123/"),
			"414eaec7d19d18c363eb72882ba9b6d14d70b279c268c9fa8bee5a82ad262571"},
		{"pushover all devices", Sink{Pushover: &PushoverSink{UserKey: NewSecret(poUserKey), APIToken: NewSecret(poAPIToken)}}.Target(),
			"ed04a1fa0213cd87af164c2017a0733554347801267f4ecd7baeb68f32bf029c"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s: fingerprint %s, want %s (a changed fingerprint resets every relay's delivery state)", c.name, c.got, c.want)
		}
	}
}
