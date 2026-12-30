package update

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"testing"
)

// Pin the release key IDs in rotation order. A drill build may append a
// throwaway key after these two slots.
func TestTrustedKeysValid(t *testing.T) {
	if _, err := parseKeySlots(trustedKeySlots); err != nil {
		t.Fatal(err)
	}
	keys := TrustedKeys()
	want := [...]string{"cb6d9480b62ae519", "638acae7f38b3fbc"}
	wantCount := len(want)
	if len(trustedKeySlots) == 3 && trustedKeySlots[2].b64 != "" {
		wantCount++
	}
	if len(keys) != wantCount {
		t.Fatalf("TrustedKeys() has %d keys, want %d", len(keys), wantCount)
	}
	for i, id := range want {
		k := keys[i]
		if len(k.Key) != ed25519.PublicKeySize || k.ID != id || k.ID != KeyID(k.Key) {
			t.Errorf("slot %s: got %d bytes and ID %q, want %d bytes and ID %q", trustedKeySlots[i].name, len(k.Key), k.ID, ed25519.PublicKeySize, id)
		}
	}
}

func TestParseKeySlots(t *testing.T) {
	gen := func() string {
		pub, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return base64.StdEncoding.EncodeToString(pub)
	}
	a, b := gen(), gen()
	tests := []struct {
		name    string
		slots   []keySlot
		keys    int
		wantErr bool
	}{
		{"both empty", []keySlot{{"current", ""}, {"next", ""}}, 0, false},
		{"one key", []keySlot{{"current", a}, {"next", ""}}, 1, false},
		{"two keys", []keySlot{{"current", a}, {"next", b}}, 2, false},
		{"bad base64", []keySlot{{"current", "not base64!"}, {"next", b}}, 1, true},
		{"unpadded base64", []keySlot{{"current", a[:len(a)-1]}}, 0, true},
		{"wrong length", []keySlot{{"current", base64.StdEncoding.EncodeToString(make([]byte, 31))}}, 0, true},
		{"duplicate", []keySlot{{"current", a}, {"next", a}}, 1, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			keys, err := parseKeySlots(tt.slots)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if len(keys) != tt.keys {
				t.Fatalf("got %d keys, want %d", len(keys), tt.keys)
			}
		})
	}
}
