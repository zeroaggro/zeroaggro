package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector/hacoll"
	"github.com/zeroaggro/zeroaggro/internal/relay/collector/imapcoll"
	"github.com/zeroaggro/zeroaggro/internal/relay/config"
	"github.com/zeroaggro/zeroaggro/internal/relay/engine"
	"github.com/zeroaggro/zeroaggro/internal/relay/haclient/haclienttest"
	"github.com/zeroaggro/zeroaggro/pkg/mail/mailtest"
	"github.com/zeroaggro/zeroaggro/pkg/sink/webhook"
)

// loadExample parses relay.example.json with its password_file and
// token_file pointed at temporary files (the example names system paths).
func loadExample(t *testing.T) *config.Config {
	t.Helper()
	data, err := os.ReadFile("relay.example.json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("relay.example.json: %v", err)
	}
	pw := filepath.Join(t.TempDir(), "imap-password")
	if err := os.WriteFile(pw, []byte("example-password\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	imap := m["collectors"].([]any)[0].(map[string]any)["imap"].(map[string]any)
	if imap["password_file"] != "/etc/zeroaggro/imap-password" {
		t.Fatalf("example password_file = %v", imap["password_file"])
	}
	imap["password_file"] = pw
	tok := filepath.Join(t.TempDir(), "ha-token")
	if err := os.WriteFile(tok, []byte("example-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ha := m["collectors"].([]any)[1].(map[string]any)["home_assistant"].(map[string]any)
	if ha["token_file"] != "/etc/zeroaggro/ha-token" {
		t.Fatalf("example token_file = %v", ha["token_file"])
	}
	ha["token_file"] = tok
	// The sinks' secret and CA files.
	sinks := m["sinks"].([]any)
	wh := sinks[0].(map[string]any)["webhook"].(map[string]any)
	if wh["secret_file"] != "/etc/zeroaggro/webhook-secret" || wh["ca_file"] != "/etc/zeroaggro/home-ca.pem" {
		t.Fatalf("example webhook files = %v, %v", wh["secret_file"], wh["ca_file"])
	}
	wh["secret_file"] = writeTemp(t, "webhook-secret", "whsec_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\n")
	wh["ca_file"] = writeTemp(t, "home-ca.pem", string(testCAPEM(t)))
	smtp := sinks[1].(map[string]any)["email"].(map[string]any)["smtp"].(map[string]any)
	if smtp["password_file"] != "/etc/zeroaggro/smtp-password" {
		t.Fatalf("example smtp password_file = %v", smtp["password_file"])
	}
	smtp["password_file"] = writeTemp(t, "smtp-password", "example-smtp-password\n")
	tg := sinks[2].(map[string]any)["telegram"].(map[string]any)
	if tg["bot_token_file"] != "/etc/zeroaggro/telegram-bot-token" {
		t.Fatalf("example bot_token_file = %v", tg["bot_token_file"])
	}
	tg["bot_token_file"] = writeTemp(t, "telegram-bot-token", "123456:example-token\n")
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Parse(strings.NewReader(string(out)))
	if err != nil {
		t.Fatalf("relay.example.json: %v", err)
	}
	return cfg
}

// The relay does not start while the host updater's swap is cut off: after
// its step 3 there is no relay.db, and opening the store would create an
// empty one under the live name.
func TestRelayRefusesToStartDuringASwap(t *testing.T) {
	cfg := loadExample(t)
	cfg.DBPath = filepath.Join(t.TempDir(), "relay.db")
	if err := os.WriteFile(cfg.DBPath+".swap", []byte(`{"failed":"failed_v1_2_0","snapshot":"pre_v1_2_0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := openStore(t.Context(), cfg)
	if err == nil {
		st.Close()
		t.Fatal("the relay opened its store with a swap journal")
	}
	if !strings.Contains(err.Error(), "relay.db.swap exists") || !strings.Contains(err.Error(), "swap_failed") {
		t.Errorf("error %q", err)
	}
	if _, err := os.Lstat(cfg.DBPath); !os.IsNotExist(err) {
		t.Fatalf("relay.db was created: %v", err)
	}
	// Once the swap is finished, it starts.
	if err := os.Remove(cfg.DBPath + ".swap"); err != nil {
		t.Fatal(err)
	}
	st, err = openStore(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
}

func TestExampleConfigIsValid(t *testing.T) {
	cfg := loadExample(t)
	if cfg.Telegram == nil || len(cfg.Agents) != 1 || len(cfg.Collectors) != 2 || len(cfg.Sinks) != 5 {
		t.Fatalf("example config: %+v", cfg)
	}
}

func TestCollectorSpecs(t *testing.T) {
	cfg := loadExample(t)
	specs := collectorSpecs(cfg, slog.New(slog.DiscardHandler))
	if len(specs) != 2 {
		t.Fatalf("specs = %+v", specs)
	}
	s := specs[0]
	if s.ID != "mail" || s.Name != "Mailbox" || s.Interval != 5*time.Minute || strings.Join(s.RouteTags, ",") != "ops" {
		t.Fatalf("spec = %+v", s)
	}
	if _, ok := s.Collector.(*imapcoll.Collector); !ok {
		t.Fatalf("collector = %T", s.Collector)
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	h := specs[1]
	if h.ID != "home" || h.Name != "Home Assistant" || h.Interval != 2*time.Minute || strings.Join(h.RouteTags, ",") != "home" {
		t.Fatalf("spec = %+v", h)
	}
	if _, ok := h.Collector.(*hacoll.Collector); !ok {
		t.Fatalf("collector = %T", h.Collector)
	}
	if err := h.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := collectorIDs(cfg); strings.Join(got, ",") != "mail,home" {
		t.Fatalf("ids = %v", got)
	}
	if specs := collectorSpecs(&config.Config{}, slog.New(slog.DiscardHandler)); len(specs) != 0 {
		t.Fatalf("no collectors: %+v", specs)
	}
}

func writeTemp(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// testCAPEM is a PEM certificate (the fake SMTP server's) for a ca_file.
func testCAPEM(t *testing.T) []byte {
	t.Helper()
	return mailtest.NewServer(t, mailtest.Options{}).CertPEM()
}

func TestExampleSinkIDs(t *testing.T) {
	cfg := loadExample(t)
	if got := strings.Join(sinkIDs(cfg), ","); got != "webhook:nas-hook,email:ops-mail,telegram:family,ntfy:phones,home_assistant:ha" {
		t.Fatalf("sink ids = %s", got)
	}
}

// writeConfig writes a minimal relay config with sinks and returns its path.
func writeConfig(t *testing.T, sinks []any) string {
	t.Helper()
	m := map[string]any{
		"db_path": filepath.Join(t.TempDir(), "relay.db"), "project_id": "home",
		"admin_token": "admin-token-0123456789", "sinks": sinks,
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return writeTemp(t, "relay.json", string(b))
}

func TestRunTestSink(t *testing.T) {
	status := http.StatusNoContent
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	defer srv.Close()
	path := writeConfig(t, []any{map[string]any{
		"id": "lan", "type": "webhook",
		"webhook": map[string]any{"url": srv.URL, "secret_file": writeTemp(t, "s", "whsec_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\n")},
	}})
	run := func(id string) (int, string, string) {
		var out, errOut strings.Builder
		code := runTestSink(path, id, &out, &errOut)
		return code, out.String(), errOut.String()
	}
	if code, out, _ := run("webhook:lan"); code != 0 || out != "ok\n" {
		t.Fatalf("ok: %d %q", code, out)
	}
	status = http.StatusInternalServerError
	if code, out, errOut := run("webhook:lan"); code != 1 || out != "server_error\n" || !strings.Contains(errOut, "webhook:lan:") {
		t.Fatalf("failure: %d %q %q", code, out, errOut)
	}
	if code, out, errOut := run("webhook:other"); code != 2 || out != "" || !strings.Contains(errOut, "configured: webhook:lan") {
		t.Fatalf("unknown sink: %d %q %q", code, out, errOut)
	}
	var out, errOut strings.Builder
	if code := runTestSink(filepath.Join(t.TempDir(), "missing.json"), "webhook:lan", &out, &errOut); code != 2 || errOut.Len() == 0 {
		t.Fatalf("missing config: %d %q", code, errOut.String())
	}
	// A sink that cannot be built from its config is a config error, not a
	// failed send (review 1 P3-3, PR #165).
	out.Reset()
	errOut.Reset()
	buildErr := fmt.Errorf("%w: sink webhook:lan: bad url", engine.ErrSinkConfig)
	if code := testSinkExit("webhook:lan", buildErr, &out, &errOut); code != 2 || out.Len() != 0 || !strings.Contains(errOut.String(), "bad url") {
		t.Fatalf("build error: %d %q %q", code, out.String(), errOut.String())
	}
}

func TestPrintWebhookSecret(t *testing.T) {
	var out, errOut strings.Builder
	if code := printWebhookSecret(&out, &errOut); code != 0 {
		t.Fatalf("code %d: %s", code, errOut.String())
	}
	if err := webhook.ValidateSecret(strings.TrimSuffix(out.String(), "\n")); err != nil {
		t.Fatalf("printed secret %q: %v", out.String(), err)
	}
}

// ZEROAGGRO_UNSAFE_PUSHOVER_BASE_URL is the test-only way to point
// Pushover sinks at a fake: unset is the real API, set warns, and a value
// that is not a plain base URL is refused.
func TestPushoverBaseURLFromEnv(t *testing.T) {
	cases := []struct {
		val, want, err string
	}{
		{"", "", ""},
		{"http://127.0.0.1:9/", "http://127.0.0.1:9", ""},
		{"http://127.8.9.10:9", "http://127.8.9.10:9", ""},
		{"http://localhost:8080/po", "http://localhost:8080/po", ""},
		{"https://LocalHost/po", "https://LocalHost/po", ""},
		{"http://[::1]:9", "http://[::1]:9", ""},
		{"ftp://x", "", pushoverBaseURLEnv + " must use https"},
		{"https://localhost/?q=1", "", pushoverBaseURLEnv + " must not contain a query"},
		// Only a loopback literal or localhost: never another machine, and
		// never a name that merely looks local.
		{"https://fake.test/po", "", loopbackOnly},
		{"http://10.0.0.5:8080", "", loopbackOnly},
		{"http://[::ffff:10.0.0.5]:80", "", loopbackOnly},
		{"http://0.0.0.0:80", "", loopbackOnly},
		{"http://localhost.attacker.example", "", loopbackOnly},
		{"http://127.0.0.1.nip.io", "", loopbackOnly},
		{"http://[fe80::1%25eth0]:80", "", loopbackOnly},
	}
	for _, c := range cases {
		got, err := pushoverBaseURL(func(k string) string {
			if k != pushoverBaseURLEnv {
				t.Fatalf("read %s", k)
			}
			return c.val
		})
		if got != c.want || (err == nil) != (c.err == "") || (err != nil && !strings.Contains(err.Error(), c.err)) {
			t.Errorf("%q: %q, %v; want %q, %q", c.val, got, err, c.want, c.err)
		}
	}
}

// -test-sink works for a new push kind, and honours the Pushover base URL
// override with a warning on stderr.
func TestRunTestSinkPushover(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		_, _ = w.Write([]byte(`{"status":1,"request":"5042853c-402d-4a18-abcb-168734a801de"}`))
	}))
	defer srv.Close()
	path := writeConfig(t, []any{map[string]any{
		"id": "po", "type": "pushover",
		"pushover": map[string]any{
			"user_key_file":  writeTemp(t, "u", "uQiRzpo4DXghDmr9QzzfQu27cmVRsG\n"),
			"api_token_file": writeTemp(t, "a", "azGDORePK8gMaC0QOYAMyEEuzJnyUi\n"),
		},
	}})
	t.Setenv(pushoverBaseURLEnv, srv.URL)
	var out, errOut strings.Builder
	if code := runTestSink(path, "pushover:po", &out, &errOut); code != 0 || out.String() != "ok\n" {
		t.Fatalf("code %d out %q err %q", code, out.String(), errOut.String())
	}
	if len(paths) != 1 || paths[0] != "/1/messages.json" {
		t.Fatalf("fake got %v", paths)
	}
	if !strings.Contains(errOut.String(), "WARN") || !strings.Contains(errOut.String(), pushoverBaseURLEnv) {
		t.Fatalf("no warning: %q", errOut.String())
	}
	for _, bad := range []string{"ftp://x", "https://pushover.attacker.example"} {
		t.Setenv(pushoverBaseURLEnv, bad)
		out.Reset()
		errOut.Reset()
		if code := runTestSink(path, "pushover:po", &out, &errOut); code != 2 || !strings.Contains(errOut.String(), pushoverBaseURLEnv) {
			t.Fatalf("bad override %q: %d %q", bad, code, errOut.String())
		}
		if len(paths) != 1 {
			t.Fatalf("a refused override sent a request: %v", paths)
		}
	}
}

// The relay refuses to start with a non-loopback Pushover override, before
// it opens the database.
func TestRunRefusesRemotePushoverOverride(t *testing.T) {
	path := writeConfig(t, nil)
	t.Setenv(pushoverBaseURLEnv, "https://pushover.attacker.example")
	err := run(path, slog.New(slog.DiscardHandler))
	if err == nil || !strings.Contains(err.Error(), loopbackOnly) {
		t.Fatalf("run: %v", err)
	}
}

// A failed Pushover -test-sink prints the error kind and the error, but
// neither the user key nor the API token.
func TestRunTestSinkPushoverFailureHidesSecrets(t *testing.T) {
	const user, token = "uQiRzpo4DXghDmr9QzzfQu27cmVRsG", "azGDORePK8gMaC0QOYAMyEEuzJnyUi"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"user":"invalid","errors":["user identifier is not a valid user, group, or subscribed user key"],"status":0,"request":"5042853c-402d-4a18-abcb-168734a801de"}`))
	}))
	defer srv.Close()
	path := writeConfig(t, []any{map[string]any{
		"id": "po", "type": "pushover",
		"pushover": map[string]any{"user_key_file": writeTemp(t, "u", user+"\n"), "api_token_file": writeTemp(t, "a", token)},
	}})
	t.Setenv(pushoverBaseURLEnv, srv.URL)
	var out, errOut strings.Builder
	if code := runTestSink(path, "pushover:po", &out, &errOut); code != 1 || out.String() == "ok\n" {
		t.Fatalf("code %d out %q err %q", code, out.String(), errOut.String())
	}
	for _, s := range []string{user, token} {
		if strings.Contains(out.String()+errOut.String(), s) {
			t.Fatalf("output leaks a secret: out %q err %q", out.String(), errOut.String())
		}
	}
}

// -test-sink home_assistant:<id> creates the test notification through
// the fake Home Assistant and prints "ok"; a refused token prints
// auth_failed without the token.
func TestRunTestSinkHomeAssistant(t *testing.T) {
	f := haclienttest.New(t, false)
	path := writeConfig(t, []any{map[string]any{
		"id": "ha", "type": "home_assistant",
		"home_assistant": map[string]any{
			"url": f.URL(), "allow_insecure_http": true, "token_file": writeTemp(t, "ha", haclienttest.Token+"\n"),
			"notify_service": "notify.phone",
		},
	}})
	var out, errOut strings.Builder
	if code := runTestSink(path, "home_assistant:ha", &out, &errOut); code != 0 || out.String() != "ok\n" {
		t.Fatalf("code %d out %q err %q", code, out.String(), errOut.String())
	}
	if calls := f.ServiceCalls(); len(calls) != 2 || calls[0].Service != "create" || calls[1].Domain+"."+calls[1].Service != "notify.phone" {
		t.Fatalf("calls %+v", calls)
	}
	f.Update(func(b *haclienttest.Behavior) { b.Token = "another-token"; b.EchoToken = true })
	out.Reset()
	errOut.Reset()
	if code := runTestSink(path, "home_assistant:ha", &out, &errOut); code != 1 || out.String() != "auth_failed\n" {
		t.Fatalf("code %d out %q err %q", code, out.String(), errOut.String())
	}
	if strings.Contains(errOut.String(), haclienttest.Token) {
		t.Fatalf("output leaks the token: %q", errOut.String())
	}
}

// loopbackOnly is the start of the error of a non-loopback Pushover
// override.
const loopbackOnly = pushoverBaseURLEnv + " must point at a loopback host"
