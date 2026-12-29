package update

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

// signatureDomain prefixes the payload bytes in every manifest signature.
const signatureDomain = "zeroaggro/release-manifest/v1\x00"

const (
	envelopeSchemaVersion = 1
	maxSignatures         = 4
)

// envelope is the feed document: the manifest bytes and their signatures.
type envelope struct {
	SchemaVersion int         `json:"schema_version"`
	Payload       string      `json:"payload"`
	Signatures    []signature `json:"signatures"`
}

type signature struct {
	KeyID string `json:"key_id"`
	Sig   string `json:"sig"`
}

// rawSignature is a decoded envelope signature.
type rawSignature struct {
	keyID string
	sig   []byte
}

// State is what a client remembers about the last manifest it accepted on
// one channel. Callers keep one State per channel, persist it atomically
// after every successful Verify or Client.Check, and pass it back on the
// next one. The zero State means "first check": then only the signature,
// manifest rules and expiry protect against an old manifest.
type State struct {
	LastSerial        uint64    `json:"last_serial"`
	LastVersion       string    `json:"last_version"`
	LastIssuedAt      time.Time `json:"last_issued_at"`
	LastPayloadSHA256 string    `json:"last_payload_sha256"`
	LastCommit        string    `json:"last_commit"`
}

// Sign returns a feed envelope for m signed by each of keys (1 to 4
// distinct Ed25519 private keys). m must satisfy the same field rules that
// Verify enforces (errors match ErrInvalidManifest).
func Sign(m Manifest, keys ...ed25519.PrivateKey) ([]byte, error) {
	if len(keys) < 1 || len(keys) > maxSignatures {
		return nil, fmt.Errorf("update: sign: need 1 to %d keys, got %d", maxSignatures, len(keys))
	}
	if err := m.validate(); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("update: sign: %w", err)
	}
	msg := signedMessage(payload)
	env := envelope{SchemaVersion: envelopeSchemaVersion, Payload: base64.StdEncoding.EncodeToString(payload)}
	seen := map[string]bool{}
	for i, k := range keys {
		if len(k) != ed25519.PrivateKeySize {
			return nil, fmt.Errorf("update: sign: key %d is not an Ed25519 private key", i)
		}
		id := KeyID(k.Public().(ed25519.PublicKey))
		if seen[id] {
			return nil, fmt.Errorf("update: sign: key %d duplicates key %s", i, id)
		}
		seen[id] = true
		env.Signatures = append(env.Signatures, signature{
			KeyID: id,
			Sig:   base64.StdEncoding.EncodeToString(ed25519.Sign(k, msg)),
		})
	}
	return json.Marshal(env)
}

func signedMessage(payload []byte) []byte {
	msg := make([]byte, 0, len(signatureDomain)+len(payload))
	msg = append(msg, signatureDomain...)
	return append(msg, payload...)
}

// Verify checks a feed envelope fetched for channel against the trusted
// keys and the previous State of that channel, in the ADR 0009 order:
//
//  1. size (at most 256 KiB, ErrTooLarge) and envelope shape
//     (ErrInvalidEnvelope);
//  2. signatures over the raw payload bytes, before they are decoded: at
//     least one valid signature by a trusted key; unknown key IDs are
//     ignored (ErrInvalidSignature, also when keys is empty);
//  3. manifest field rules, and issued_at at most 1 h after now
//     (ErrInvalidManifest);
//  4. channel (ErrChannelMismatch);
//  5. replay: lower serial, same serial with another payload, or earlier
//     issued_at than prev (ErrReplay);
//  6. downgrade: older version than prev (ErrDowngrade);
//  7. expiry: now later than expires_at + 10 min (ErrManifestExpired).
//
// A client whose clock is set back can accept its last accepted manifest
// again after it expired (ADR 0009: a freeze only; rules 5 and 6 still stop
// older manifests and versions).
//
// On success it returns the manifest and the State to persist; the same
// payload as last time is a normal re-poll and yields an equal State. On
// error it returns the zero Manifest and prev unchanged.
func Verify(env []byte, channel Channel, keys []PublicKey, prev State, now time.Time) (Manifest, State, error) {
	m, st, err := verify(env, channel, keys, prev, now)
	if err != nil {
		return Manifest{}, prev, err
	}
	return m, st, nil
}

