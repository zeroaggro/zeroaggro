package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/release"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

const sha = "0123456789abcdef0123456789abcdef01234567"

func TestParseSignArgs(t *testing.T) {
	good := map[string]release.Request{
		"--channel edge --commit " + sha:      {Channel: update.ChannelEdge, Commit: sha},
		"--commit " + sha + " --channel edge": {Channel: update.ChannelEdge, Commit: sha},
		"--channel stable --tag v1.2.3":       {Channel: update.ChannelStable, Tag: "v1.2.3"},
	}
	for argv, want := range good {
		got, err := parseSignArgs(strings.Fields(argv))
		if err != nil || got != want {
			t.Errorf("%q: %+v, %v", argv, got, err)
		}
	}
	bad := [][]string{
		{},
		{"--channel", "edge"},
		{"--channel", "edge", "--commit", sha, "--config", "/tmp/evil.json"},
		{"--config", "/tmp/evil.json", "--channel", "edge", "--commit", sha},
		{"--channel", "edge", "--commit=" + sha},
		{"-channel", "edge", "-commit", sha},
		{"--channel", "edge", "--commit", sha, "extra"},
		{"--channel", "edge", "--commit", sha, "--commit", sha},
		{"--channel", "edge", "--commit", strings.ToUpper(sha)},
		{"--channel", "edge", "--commit", sha[:12]},
		{"--channel", "edge", "--commit", sha, "--tag", "v1.0.0"},
		{"--channel", "stable", "--tag", "v1.0.0-rc.1"},
		{"--channel", "stable", "--tag", "v1.0"},
		{"--channel", "stable", "--tag", "v1.0.0", "--commit", sha},
		{"--channel", "stable", "--commit", sha},
		{"--channel", "beta", "--commit", sha},
		{"--channel", "edge", "--commit"},
		{"--state-dir", "/tmp", "--channel", "edge", "--commit", sha},
	}
	for _, argv := range bad {
		if got, err := parseSignArgs(argv); err == nil {
			t.Errorf("%q accepted as %+v", argv, got)
		}
	}
}

func TestParseRefreshArgs(t *testing.T) {
	if ch, err := parseRefreshArgs([]string{"--channel", "stable"}); err != nil || ch != update.ChannelStable {
		t.Fatalf("%v %v", ch, err)
	}
	for _, argv := range [][]string{{}, {"--channel", "nightly"}, {"--channel", "edge", "--config", "x"}, {"--channel", "edge", "--channel", "stable"}, {"--commit", sha}} {
		if _, err := parseRefreshArgs(argv); err == nil {
			t.Errorf("%q accepted", argv)
		}
	}
}

// noSigner fails the test if sign/refresh gets as far as building a signer.
func noSigner(t *testing.T) newSigner {
	return func() (*release.Signer, error) {
		t.Fatal("signer built despite bad argv")
		return nil, errors.New("unreachable")
	}
}

func TestRunUsageErrors(t *testing.T) {
	for _, argv := range [][]string{
		{},
		{"sign", "--channel", "edge", "--commit", sha, "--config", "/tmp/x.json"},
		{"refresh", "--channel", "edge", "--keys-dir", "/tmp"},
		{"bogus"},
		{"build-ui"},
		{"build-ui", "--user", "nobody", "--node-dir", "node", "--node-version", "v22.24.0"},
		{"build-ui", "--user", "nobody", "--node-dir", "/opt/node", "--node-version", "22"},
		{"build-ui", "--user", "nobody", "--node-dir", "/opt/node", "--node-version", "v22.24.0", "--work-dir", "/tmp"},
		{"keygen"},
		{"verify", "-in", "x"},
	} {
		var out, errb bytes.Buffer
		if code := run(context.Background(), argv, &out, &errb, noSigner(t)); code != exitUsage {
			t.Errorf("%q: exit %d, want %d (stderr %s)", argv, code, exitUsage, errb.String())
		}
		if out.Len() != 0 {
			t.Errorf("%q wrote to stdout: %q", argv, out.String())
		}
	}
}

func TestRunExitCodes(t *testing.T) {
	cases := []struct {
		err  error
		want int
	}{
		{errors.New("boom"), exitFailed},
	}
	for _, tc := range cases {
		var out, errb bytes.Buffer
		code := run(context.Background(), []string{"sign", "--channel", "edge", "--commit", sha}, &out, &errb,
			func() (*release.Signer, error) { return nil, tc.err })
		if code != tc.want || out.Len() != 0 {
			t.Errorf("exit %d stdout %q, want %d and nothing", code, out.String(), tc.want)
		}
	}
}

