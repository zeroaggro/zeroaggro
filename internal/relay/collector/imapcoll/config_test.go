package imapcoll_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector/imapcoll"
)

func validConfig() imapcoll.Config {
	return imapcoll.Config{
		Host:     "imap.example.org",
		Username: "relay",
		Rules:    []imapcoll.RuleConfig{backupFailed, backupOK},
	}
}

func TestCompileDefaults(t *testing.T) {
	s, err := validConfig().Compile(password(testPassword))
	if err != nil {
		t.Fatal(err)
	}
	if s.Addr() != "imap.example.org:993" {
		t.Fatalf("addr = %s", s.Addr())
	}
	if f := s.Folders(); len(f) != 1 || f[0] != "INBOX" {
		t.Fatalf("folders = %v", f)
	}
	c := validConfig()
	c.TLS = imapcoll.TLSStartTLS
	if s, err = c.Compile(password(testPassword)); err != nil || s.Addr() != "imap.example.org:143" {
		t.Fatalf("starttls addr = %v, %v", s, err)
	}
}

func TestCompileErrors(t *testing.T) {
	badCA := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(badCA, []byte("not a cert"), 0o600); err != nil {
		t.Fatal(err)
	}
	rule := func(mod func(*imapcoll.RuleConfig)) func(*imapcoll.Config) {
		return func(c *imapcoll.Config) { r := backupFailed; mod(&r); c.Rules = []imapcoll.RuleConfig{r} }
	}
	cases := []struct {
		name string
		mod  func(*imapcoll.Config)
		pw   string
		want string
	}{
		{"no host", func(c *imapcoll.Config) { c.Host = "" }, testPassword, "host: is required"},
		{"host with path", func(c *imapcoll.Config) { c.Host = "imap.example.org/x" }, testPassword, "host:"},
		{"plaintext", func(c *imapcoll.Config) { c.TLS = "none" }, testPassword, "tls: must be"},
		{"port", func(c *imapcoll.Config) { c.Port = 70000 }, testPassword, "port:"},
		{"bad ca", func(c *imapcoll.Config) { c.CAFile = badCA }, testPassword, "ca_file:"},
		{"missing ca", func(c *imapcoll.Config) { c.CAFile = badCA + ".missing" }, testPassword, "ca_file:"},
		{"no user", func(c *imapcoll.Config) { c.Username = "" }, testPassword, "username: is required"},
		{"no password", func(*imapcoll.Config) {}, "", "password:"},
		{"dup folder", func(c *imapcoll.Config) { c.Folders = []string{"INBOX", "INBOX"} }, testPassword, "folders[1]: duplicate"},
		{"empty folder", func(c *imapcoll.Config) { c.Folders = []string{""} }, testPassword, "folders[0]:"},
		{"lookback", func(c *imapcoll.Config) { c.LookbackHours = intp(721) }, testPassword, "lookback_hours:"},
		{"no rules", func(c *imapcoll.Config) { c.Rules = nil }, testPassword, "rules: at least one"},
		{"bad regex", rule(func(r *imapcoll.RuleConfig) { r.SubjectRegex = "(unclosed" }), testPassword, "rules[0].subject_regex: invalid regular expression"},
		{"no regex", rule(func(r *imapcoll.RuleConfig) { r.FromRegex, r.SubjectRegex = "", "" }), testPassword, "rules[0]: at least one of"},
		{"unknown placeholder", rule(func(r *imapcoll.RuleConfig) { r.Title = "Backup {jobb} failed" }), testPassword, "rules[0].title: unknown placeholder {jobb}"},
		{"unclosed brace", rule(func(r *imapcoll.RuleConfig) { r.StableKey = "backup:{job" }), testPassword, "rules[0].stable_key: unclosed"},
		{"lone brace", rule(func(r *imapcoll.RuleConfig) { r.Detail = "a } b" }), testPassword, "rules[0].detail: lone"},
		{"group clashes builtin", rule(func(r *imapcoll.RuleConfig) { r.SubjectRegex = "(?P<subject>.*)" }), testPassword, "clashes"},
		{"group twice", rule(func(r *imapcoll.RuleConfig) { r.FromRegex = "(?P<job>.*)" }), testPassword, "used twice"},
		{"bad severity", rule(func(r *imapcoll.RuleConfig) { r.Severity = "fatal" }), testPassword, "rules[0].severity:"},
		{"no title", rule(func(r *imapcoll.RuleConfig) { r.Title = " " }), testPassword, "rules[0].title: is required"},
		{"bad action", rule(func(r *imapcoll.RuleConfig) { r.Action = "delete" }), testPassword, "rules[0].action:"},
		{"ttl", rule(func(r *imapcoll.RuleConfig) { r.TTLHours = intp(0) }), testPassword, "rules[0].ttl_hours:"},
		{"route tag", rule(func(r *imapcoll.RuleConfig) { r.RouteTags = []string{"Ops"} }), testPassword, "rules[0].route_tags:"},
		{"no name", rule(func(r *imapcoll.RuleConfig) { r.Name = "" }), testPassword, "rules[0].name:"},
		{"dup name", func(c *imapcoll.Config) { c.Rules = []imapcoll.RuleConfig{backupFailed, backupFailed} }, testPassword, "rules[1].name: duplicate"},
		{"resolve without key", func(c *imapcoll.Config) {
			r := backupOK
			r.StableKey = ""
			c.Rules = []imapcoll.RuleConfig{r}
		}, testPassword, "rules[0].stable_key: is required for a resolve rule"},
		{"resolve with title", func(c *imapcoll.Config) {
			r := backupOK
			r.Title = "x"
			c.Rules = []imapcoll.RuleConfig{r}
		}, testPassword, "rules[0].title: is not allowed on a resolve rule"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := validConfig()
			tc.mod(&c)
			_, err := c.Compile(password(tc.pw))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), testPassword) {
				t.Fatalf("error leaks the password: %v", err)
			}
		})
	}
}
