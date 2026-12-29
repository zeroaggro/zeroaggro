package update_test

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/update"
	"github.com/zeroaggro/zeroaggro/pkg/update/updatetest"
)

func TestSignVerifyRoundTrip(t *testing.T) {
	k := newKey(t)
	m := validManifest()
	m.MinUpdateFrom = "v1.0.0"
	m.SecurityForced = true
	m.ReleaseNotesURL = "https://example.test/notes"
	got, st, err := update.Verify(sign(t, m, k), update.ChannelStable, trust(k), update.State{}, t0)
	checkErr(t, err, nil)
	if !reflect.DeepEqual(got, m) {
		t.Fatalf("manifest round trip:\n got %+v\nwant %+v", got, m)
	}
	if st.LastSerial != m.Serial || st.LastVersion != m.Version || !st.LastIssuedAt.Equal(m.IssuedAt) || len(st.LastPayloadSHA256) != 64 {
		t.Fatalf("state = %+v", st)
	}
	if a, ok := got.Artifact(update.ComponentAgent, "linux", "amd64"); !ok || a != m.Artifacts[0] {
		t.Fatalf("Artifact lookup = %+v, %v", a, ok)
	}
	if _, ok := got.Artifact(update.ComponentAgent, "linux", "arm64"); ok {
		t.Fatal("Artifact found a platform that is not in the manifest")
	}
	if _, ok := got.Image(update.ComponentRelay); !ok {
		t.Fatal("Image(relay) not found")
	}
	if _, ok := got.Image(update.ComponentCloud); ok {
		t.Fatal("Image(cloud) found but not in the manifest")
	}
}

func TestSignRejects(t *testing.T) {
	k := newKey(t)
	bad := validManifest()
	bad.Serial = 0
	if _, err := update.Sign(bad, k.priv); !errors.Is(err, update.ErrInvalidManifest) {
		t.Errorf("invalid manifest: err = %v", err)
	}
	if _, err := update.Sign(validManifest()); err == nil {
		t.Error("no keys: want error")
	}
	keys := []ed25519.PrivateKey{newKey(t).priv, newKey(t).priv, newKey(t).priv, newKey(t).priv, newKey(t).priv}
	if _, err := update.Sign(validManifest(), keys...); err == nil {
		t.Error("5 keys: want error")
	}
	if _, err := update.Sign(validManifest(), k.priv, k.priv); err == nil {
		t.Error("duplicate key: want error")
	}
	if _, err := update.Sign(validManifest(), ed25519.PrivateKey(make([]byte, 10))); err == nil {
		t.Error("short key: want error")
	}
}

func TestVerifySignatures(t *testing.T) {
	cur, next, other := newKey(t), newKey(t), newKey(t)
	m := validManifest()
	payload := marshal(t, m)

	flip := func(s string, bit int) string {
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		b[bit/8] ^= 1 << (bit % 8)
		return base64.StdEncoding.EncodeToString(b)
	}
	tests := []struct {
		name  string
		env   func() []byte
		trust []update.PublicKey
		want  error
	}{
		{"valid single", func() []byte { return sign(t, m, cur) }, trust(cur), nil},
		{"valid dual, current trusted", func() []byte { return sign(t, m, cur, next) }, trust(cur), nil},
		{"valid dual, both trusted", func() []byte { return sign(t, m, cur, next) }, trust(cur, next), nil},
		{"only next key trusted", func() []byte { return sign(t, m, cur, next) }, trust(next), nil},
		{"unknown key id ignored next to a valid one", func() []byte { return sign(t, m, other, cur) }, trust(cur), nil},
		{"payload bit flip", func() []byte {
			env := signPayload(payload, cur)
			env.Payload = flip(env.Payload, 100)
			return marshal(t, env)
		}, trust(cur), update.ErrInvalidSignature},
		{"signature bit flip", func() []byte {
			env := signPayload(payload, cur)
			env.Signatures[0].Sig = flip(env.Signatures[0].Sig, 5)
			return marshal(t, env)
		}, trust(cur), update.ErrInvalidSignature},
		{"wrong key claiming a trusted key id", func() []byte {
			env := signPayload(payload, other)
			env.Signatures[0].KeyID = cur.pub.ID
			return marshal(t, env)
		}, trust(cur), update.ErrInvalidSignature},
		{"unknown key id only", func() []byte { return sign(t, m, other) }, trust(cur), update.ErrInvalidSignature},
		{"signature without domain prefix", func() []byte {
			env := signPayload(payload)
			env.Signatures = []wireSig{{KeyID: cur.pub.ID, Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(cur.priv, payload))}}
			return marshal(t, env)
		}, trust(cur), update.ErrInvalidSignature},
		{"no trusted keys (compiled-in list)", func() []byte { return sign(t, m, cur) }, update.TrustedKeys(), update.ErrInvalidSignature},
		{"nil keys", func() []byte { return sign(t, m, cur) }, nil, update.ErrInvalidSignature},
		{"trusted key with a wrong ID is unusable", func() []byte { return sign(t, m, cur) },
			[]update.PublicKey{{ID: other.pub.ID, Key: cur.pub.Key}}, update.ErrInvalidSignature},
		{"unsigned garbage payload fails the signature first", func() []byte {
			env := signPayload([]byte("not json"), cur)
			env.Signatures[0].Sig = flip(env.Signatures[0].Sig, 0)
			return marshal(t, env)
		}, trust(cur), update.ErrInvalidSignature},
		{"signed garbage payload is an invalid manifest", func() []byte {
			return marshal(t, signPayload([]byte("not json"), cur))
		}, trust(cur), update.ErrInvalidManifest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := update.Verify(tt.env(), update.ChannelStable, tt.trust, update.State{}, t0)
			checkErr(t, err, tt.want)
		})
	}
	if len(update.TrustedKeys()) != 0 {
		t.Log("TrustedKeys() is not empty: the fail-closed case above ran against the real keys")
	}
}

