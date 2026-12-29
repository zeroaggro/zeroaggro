package update

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"testing"
)

// TestTrustedKeysValid fails when a non-empty slot in keys.go is malformed
// or duplicates another one, so a bad key commit cannot ship silently.
func TestTrustedKeysValid(t *testing.T) {
	keys, err := parseKeySlots(trustedKeySlots)
	if err != nil {
		t.Fatal(err)
	}
	want := 0
	for _, s := range trustedKeySlots {
		if s.b64 != "" {
			want++
		}
	}
	if got := len(TrustedKeys()); got != want || len(keys) != want {
		t.Fatalf("TrustedKeys() has %d keys, want %d", got, want)
	}
	for _, k := range keys {
		if k.ID != KeyID(k.Key) {
			t.Errorf("key %s: ID does not match KeyID", k.ID)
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
