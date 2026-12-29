package update_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/update"
	"github.com/zeroaggro/zeroaggro/pkg/update/updatetest"
)

// t0 is the fixed "now" of the tests.
var t0 = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

// testKey is a signing key and its trusted public form.
type testKey struct {
	priv ed25519.PrivateKey
	pub  update.PublicKey
}

func newKey(t *testing.T) testKey {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return testKey{priv: priv, pub: update.PublicKey{ID: update.KeyID(pub), Key: pub}}
}

// validManifest is a stable manifest with one artifact and one image,
// issued at t0.
func validManifest() update.Manifest {
	m := updatetest.Manifest(update.ChannelStable, "v1.2.3", 100, t0)
	m.Artifacts = []update.Artifact{{
		Component: update.ComponentAgent, OS: "linux", Arch: "amd64",
		URL:    "https://example.test/zeroaggro-agent",
		SHA256: strings.Repeat("ab", 32),
		Size:   1024,
	}}
	m.Images = []update.Image{{
		Component: update.ComponentRelay, Repository: "git.example.test/zeroaggro/relay",
		Tag: "v1.2.3", Digest: "sha256:" + strings.Repeat("cd", 32), Platforms: []string{"linux/amd64", "linux/arm64"},
	}}
	return m
}

// wireEnvelope mirrors the envelope JSON so tests can build broken ones.
type wireEnvelope struct {
	SchemaVersion int       `json:"schema_version"`
	Payload       string    `json:"payload"`
	Signatures    []wireSig `json:"signatures"`
}

type wireSig struct {
	KeyID string `json:"key_id"`
	Sig   string `json:"sig"`
}

// signPayload signs arbitrary payload bytes the way the signer does, so
// tests can sign manifests that Sign would refuse.
func signPayload(payload []byte, keys ...testKey) wireEnvelope {
	env := wireEnvelope{SchemaVersion: 1, Payload: base64.StdEncoding.EncodeToString(payload)}
	for _, k := range keys {
		msg := append([]byte("zeroaggro/release-manifest/v1\x00"), payload...)
		env.Signatures = append(env.Signatures, wireSig{
			KeyID: k.pub.ID,
			Sig:   base64.StdEncoding.EncodeToString(ed25519.Sign(k.priv, msg)),
		})
	}
	return env
}

func marshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func sign(t *testing.T, m update.Manifest, keys ...testKey) []byte {
	t.Helper()
	privs := make([]ed25519.PrivateKey, len(keys))
	for i, k := range keys {
		privs[i] = k.priv
	}
	env, err := update.Sign(m, privs...)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func trust(keys ...testKey) []update.PublicKey {
	out := make([]update.PublicKey, len(keys))
	for i, k := range keys {
		out[i] = k.pub
	}
	return out
}

// checkErr reports a mismatch between err and want (nil want: no error).
func checkErr(t *testing.T, err, want error) {
	t.Helper()
	switch {
	case want == nil && err != nil:
		t.Fatalf("unexpected error: %v", err)
	case want != nil && !errors.Is(err, want):
		t.Fatalf("error = %v, want %v", err, want)
	}
}