func TestVerifyEnvelopeShape(t *testing.T) {
	k := newKey(t)
	good := signPayload(marshal(t, validManifest()), k)
	mutate := func(f func(e *wireEnvelope)) func() []byte {
		return func() []byte {
			e := good
			e.Signatures = append([]wireSig(nil), good.Signatures...)
			f(&e)
			return marshal(t, e)
		}
	}
	raw := func(s string) func() []byte { return func() []byte { return []byte(s) } }
	tests := []struct {
		name string
		env  func() []byte
	}{
		{"not JSON", raw("nope")},
		{"JSON array", raw("[]")},
		{"empty", raw("")},
		{"wrong field type", raw(`{"schema_version":"1","payload":"","signatures":[]}`)},
		{"missing schema_version", mutate(func(e *wireEnvelope) { e.SchemaVersion = 0 })},
		{"unknown schema_version", mutate(func(e *wireEnvelope) { e.SchemaVersion = 2 })},
		{"bad base64 payload", mutate(func(e *wireEnvelope) { e.Payload = "!!" + e.Payload })},
		{"URL base64 payload", mutate(func(e *wireEnvelope) { e.Payload = strings.NewReplacer("+", "-", "/", "_").Replace(e.Payload) + "-_" })},
		{"empty payload", mutate(func(e *wireEnvelope) { e.Payload = "" })},
		{"bad base64 signature", mutate(func(e *wireEnvelope) { e.Signatures[0].Sig = "***" })},
		{"short signature", mutate(func(e *wireEnvelope) { e.Signatures[0].Sig = base64.StdEncoding.EncodeToString(make([]byte, 63)) })},
		{"uppercase key id", mutate(func(e *wireEnvelope) { e.Signatures[0].KeyID = strings.ToUpper(e.Signatures[0].KeyID) })},
		{"short key id", mutate(func(e *wireEnvelope) { e.Signatures[0].KeyID = e.Signatures[0].KeyID[:15] })},
		{"no signatures", mutate(func(e *wireEnvelope) { e.Signatures = nil })},
		{"5 signatures", mutate(func(e *wireEnvelope) {
			for len(e.Signatures) < 5 {
				e.Signatures = append(e.Signatures, e.Signatures[0])
			}
		})},
		{"trailing garbage", func() []byte { return append(marshal(t, good), []byte(` {}`)...) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := update.Verify(tt.env(), update.ChannelStable, trust(k), update.State{}, t0)
			checkErr(t, err, update.ErrInvalidEnvelope)
		})
	}
	t.Run("4 signatures ok", func(t *testing.T) {
		e := good
		e.Signatures = []wireSig{good.Signatures[0], good.Signatures[0], good.Signatures[0], good.Signatures[0]}
		_, _, err := update.Verify(marshal(t, e), update.ChannelStable, trust(k), update.State{}, t0)
		checkErr(t, err, nil)
	})
	t.Run("unknown channel argument", func(t *testing.T) {
		_, _, err := update.Verify(marshal(t, good), "beta", trust(k), update.State{}, t0)
		if err == nil {
			t.Fatal("want error")
		}
	})
}