func verify(raw []byte, channel Channel, keys []PublicKey, prev State, now time.Time) (Manifest, State, error) {
	if !channel.Valid() {
		return Manifest{}, State{}, fmt.Errorf("update: unknown channel %q", channel)
	}
	if len(raw) > maxEnvelopeSize {
		return Manifest{}, State{}, fmt.Errorf("%w: envelope is %d bytes, limit %d", ErrTooLarge, len(raw), maxEnvelopeSize)
	}
	payload, sigs, err := decodeEnvelope(raw)
	if err != nil {
		return Manifest{}, State{}, err
	}
	if err := checkSignatures(payload, sigs, keys); err != nil {
		return Manifest{}, State{}, err
	}
	m, err := decodeManifest(payload)
	if err != nil {
		return Manifest{}, State{}, err
	}
	if m.IssuedAt.After(now.Add(maxFutureIssue)) {
		return Manifest{}, State{}, manifestErr("issued_at", "%s is more than %s ahead of the local clock (%s); check this machine's clock",
			m.IssuedAt.Format(time.RFC3339), maxFutureIssue, now.UTC().Format(time.RFC3339))
	}
	if m.Channel != channel {
		return Manifest{}, State{}, fmt.Errorf("%w: got %s, want %s", ErrChannelMismatch, m.Channel, channel)
	}
	if err := prev.validate(); err != nil {
		return Manifest{}, State{}, err
	}
	sum := sha256.Sum256(payload)
	payloadHash := hex.EncodeToString(sum[:])
	switch {
	case m.Serial < prev.LastSerial:
		return Manifest{}, State{}, fmt.Errorf("%w: serial %d < last %d", ErrReplay, m.Serial, prev.LastSerial)
	case m.Serial == prev.LastSerial && payloadHash != prev.LastPayloadSHA256:
		return Manifest{}, State{}, fmt.Errorf("%w: serial %d reused with a different payload", ErrReplay, m.Serial)
	case m.IssuedAt.Before(prev.LastIssuedAt):
		return Manifest{}, State{}, fmt.Errorf("%w: issued_at %s < last %s", ErrReplay,
			m.IssuedAt.Format(time.RFC3339), prev.LastIssuedAt.UTC().Format(time.RFC3339))
	}
	v, _ := ParseVersion(m.Version) // validated by decodeManifest
	if prev.LastVersion != "" {
		last, _ := ParseVersion(prev.LastVersion) // checked by prev.validate
		switch c := v.Compare(last); {
		case c < 0:
			return Manifest{}, State{}, fmt.Errorf("%w: %s < last %s", ErrDowngrade, m.Version, prev.LastVersion)
		case c == 0 && prev.LastCommit != "" && m.Commit != prev.LastCommit:
			return Manifest{}, State{}, fmt.Errorf("%w: version %s re-signed with commit %s (was %s)", ErrReplay, m.Version, m.Commit, prev.LastCommit)
		}
	}
	if m.Expired(now) {
		return Manifest{}, State{}, fmt.Errorf("%w: expired at %s", ErrManifestExpired, m.ExpiresAt.Format(time.RFC3339))
	}
	return m, State{
		LastSerial:        m.Serial,
		LastVersion:       m.Version,
		LastIssuedAt:      m.IssuedAt,
		LastPayloadSHA256: payloadHash,
		LastCommit:        m.Commit,
	}, nil
}

// validate checks the fields of a saved State (ErrInvalidState), so a
// corrupt state is reported as such instead of as a replay.
func (s State) validate() error {
	if s.LastVersion != "" {
		if _, err := ParseVersion(s.LastVersion); err != nil {
			return fmt.Errorf("%w: last_version: %v", ErrInvalidState, err)
		}
	}
	if s.LastCommit != "" && (len(s.LastCommit) != 40 || !isLowerHex(s.LastCommit)) {
		return fmt.Errorf("%w: last_commit %q is not 40 lowercase hex", ErrInvalidState, s.LastCommit)
	}
	if s.LastPayloadSHA256 != "" && (len(s.LastPayloadSHA256) != 64 || !isLowerHex(s.LastPayloadSHA256)) {
		return fmt.Errorf("%w: last_payload_sha256 is not 64 lowercase hex", ErrInvalidState)
	}
	return nil
}

