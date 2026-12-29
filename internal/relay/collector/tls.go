package collector

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode"
)

// MaxCAFileBytes bounds a CA file read by LoadCAFile.
const MaxCAFileBytes = 1 << 20

// LoadCAFile reads a PEM file of at most MaxCAFileBytes holding at least
// one certificate (a CA or a pinned self-signed server certificate) and
// returns it as a pool. Errors name the path, never the file's content.
func LoadCAFile(path string) (*x509.CertPool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	pem, err := io.ReadAll(io.LimitReader(f, MaxCAFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if len(pem) > MaxCAFileBytes {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, MaxCAFileBytes)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("%s holds no PEM certificate", path)
	}
	return pool, nil
}

// TLSConfig returns the client TLS config of a relay-local collector:
// certificate verification always on, at least TLS 1.2, verifying the
// server as serverName (the adapter passes its host when the user set no
// server_name), against the system roots or, when caFile is set, only the
// certificates in caFile (see LoadCAFile).
//
// Errors name the config field relative to the adapter's block, as
// "server_name: …" or "ca_file: …", so an adapter whose block uses these
// field names returns them unchanged.
func TLSConfig(serverName, caFile string) (*tls.Config, error) {
	if serverName == "" {
		return nil, errors.New("server_name: is required")
	}
	if strings.ContainsFunc(serverName, unicode.IsSpace) || strings.ContainsFunc(serverName, unicode.IsControl) {
		return nil, errors.New("server_name: must be a host name")
	}
	cfg := &tls.Config{ServerName: serverName, MinVersion: tls.VersionTLS12}
	if caFile != "" {
		pool, err := LoadCAFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("ca_file: %v", err)
		}
		cfg.RootCAs = pool
	}
	return cfg, nil
}
