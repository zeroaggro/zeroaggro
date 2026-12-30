package update

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
)

// The release signing public keys clients trust (ADR 0009 "Keys"), as
// standard base64 of the 32-byte Ed25519 public key. current is the active
// signing key, next its offline successor. An empty slot is skipped;
// with both empty, every check fails closed with ErrInvalidSignature.
// TestTrustedKeysValid fails on a malformed or duplicate non-empty slot.
const (
	currentKey = "vvBBAF7HS+3sEQOgXztkPwWTSjoyHdq+L2hYcdJsxv8="
	nextKey    = "bhLEO+CFQKwHUGQE2v5LWWrl0DSpb1/antEKVPBwRfw="
)

// keySlot is one named trusted-key slot.
type keySlot struct{ name, b64 string }

var trustedKeySlots = []keySlot{{"current", currentKey}, {"next", nextKey}}

// PublicKey is a trusted release signing key. ID must equal KeyID(Key);
// Verify ignores a key whose ID does not match or whose Key is not 32 bytes.
type PublicKey struct {
	ID  string
	Key ed25519.PublicKey
}

// KeyID returns the key ID of pub as it appears in envelope signatures: the
// first 8 bytes of SHA-256("zeroaggro/release-key-id\x00" || pub) as 16
// lowercase hex digits.
func KeyID(pub ed25519.PublicKey) string {
	h := sha256.New()
	h.Write([]byte("zeroaggro/release-key-id\x00"))
	h.Write(pub)
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// TrustedKeys returns the release keys compiled into this binary (keys.go).
// Malformed slots are skipped. Verification fails closed without a usable key.
func TrustedKeys() []PublicKey {
	keys, _ := parseKeySlots(trustedKeySlots)
	return keys
}

// parseKeySlots parses the non-empty slots. It returns every key that
// parsed and an error naming the first malformed or duplicate slot.
func parseKeySlots(slots []keySlot) ([]PublicKey, error) {
	var keys []PublicKey
	var firstErr error
	seen := map[string]bool{}
	for _, s := range slots {
		if s.b64 == "" {
			continue
		}
		raw, err := base64.StdEncoding.Strict().DecodeString(s.b64)
		if err == nil && len(raw) != ed25519.PublicKeySize {
			err = fmt.Errorf("%d bytes, want %d", len(raw), ed25519.PublicKeySize)
		}
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("update: key slot %s: %v", s.name, err)
			}
			continue
		}
		pub := ed25519.PublicKey(raw)
		id := KeyID(pub)
		if seen[id] {
			if firstErr == nil {
				firstErr = fmt.Errorf("update: key slot %s duplicates another slot", s.name)
			}
			continue
		}
		seen[id] = true
		keys = append(keys, PublicKey{ID: id, Key: pub})
	}
	return keys, firstErr
}

// trustedByID indexes the usable keys by their ID.
func trustedByID(keys []PublicKey) map[string]ed25519.PublicKey {
	m := make(map[string]ed25519.PublicKey, len(keys))
	for _, k := range keys {
		if len(k.Key) != ed25519.PublicKeySize || k.ID != KeyID(k.Key) {
			continue
		}
		m[k.ID] = k.Key
	}
	return m
}