func TestVerifySizeLimit(t *testing.T) {
	const limit = 256 << 10
	k := newKey(t)
	env := sign(t, validManifest(), k)
	pad := func(n int) []byte {
		return append(append([]byte(nil), env...), bytes.Repeat([]byte(" "), n-len(env))...)
	}

	_, _, err := update.Verify(pad(limit), update.ChannelStable, trust(k), update.State{}, t0)
	checkErr(t, err, nil)
	_, _, err = update.Verify(pad(limit+1), update.ChannelStable, trust(k), update.State{}, t0)
	checkErr(t, err, update.ErrTooLarge)
}

func TestVerifyManifestRules(t *testing.T) {
	k := newKey(t)
	edge := func(m *update.Manifest, version string) {
		m.Channel = update.ChannelEdge
		m.Version = version
		m.Commit = "abcdef0" + strings.Repeat("1", 33)
	}
	tests := []struct {
		name   string
		mutate func(m *update.Manifest)
		ok     bool
	}{
		{"valid", func(m *update.Manifest) {}, true},
		{"manifest_version 0", func(m *update.Manifest) { m.ManifestVersion = 0 }, false},
		{"manifest_version 2", func(m *update.Manifest) { m.ManifestVersion = 2 }, false},
		{"channel unknown", func(m *update.Manifest) { m.Channel = "beta" }, false},
		{"serial 0", func(m *update.Manifest) { m.Serial = 0 }, false},
		{"issued_at missing", func(m *update.Manifest) { m.IssuedAt = time.Time{} }, false},
		{"issued_at not UTC", func(m *update.Manifest) { m.IssuedAt = m.IssuedAt.In(time.FixedZone("x", 3600)) }, false},
		{"expires_at not UTC", func(m *update.Manifest) { m.ExpiresAt = m.ExpiresAt.In(time.FixedZone("x", -3600)) }, false},
		{"ttl 0", func(m *update.Manifest) { m.ExpiresAt = m.IssuedAt }, false},
		{"ttl negative", func(m *update.Manifest) { m.ExpiresAt = m.IssuedAt.Add(-time.Second) }, false},
		{"ttl 45d", func(m *update.Manifest) { m.ExpiresAt = m.IssuedAt.Add(45 * 24 * time.Hour) }, true},
		{"ttl over 45d", func(m *update.Manifest) { m.ExpiresAt = m.IssuedAt.Add(45*24*time.Hour + time.Second) }, false},
		{"version without v", func(m *update.Manifest) { m.Version = "1.2.3" }, false},
		{"version with build", func(m *update.Manifest) { m.Version = "v1.2.3+abc" }, false},
		{"stable with pre-release", func(m *update.Manifest) { m.Version = "v1.2.3-rc.1" }, false},
		{"stable with edge pre-release", func(m *update.Manifest) { edge(m, "v1.2.3-edge.5.gabcdef0"); m.Channel = update.ChannelStable }, false},
		{"edge valid", func(m *update.Manifest) { edge(m, "v1.2.3-edge.5.gabcdef0") }, true},
		{"edge without pre-release", func(m *update.Manifest) { edge(m, "v1.2.3") }, false},
		{"edge missing sha", func(m *update.Manifest) { edge(m, "v1.2.3-edge.5") }, false},
		{"edge height leading zero", func(m *update.Manifest) { edge(m, "v1.2.3-edge.05.gabcdef0") }, false},
		{"edge height not numeric", func(m *update.Manifest) { edge(m, "v1.2.3-edge.x5.gabcdef0") }, false},
		{"edge sha uppercase", func(m *update.Manifest) { edge(m, "v1.2.3-edge.5.gABCDEF0") }, false},
		{"edge sha 6 digits", func(m *update.Manifest) { edge(m, "v1.2.3-edge.5.gabcdef") }, false},
		{"edge sha 8 digits", func(m *update.Manifest) { edge(m, "v1.2.3-edge.5.gabcdef01") }, false},
		{"edge sha without g", func(m *update.Manifest) { edge(m, "v1.2.3-edge.5.habcdef0") }, false},
		{"edge extra identifier", func(m *update.Manifest) { edge(m, "v1.2.3-edge.5.gabcdef0.x") }, false},
		{"edge other prefix", func(m *update.Manifest) { edge(m, "v1.2.3-beta.5.gabcdef0") }, false},
		{"edge sha not the commit", func(m *update.Manifest) { edge(m, "v1.2.3-edge.5.g1234567") }, false},
		{"commit short", func(m *update.Manifest) { m.Commit = m.Commit[:39] }, false},
		{"commit uppercase", func(m *update.Manifest) { m.Commit = strings.ToUpper(m.Commit) }, false},
		{"protocol min 0", func(m *update.Manifest) { m.Protocol = update.ProtocolCompat{Version: 1, MinSupported: 0} }, false},
		{"protocol min above version", func(m *update.Manifest) { m.Protocol = update.ProtocolCompat{Version: 2, MinSupported: 3} }, false},
		{"protocol range ok", func(m *update.Manifest) { m.Protocol = update.ProtocolCompat{Version: 3, MinSupported: 2} }, true},
		{"min_update_from invalid", func(m *update.Manifest) { m.MinUpdateFrom = "1.0.0" }, false},
		{"min_update_from newer than version", func(m *update.Manifest) { m.MinUpdateFrom = "v1.2.4" }, false},
		{"min_update_from equal to version", func(m *update.Manifest) { m.MinUpdateFrom = "v1.2.3" }, true},
		{"release_notes_url http", func(m *update.Manifest) { m.ReleaseNotesURL = "http://example.test/notes" }, false},
		{"release_notes_url relative", func(m *update.Manifest) { m.ReleaseNotesURL = "/notes" }, false},
		{"artifact component cloud", func(m *update.Manifest) { m.Artifacts[0].Component = update.ComponentCloud }, false},
		{"artifact component relay", func(m *update.Manifest) { m.Artifacts[0].Component = update.ComponentRelay }, true},
		{"artifact os empty", func(m *update.Manifest) { m.Artifacts[0].OS = "" }, false},
		{"artifact arch uppercase", func(m *update.Manifest) { m.Artifacts[0].Arch = "AMD64" }, false},
		{"artifact url http", func(m *update.Manifest) { m.Artifacts[0].URL = "http://example.test/a" }, false},
		{"artifact url with user", func(m *update.Manifest) { m.Artifacts[0].URL = "https://u:p@example.test/a" }, false},
		{"artifact sha256 short", func(m *update.Manifest) { m.Artifacts[0].SHA256 = m.Artifacts[0].SHA256[:63] }, false},
		{"artifact sha256 uppercase", func(m *update.Manifest) { m.Artifacts[0].SHA256 = strings.ToUpper(m.Artifacts[0].SHA256) }, false},
		{"artifact size 0", func(m *update.Manifest) { m.Artifacts[0].Size = 0 }, false},
		{"artifact size 256 MiB", func(m *update.Manifest) { m.Artifacts[0].Size = 256 << 20 }, true},
		{"artifact size over 256 MiB", func(m *update.Manifest) { m.Artifacts[0].Size = 256<<20 + 1 }, false},
		{"artifact duplicate tuple", func(m *update.Manifest) { m.Artifacts = append(m.Artifacts, m.Artifacts[0]) }, false},
		{"artifact same component other arch", func(m *update.Manifest) {
			a := m.Artifacts[0]
			a.Arch = "arm64"
			m.Artifacts = append(m.Artifacts, a)
		}, true},
		{"no artifacts or images", func(m *update.Manifest) { m.Artifacts, m.Images = nil, nil }, true},
		{"image component agent", func(m *update.Manifest) { m.Images[0].Component = update.ComponentAgent }, false},
		{"image cloud without repository", func(m *update.Manifest) {
			m.Images[0].Component, m.Images[0].Repository = update.ComponentCloud, ""
		}, true},
		{"image repository with space", func(m *update.Manifest) { m.Images[0].Repository = "a b" }, false},
		{"image tag empty", func(m *update.Manifest) { m.Images[0].Tag = "" }, false},
		{"image digest without prefix", func(m *update.Manifest) { m.Images[0].Digest = strings.Repeat("cd", 32) }, false},
		{"image digest short", func(m *update.Manifest) { m.Images[0].Digest = m.Images[0].Digest[:70] }, false},
		{"image platforms empty", func(m *update.Manifest) { m.Images[0].Platforms = nil }, false},
		{"image platform without slash", func(m *update.Manifest) { m.Images[0].Platforms = []string{"linux"} }, false},
		{"image duplicate component", func(m *update.Manifest) { m.Images = append(m.Images, m.Images[0]) }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := validManifest()
			tt.mutate(&m)
			want := update.ErrInvalidManifest
			if tt.ok {
				want = nil
			}
			_, _, err := update.Verify(marshal(t, signPayload(marshal(t, m), k)), m.Channel, trust(k), update.State{}, t0)
			if m.Channel != update.ChannelStable && m.Channel != update.ChannelEdge {
				_, _, err = update.Verify(marshal(t, signPayload(marshal(t, m), k)), update.ChannelStable, trust(k), update.State{}, t0)
			}
			checkErr(t, err, want)
			_, signErr := update.Sign(m, k.priv)
			checkErr(t, signErr, want)
		})
	}
}