func TestRunRefreshNothingToRefresh(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	dir := t.TempDir()
	keys := filepath.Join(dir, "keys")
	os.Mkdir(keys, 0o700)
	if _, err := release.GenerateKeyFile(filepath.Join(keys, "a.key")); err != nil {
		t.Fatal(err)
	}
	cfg, err := release.LoadConfig("config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	cfg.KeysDir, cfg.StateDir, cfg.MirrorDir = keys, dir, filepath.Join(dir, "mirror")
	cfg.FeedBaseURL = srv.URL + "/feed"
	mk := func() (*release.Signer, error) { return release.New(cfg, release.Options{HTTPClient: srv.Client()}) }
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"refresh", "--channel", "edge"}, &out, &errb, mk); code != exitNothingToRef || out.Len() != 0 {
		t.Fatalf("exit %d stdout %q stderr %s", code, out.String(), errb.String())
	}
}

func TestKeygenPubkeyVerify(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "current.key")
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"keygen", "-out", path}, &out, &errb, noSigner(t)); code != exitOK {
		t.Fatalf("keygen exit %d: %s", code, errb.String())
	}
	if strings.Contains(out.String(), "ZEROAGGRO-ED25519-PRIV") {
		t.Fatal("keygen printed the private key")
	}
	keyLine := lineWith(t, out.String(), "public_key: ")
	before, _ := os.ReadFile(path)
	out.Reset()
	if code := run(context.Background(), []string{"keygen", "-out", path}, &out, &errb, noSigner(t)); code != exitFailed {
		t.Fatalf("second keygen exit %d, want %d", code, exitFailed)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Fatal("keygen overwrote the key")
	}

	out.Reset()
	if code := run(context.Background(), []string{"pubkey", "-key", path}, &out, &errb, noSigner(t)); code != exitOK {
		t.Fatalf("pubkey exit %d", code)
	}
	if lineWith(t, out.String(), "public_key: ") != keyLine {
		t.Fatal("pubkey and keygen disagree")
	}

	priv, err := release.ReadKeyFile(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	m := update.Manifest{
		ManifestVersion: 1, Channel: update.ChannelEdge, Serial: 1, IssuedAt: now, ExpiresAt: now.Add(time.Hour),
		Version: "v0.1.0-edge.3." + "g" + sha[:7], Commit: sha, Protocol: update.ProtocolCompat{Version: 1, MinSupported: 1},
		Artifacts: []update.Artifact{{Component: "agent", OS: "linux", Arch: "amd64", URL: "https://example.invalid/a", SHA256: strings.Repeat("a", 64), Size: 1}},
	}
	env, err := update.Sign(m, priv)
	if err != nil {
		t.Fatal(err)
	}
	envPath := filepath.Join(dir, "edge.json")
	if err := os.WriteFile(envPath, env, 0o600); err != nil {
		t.Fatal(err)
	}
	pub := base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey))
	out.Reset()
	if code := run(context.Background(), []string{"verify", "-in", envPath, "-channel", "edge", "-pubkey", pub}, &out, &errb, noSigner(t)); code != exitOK {
		t.Fatalf("verify exit %d: %s", code, errb.String())
	}
	if !strings.HasPrefix(out.String(), "ok: edge v0.1.0-edge.3.g") {
		t.Fatalf("verify output %q", out.String())
	}
	if code := run(context.Background(), []string{"verify", "-in", envPath, "-channel", "stable", "-pubkey", pub}, &out, &errb, noSigner(t)); code != exitFailed {
		t.Fatalf("verify as stable exit %d", code)
	}
}

func lineWith(t *testing.T, s, prefix string) string {
	t.Helper()
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(l, prefix) {
			return l
		}
	}
	t.Fatalf("no %q line in %q", prefix, s)
	return ""
}

func TestExampleConfigLoads(t *testing.T) {
	cfg, err := release.LoadConfig("config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := release.New(cfg, release.Options{}); err != nil {
		t.Fatal(err)
	}
	// Unknown fields are refused.
	raw, _ := os.ReadFile("config.example.json")
	bad := filepath.Join(t.TempDir(), "c.json")
	os.WriteFile(bad, bytes.Replace(raw, []byte(`"repo":`), []byte(`"extra": 1, "repo":`), 1), 0o600)
	if _, err := release.LoadConfig(bad); err == nil {
		t.Fatal("unknown field accepted")
	}
}

// TestBuildUIOnlyAsItsUser: build-ui wipes the home of whoever runs it.
func TestBuildUIOnlyAsItsUser(t *testing.T) {
	var out, errb bytes.Buffer
	argv := []string{"build-ui", "--user", "no-such-user", "--node-dir", "/opt/node", "--node-version", "v22.24.0"}
	if code := run(context.Background(), argv, &out, &errb, noSigner(t)); code != exitFailed || !strings.Contains(errb.String(), "not as --user") {
		t.Fatalf("exit %d, stderr %s", code, errb.String())
	}
}
