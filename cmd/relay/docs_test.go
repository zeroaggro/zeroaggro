package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/zeroaggro/zeroaggro/internal/boundary/monorepotest"
	"github.com/zeroaggro/zeroaggro/internal/relay/config"
)

// relayOperationsDoc is the operator guide whose "sinks" examples
// TestDocSinkExamplesParse checks. Only this test reads it; the relay
// never reads the docs.
const relayOperationsDoc = "docs/relay-operations.md"

// docSecretValues are valid values for every secret reference the doc
// examples use, by field name without _file / _env. A new secret field
// must be added here, so a new kind's example is checked too.
var docSecretValues = map[string]string{
	"secret":    "whsec_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
	"password":  "example-smtp-password",
	"bot_token": "123456:example-token",
	"token":     "tk_exampleNtfyToken0123",
	"app_token": "AexampleGotifyToken.1",
	"user_key":  "uQiRzpo4DXghDmr9QzzfQu27cmVRsG",
	"api_token": "azGDORePK8gMaC0QOYAMyEEuzJnyUi",
}

// docJSONBlock matches a fenced json block of a markdown file.
var docJSONBlock = regexp.MustCompile("(?ms)^```json\n(.*?)\n```")

// Every "sinks": [...] example of docs/relay-operations.md parses with the
// real config parser, its file and environment references pointed at
// valid temporary values, so the documented keys cannot drift from the
// code.
func TestDocSinkExamplesParse(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(monorepotest.Root(t), filepath.FromSlash(relayOperationsDoc)))
	if err != nil {
		t.Fatal(err)
	}
	doc := strings.ReplaceAll(string(data), "\r\n", "\n")
	var blocks []string
	for _, m := range docJSONBlock.FindAllStringSubmatch(doc, -1) {
		if strings.HasPrefix(m[1], `"sinks": [`) {
			blocks = append(blocks, m[1])
		}
	}
	// The webhook/email/telegram example, the push example and the Home
	// Assistant example.
	if len(blocks) < 3 {
		t.Fatalf("found %d \"sinks\" examples in %s, want at least 3", len(blocks), relayOperationsDoc)
	}
	kinds := map[string]bool{}
	for i, b := range blocks {
		var m map[string]any
		if err := json.Unmarshal([]byte("{"+b+"}"), &m); err != nil {
			t.Fatalf("example %d is not JSON: %v\n%s", i, err, b)
		}
		sinks, _ := m["sinks"].([]any)
		for _, s := range sinks {
			sm := s.(map[string]any)
			kinds[sm["type"].(string)] = true
			pointRefsAtTemp(t, sm)
		}
		// An example may list the collectors its sinks refer to.
		collectors, _ := m["collectors"].([]any)
		for _, c := range collectors {
			pointRefsAtTemp(t, c.(map[string]any))
		}
		m["db_path"] = filepath.Join(t.TempDir(), "relay.db")
		m["project_id"] = "home"
		m["admin_token"] = "admin-token-0123456789"
		out, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := config.Parse(strings.NewReader(string(out)))
		if err != nil {
			t.Fatalf("example %d: %v\n%s", i, err, b)
		}
		if len(cfg.Sinks) != len(sinks) {
			t.Fatalf("example %d: %d sinks parsed, want %d", i, len(cfg.Sinks), len(sinks))
		}
	}
	for _, k := range []string{"webhook", "email", "telegram", "ntfy", "gotify", "pushover", "home_assistant"} {
		if !kinds[k] {
			t.Errorf("no %s sink in the examples", k)
		}
	}
}

// pointRefsAtTemp replaces every *_file of the JSON object m (and its
// nested objects) with a temporary file holding a valid value, and sets
// every *_env variable to one.
func pointRefsAtTemp(t *testing.T, m map[string]any) {
	t.Helper()
	for k, v := range m {
		if inner, ok := v.(map[string]any); ok {
			pointRefsAtTemp(t, inner)
			continue
		}
		switch {
		case k == "ca_file":
			m[k] = writeTemp(t, "ca.pem", string(testCAPEM(t)))
		case strings.HasSuffix(k, "_file"):
			m[k] = writeTemp(t, k, docSecret(t, strings.TrimSuffix(k, "_file"))+"\n")
		case strings.HasSuffix(k, "_env"):
			t.Setenv(v.(string), docSecret(t, strings.TrimSuffix(k, "_env")))
		}
	}
}

func docSecret(t *testing.T, field string) string {
	t.Helper()
	v, ok := docSecretValues[field]
	if !ok {
		t.Fatalf("no test value for the secret %q of a doc example; add one to docSecretValues", field)
	}
	return v
}