func TestVerifyPayloadDecoding(t *testing.T) {
	k := newKey(t)
	var obj map[string]any
	if err := json.Unmarshal(marshal(t, validManifest()), &obj); err != nil {
		t.Fatal(err)
	}
	obj["future_field"] = map[string]any{"x": 1}
	withUnknown := marshal(t, obj)
	obj["serial"] = "100"
	wrongType := marshal(t, obj)

	tests := []struct {
		name    string
		payload []byte
		want    error
	}{
		{"unknown fields are ignored", withUnknown, nil},
		{"wrong field type", wrongType, update.ErrInvalidManifest},
		{"trailing data after the manifest", append(append([]byte(nil), withUnknown...), []byte(" {}")...), update.ErrInvalidManifest},
		{"JSON null", []byte("null"), update.ErrInvalidManifest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := update.Verify(marshal(t, signPayload(tt.payload, k)), update.ChannelStable, trust(k), update.State{}, t0)
			checkErr(t, err, tt.want)
		})
	}
}

// TestVerifyAgainstState covers channel, clock, replay, downgrade and
// expiry rules, which depend on now and the previous State.
func TestVerifyAgainstState(t *testing.T) {
	k := newKey(t)
	base := validManifest() // serial 100, v1.2.3, issued t0, expires t0+30d
	accepted := func(t *testing.T) update.State {
		_, st, err := update.Verify(sign(t, base, k), update.ChannelStable, trust(k), update.State{}, t0)
		checkErr(t, err, nil)
		return st
	}
	with := func(f func(m *update.Manifest)) update.Manifest {
		m := validManifest()
		f(&m)
		return m
	}
	expires := base.ExpiresAt

	tests := []struct {
		name    string
		m       update.Manifest
		channel update.Channel
		prev    bool // verify against the State of base
		now     time.Time
		want    error
	}{
		{"issued_at exactly now+1h", with(func(m *update.Manifest) {}), update.ChannelStable, false, t0.Add(-time.Hour), nil},
		{"issued_at more than now+1h", with(func(m *update.Manifest) {}), update.ChannelStable, false, t0.Add(-time.Hour - time.Second), update.ErrInvalidManifest},
		{"edge manifest asked as stable", with(func(m *update.Manifest) {
			m.Channel, m.Version, m.Commit = update.ChannelEdge, "v1.2.4-edge.5.gabcdef0", "abcdef0"+strings.Repeat("0", 33)
		}), update.ChannelStable, false, t0, update.ErrChannelMismatch},
		{"stable manifest asked as edge", base, update.ChannelEdge, false, t0, update.ErrChannelMismatch},
		{"same payload re-poll", base, update.ChannelStable, true, t0.Add(time.Hour), nil},
		{"newer serial", with(func(m *update.Manifest) { m.Serial = 101; m.IssuedAt = t0.Add(time.Hour); m.ExpiresAt = expires }), update.ChannelStable, true, t0.Add(time.Hour), nil},
		{"replay: lower serial", with(func(m *update.Manifest) { m.Serial = 99 }), update.ChannelStable, true, t0, update.ErrReplay},
		{"equivocation: same serial, other payload", with(func(m *update.Manifest) { m.ReleaseNotesURL = "https://example.test/x" }), update.ChannelStable, true, t0, update.ErrReplay},
		{"replay: earlier issued_at, higher serial", with(func(m *update.Manifest) { m.Serial = 101; m.IssuedAt = t0.Add(-time.Second) }), update.ChannelStable, true, t0, update.ErrReplay},
		{"downgrade with higher serial", with(func(m *update.Manifest) { m.Serial = 101; m.Version = "v1.2.2" }), update.ChannelStable, true, t0, update.ErrDowngrade},
		{"same version with higher serial (re-sign)", with(func(m *update.Manifest) { m.Serial = 101 }), update.ChannelStable, true, t0, nil},
		{"expired: exactly +10 min ok", base, update.ChannelStable, false, expires.Add(10 * time.Minute), nil},
		{"expired: +11 min rejected", base, update.ChannelStable, false, expires.Add(11 * time.Minute), update.ErrManifestExpired},
		{"expired re-poll rejected", base, update.ChannelStable, true, expires.Add(11 * time.Minute), update.ErrManifestExpired},
		{"clock set back: an older, expired manifest is still a replay", with(func(m *update.Manifest) {
			m.Serial, m.IssuedAt, m.ExpiresAt = 99, t0.Add(-40*24*time.Hour), t0.Add(-20*24*time.Hour)
		}), update.ChannelStable, true, t0.Add(-30 * 24 * time.Hour), update.ErrReplay},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var prev update.State
			if tt.prev {
				prev = accepted(t)
			}
			got, st, err := update.Verify(sign(t, tt.m, k), tt.channel, trust(k), prev, tt.now)
			checkErr(t, err, tt.want)
			if err != nil {
				if st != prev || !reflect.DeepEqual(got, update.Manifest{}) {
					t.Fatalf("on error: state = %+v (want prev %+v), manifest = %+v", st, prev, got)
				}
				return
			}
			if st.LastSerial != tt.m.Serial || st.LastVersion != tt.m.Version || !st.LastIssuedAt.Equal(tt.m.IssuedAt) {
				t.Fatalf("state = %+v", st)
			}
			if tt.prev && tt.m.Serial == base.Serial && st != prev {
				t.Fatalf("re-poll changed state: %+v -> %+v", prev, st)
			}
		})
	}
}

