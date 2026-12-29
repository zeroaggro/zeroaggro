package release

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// keyFilePrefix starts a private key file; the rest of the first line is
// the standard base64 of the 32-byte Ed25519 seed.
const keyFilePrefix = "ZEROAGGRO-ED25519-PRIV-V1:"

const maxKeys = 4

// GenerateKeyFile creates a new Ed25519 signing key at path. It never
// overwrites a file (O_EXCL) and creates it with mode 0400. It returns the
// public key; the private key is only ever in the file.
func GenerateKeyFile(path string) (update.PublicKey, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return update.PublicKey{}, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o400)
	if err != nil {
		return update.PublicKey{}, fmt.Errorf("release: keygen: %w", err)
	}
	line := keyFilePrefix + base64.StdEncoding.EncodeToString(priv.Seed()) + "\n"
	_, werr := f.WriteString(line)
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		os.Remove(path)
		return update.PublicKey{}, fmt.Errorf("release: keygen: %w", werr)
	}
	return update.PublicKey{ID: update.KeyID(pub), Key: pub}, nil
}

// ReadKeyFile reads a private key written by GenerateKeyFile.
func ReadKeyFile(path string) (ed25519.PrivateKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("release: key: %w", err)
	}
	s := strings.TrimRight(string(raw), "\r\n")
	b64, ok := strings.CutPrefix(s, keyFilePrefix)
	if !ok || strings.ContainsAny(b64, "\r\n") {
		return nil, fmt.Errorf("release: key %s: not a %s key file", path, strings.TrimSuffix(keyFilePrefix, ":"))
	}
	seed, err := base64.StdEncoding.Strict().DecodeString(b64)
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("release: key %s: malformed seed", path)
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// PublicKeyOf returns the public key and key ID of priv.
func PublicKeyOf(priv ed25519.PrivateKey) update.PublicKey {
	pub := priv.Public().(ed25519.PublicKey)
	return update.PublicKey{ID: update.KeyID(pub), Key: pub}
}

// loadKeys reads every *.key file in dir in name order: 1 to 4 distinct
// keys. On unix a key file readable by group or others is refused.
func loadKeys(dir string) ([]ed25519.PrivateKey, []update.PublicKey, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.key"))
	if err != nil {
		return nil, nil, err
	}
	sort.Strings(paths)
	if len(paths) < 1 || len(paths) > maxKeys {
		return nil, nil, fmt.Errorf("release: keys_dir %s must hold 1 to %d *.key files, found %d", dir, maxKeys, len(paths))
	}
	var privs []ed25519.PrivateKey
	var pubs []update.PublicKey
	seen := map[string]bool{}
	for _, p := range paths {
		if runtime.GOOS != "windows" {
			fi, err := os.Stat(p)
			if err != nil {
				return nil, nil, fmt.Errorf("release: key: %w", err)
			}
			if fi.Mode().Perm()&0o077 != 0 {
				return nil, nil, fmt.Errorf("release: key %s is accessible by group or others (%v); chmod 0400", p, fi.Mode().Perm())
			}
		}
		k, err := ReadKeyFile(p)
		if err != nil {
			return nil, nil, err
		}
		pub := PublicKeyOf(k)
		if seen[pub.ID] {
			return nil, nil, errors.New("release: key " + p + " duplicates another key file")
		}
		seen[pub.ID] = true
		privs = append(privs, k)
		pubs = append(pubs, pub)
	}
	return privs, pubs, nil
}