// decodeEnvelope parses the envelope and returns the decoded payload and
// signatures. Errors match ErrInvalidEnvelope.
func decodeEnvelope(raw []byte) ([]byte, []rawSignature, error) {
	bad := func(format string, args ...any) ([]byte, []rawSignature, error) {
		return nil, nil, fmt.Errorf("%w: %s", ErrInvalidEnvelope, fmt.Sprintf(format, args...))
	}
	var env envelope
	if err := decodeOne(raw, &env); err != nil {
		return bad("%v", err)
	}
	if env.SchemaVersion != envelopeSchemaVersion {
		return bad("unsupported schema_version %d", env.SchemaVersion)
	}
	payload, err := base64.StdEncoding.Strict().DecodeString(env.Payload)
	if err != nil {
		return bad("payload: %v", err)
	}
	if len(payload) == 0 {
		return bad("payload is empty")
	}
	if len(env.Signatures) < 1 || len(env.Signatures) > maxSignatures {
		return bad("need 1 to %d signatures, got %d", maxSignatures, len(env.Signatures))
	}
	sigs := make([]rawSignature, 0, len(env.Signatures))
	for i, s := range env.Signatures {
		if len(s.KeyID) != 16 || !isLowerHex(s.KeyID) {
			return bad("signatures[%d].key_id must be 16 lowercase hex digits", i)
		}
		sig, err := base64.StdEncoding.Strict().DecodeString(s.Sig)
		if err != nil {
			return bad("signatures[%d].sig: %v", i, err)
		}
		if len(sig) != ed25519.SignatureSize {
			return bad("signatures[%d].sig is %d bytes, want %d", i, len(sig), ed25519.SignatureSize)
		}
		sigs = append(sigs, rawSignature{keyID: s.KeyID, sig: sig})
	}
	return payload, sigs, nil
}

// checkSignatures succeeds when at least one signature is by a trusted key
// and valid over the domain-prefixed payload. Errors match
// ErrInvalidSignature.
func checkSignatures(payload []byte, sigs []rawSignature, keys []PublicKey) error {
	trusted := trustedByID(keys)
	if len(trusted) == 0 {
		return fmt.Errorf("%w: no trusted keys configured", ErrInvalidSignature)
	}
	msg := signedMessage(payload)
	for _, s := range sigs {
		pub, ok := trusted[s.keyID]
		if ok && ed25519.Verify(pub, msg, s.sig) {
			return nil
		}
	}
	return ErrInvalidSignature
}

// decodeManifest decodes and validates the signed payload. Errors match
// ErrInvalidManifest.
func decodeManifest(payload []byte) (Manifest, error) {
	if err := checkKeys(payload); err != nil {
		return Manifest{}, fmt.Errorf("%w: %v", ErrInvalidManifest, err)
	}
	var m Manifest
	if err := decodeOne(payload, &m); err != nil {
		return Manifest{}, fmt.Errorf("%w: %v", ErrInvalidManifest, err)
	}
	if err := m.validate(); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// checkKeys requires every object key in b to be unique and lowercase
// [a-z0-9_]. encoding/json matches field names case-insensitively and lets a
// repeated key win, so without this a payload such as
// {"channel":"edge","CHANNEL":"stable"} would mean one thing to this package
// and another to a stricter reader of the same signed bytes.
func checkKeys(b []byte) error {
	type frame struct {
		object    bool
		keys      map[string]bool
		expectKey bool
	}
	var stack []*frame
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		var top *frame
		if len(stack) > 0 {
			top = stack[len(stack)-1]
		}
		if d, ok := tok.(json.Delim); ok && (d == '}' || d == ']') {
			stack = stack[:len(stack)-1]
			continue
		}
		if s, ok := tok.(string); ok && top != nil && top.object && top.expectKey {
			if !validKey(s) {
				return fmt.Errorf("key %q is not lowercase [a-z0-9_]", s)
			}
			if top.keys[s] {
				return fmt.Errorf("key %q appears twice", s)
			}
			top.keys[s] = true
			top.expectKey = false
			continue
		}
		// A value: the enclosing object expects a key next.
		if top != nil && top.object {
			top.expectKey = true
		}
		if d, ok := tok.(json.Delim); ok {
			stack = append(stack, &frame{object: d == '{', keys: map[string]bool{}, expectKey: true})
		}
	}
}

func validKey(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

// decodeOne decodes exactly one JSON value from b into v; anything but
// whitespace after it is an error.
func decodeOne(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after the JSON value")
	}
	return nil
}