// TestVerifyStateFromJSON checks that a State survives the caller's JSON
// round trip and still recognises the same payload.
func TestVerifyStateFromJSON(t *testing.T) {
	k := newKey(t)
	env := sign(t, validManifest(), k)
	_, st, err := update.Verify(env, update.ChannelStable, trust(k), update.State{}, t0)
	checkErr(t, err, nil)
	var back update.State
	if err := json.Unmarshal(marshal(t, st), &back); err != nil {
		t.Fatal(err)
	}
	_, st2, err := update.Verify(env, update.ChannelStable, trust(k), back, t0)
	checkErr(t, err, nil)
	if !st2.LastIssuedAt.Equal(back.LastIssuedAt) || st2.LastPayloadSHA256 != back.LastPayloadSHA256 {
		t.Fatalf("state changed after JSON round trip: %+v -> %+v", back, st2)
	}
	for name, corrupt := range map[string]func(s *update.State){
		"last_version":        func(s *update.State) { s.LastVersion = "garbage" },
		"last_commit":         func(s *update.State) { s.LastCommit = "XYZ" },
		"last_payload_sha256": func(s *update.State) { s.LastPayloadSHA256 = "short" },
	} {
		t.Run(name, func(t *testing.T) {
			bad := back
			corrupt(&bad)
			_, _, err := update.Verify(env, update.ChannelStable, trust(k), bad, t0)
			checkErr(t, err, update.ErrInvalidState)
		})
	}
}

// TestVerifySameVersionOtherCommit: once a version was accepted, a manifest
// that names the same version with another commit (and so possibly other
// artifacts) is rejected, while a re-sign of the same commit passes.
func TestVerifySameVersionOtherCommit(t *testing.T) {
	k := newKey(t)
	base := validManifest()
	_, prev, err := update.Verify(sign(t, base, k), update.ChannelStable, trust(k), update.State{}, t0)
	checkErr(t, err, nil)
	if prev.LastCommit != base.Commit {
		t.Fatalf("LastCommit = %q, want %q", prev.LastCommit, base.Commit)
	}
	resign := base
	resign.Serial++
	_, _, err = update.Verify(sign(t, resign, k), update.ChannelStable, trust(k), prev, t0)
	checkErr(t, err, nil)
	other := resign
	other.Commit = strings.Repeat("e", 40)
	_, _, err = update.Verify(sign(t, other, k), update.ChannelStable, trust(k), prev, t0)
	checkErr(t, err, update.ErrReplay)
}

// TestVerifyStrictKeys: encoding/json matches keys case-insensitively and
// lets a repeated key win; signed payloads must not rely on either.
func TestVerifyStrictKeys(t *testing.T) {
	k := newKey(t)
	good := string(marshal(t, validManifest()))
	for _, tt := range []struct {
		name    string
		payload string
	}{
		{"case variant of a field after it", strings.Replace(good, `"channel":"stable"`, `"channel":"edge","CHANNEL":"stable"`, 1)},
		{"case variant alone", strings.Replace(good, `"channel":`, `"Channel":`, 1)},
		{"duplicate field", strings.Replace(good, `"channel":"stable"`, `"channel":"edge","channel":"stable"`, 1)},
		{"duplicate field in a nested object", strings.Replace(good, `"os":"linux"`, `"os":"windows","os":"linux"`, 1)},
		{"duplicate unknown field", strings.Replace(good, `"channel":"stable"`, `"channel":"stable","x":1,"x":2`, 1)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.payload == good {
				t.Fatal("replacement did not apply")
			}
			_, _, err := update.Verify(marshal(t, signPayload([]byte(tt.payload), k)), update.ChannelStable, trust(k), update.State{}, t0)
			checkErr(t, err, update.ErrInvalidManifest)
		})
	}
	t.Run("unknown lowercase fields are still ignored", func(t *testing.T) {
		payload := strings.Replace(good, `"channel":"stable"`, `"channel":"stable","future_field":{"a":[1,{"b":2}]}`, 1)
		_, _, err := update.Verify(marshal(t, signPayload([]byte(payload), k)), update.ChannelStable, trust(k), update.State{}, t0)
		checkErr(t, err, nil)
	})
}

// TestRollbackFloorSigned: the per-image rollback_floor is under the
// signature, and an image without it has no floor (the field is omitted
// when empty, so older manifests keep their exact bytes).
func TestRollbackFloorSigned(t *testing.T) {
	k := newKey(t)
	m := validManifest() // stable v1.2.3
	m.Images[0].RollbackFloor = "v1.2.0"
	got, _, err := update.Verify(sign(t, m, k), update.ChannelStable, trust(k), update.State{}, t0)
	checkErr(t, err, nil)
	if im, ok := got.Image(update.ComponentRelay); !ok || im.RollbackFloor != "v1.2.0" {
		t.Fatalf("rollback_floor lost in the round trip: %+v", im)
	}

	safe := validManifest()
	safePayload := marshal(t, safe)
	if bytes.Contains(safePayload, []byte("rollback_floor")) {
		t.Fatalf("rollback_floor written for an image without a floor: %s", safePayload)
	}

	// Splice the floor into, out of or within signed payloads, keeping the
	// original signature: every change must break it.
	floorPayload := marshal(t, m)
	tests := []struct {
		name     string
		payload  []byte
		from, to string
	}{
		{"floor added", safePayload, `"platforms":["linux/amd64","linux/arm64"]}`, `"platforms":["linux/amd64","linux/arm64"],"rollback_floor":"v1.2.0"}`},
		{"floor removed", floorPayload, `,"rollback_floor":"v1.2.0"`, ``},
		{"floor lowered", floorPayload, `"rollback_floor":"v1.2.0"`, `"rollback_floor":"v1.1.0"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !bytes.Contains(tt.payload, []byte(tt.from)) {
				t.Fatalf("payload %s does not contain %s", tt.payload, tt.from)
			}
			env := signPayload(tt.payload, k)
			env.Payload = base64.StdEncoding.EncodeToString(bytes.Replace(tt.payload, []byte(tt.from), []byte(tt.to), 1))
			_, _, err := update.Verify(marshal(t, env), update.ChannelStable, trust(k), update.State{}, t0)
			checkErr(t, err, update.ErrInvalidSignature)
		})
	}
}

// TestRollbackFloorRules: a floor is a version of the manifest's channel
// format and not newer than the release; Sign and Verify both refuse
// anything else.
func TestRollbackFloorRules(t *testing.T) {
	k := newKey(t)
	const edgeVersion = "v1.2.4-edge.500.gabcdef0"
	edge := func(floor string) update.Manifest {
		m := updatetest.Manifest(update.ChannelEdge, edgeVersion, 100, t0)
		m.Images = []update.Image{{
			Component: update.ComponentCloud, Tag: edgeVersion, Digest: "sha256:" + strings.Repeat("cd", 32),
			Platforms: []string{"linux/amd64"}, RollbackFloor: floor,
		}}
		return m
	}
	stable := func(floor string) update.Manifest {
		m := validManifest()
		m.Images[0].RollbackFloor = floor
		return m
	}
	tests := []struct {
		name string
		m    update.Manifest
		want error
	}{
		{"stable floor older", stable("v1.0.0"), nil},
		{"stable floor equal", stable("v1.2.3"), nil},
		{"stable floor newer", stable("v1.2.4"), update.ErrInvalidManifest},
		{"stable floor with a pre-release", stable("v1.2.3-rc.1"), update.ErrInvalidManifest},
		{"edge floor on a stable manifest", stable("v1.2.3-edge.400.g1234567"), update.ErrInvalidManifest},
		{"stable floor not a version", stable("1.2.0"), update.ErrInvalidManifest},
		{"edge floor older", edge("v1.2.4-edge.480.g1234567"), nil},
		{"edge floor equal", edge(edgeVersion), nil},
		{"edge floor newer", edge("v1.2.4-edge.501.g1234567"), update.ErrInvalidManifest},
		{"stable floor on an edge manifest", edge("v1.2.3"), update.ErrInvalidManifest},
		{"edge floor not a version", edge("latest"), update.ErrInvalidManifest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, signErr := update.Sign(tt.m, k.priv)
			checkErr(t, signErr, tt.want)
			// Verify refuses it too, also when signed anyway.
			env := marshal(t, signPayload(marshal(t, tt.m), k))
			_, _, err := update.Verify(env, tt.m.Channel, trust(k), update.State{}, t0)
			checkErr(t, err, tt.want)
		})
	}

	// A wrong type is an invalid manifest, not a silent "no floor".
	wrongType := bytes.Replace(marshal(t, stable("v1.0.0")), []byte(`"rollback_floor":"v1.0.0"`), []byte(`"rollback_floor":true`), 1)
	_, _, err := update.Verify(marshal(t, signPayload(wrongType, k)), update.ChannelStable, trust(k), update.State{}, t0)
	checkErr(t, err, update.ErrInvalidManifest)
}

func TestRollbackSafeTo(t *testing.T) {
	v := func(s string) update.Version {
		t.Helper()
		x, err := update.ParseVersion(s)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	cases := []struct {
		floor, to string
		want      bool
	}{
		{"", "v0.1.0", true},
		{"v1.2.0", "v1.2.0", true},
		{"v1.2.0", "v1.3.0", true},
		{"v1.2.0", "v1.1.9", false},
		{"v1.2.1-edge.500.gabcdef0", "v1.2.1-edge.499.g1234567", false},
		{"v1.2.1-edge.500.gabcdef0", "v1.2.1-edge.501.g1234567", true},
		{"v1.2.1-edge.500.gabcdef0", "v1.2.0", false},
		{"not a version", "v9.9.9", false},
	}
	for _, tc := range cases {
		im := update.Image{RollbackFloor: tc.floor}
		if got := im.RollbackSafeTo(v(tc.to)); got != tc.want {
			t.Errorf("floor %q, to %s: %v, want %v", tc.floor, tc.to, got, tc.want)
		}
	}
}

// TestManifestExpired: Expired is the rule Verify rejects with
// ErrManifestExpired, ExpiresAt plus 10 minutes of skew.
func TestManifestExpired(t *testing.T) {
	m := validManifest()
	for _, tc := range []struct {
		now  time.Time
		want bool
	}{
		{m.IssuedAt, false},
		{m.ExpiresAt, false},
		{m.ExpiresAt.Add(10 * time.Minute), false},
		{m.ExpiresAt.Add(10*time.Minute + time.Nanosecond), true},
	} {
		if got := m.Expired(tc.now); got != tc.want {
			t.Errorf("Expired(%s) = %v, want %v", tc.now, got, tc.want)
		}
		k := newKey(t)
		_, _, err := update.Verify(sign(t, m, k), m.Channel, trust(k), update.State{}, tc.now)
		if got := errors.Is(err, update.ErrManifestExpired); got != tc.want {
			t.Errorf("Verify at %s: err %v, want expired = %v", tc.now, err, tc.want)
		}
	}
}
