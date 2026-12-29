package collector_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
)

// selfSignedPEM returns a PEM self-signed certificate for host.
func selfSignedPEM(t *testing.T, host string) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: host},
		DNSNames:              []string{host},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func writeFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadCAFile(t *testing.T) {
	good := writeFile(t, "ca.pem", selfSignedPEM(t, "ha.example"))
	notPEM := writeFile(t, "bad.pem", []byte("not a certificate"))
	big := writeFile(t, "big.pem", []byte(strings.Repeat("x", collector.MaxCAFileBytes+1)))
	cases := []struct {
		name, path, wantErr string
	}{
		{"valid", good, ""},
		{"not pem", notPEM, "holds no PEM certificate"},
		{"too large", big, "is larger than 1048576 bytes"},
		{"missing", good + ".missing", good + ".missing"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pool, err := collector.LoadCAFile(tc.path)
			if tc.wantErr == "" {
				if err != nil || pool == nil {
					t.Fatalf("LoadCAFile = %v, %v", pool, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("LoadCAFile err = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestTLSConfig(t *testing.T) {
	ca := writeFile(t, "ca.pem", selfSignedPEM(t, "ha.example"))
	notPEM := writeFile(t, "bad.pem", []byte("nope"))
	cases := []struct {
		name, serverName, caFile, wantErr string
		wantPool                          bool
	}{
		{"system roots", "imap.example.org", "", "", false},
		{"pinned ca", "ha.example", ca, "", true},
		{"ip address", "192.0.2.1", "", "", false},
		{"empty server name", "", "", "server_name: is required", false},
		{"space in server name", "a b", "", "server_name: must be a host name", false},
		{"control in server name", "a\x00b", "", "server_name: must be a host name", false},
		{"bad ca", "ha.example", notPEM, "ca_file: " + notPEM + " holds no PEM certificate", false},
		{"missing ca", "ha.example", ca + ".missing", "ca_file: ", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := collector.TLSConfig(tc.serverName, tc.caFile)
			if tc.wantErr != "" {
				if err == nil || !strings.HasPrefix(err.Error(), tc.wantErr) {
					t.Fatalf("TLSConfig err = %v, want prefix %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if cfg.ServerName != tc.serverName || cfg.MinVersion != tls.VersionTLS12 || cfg.InsecureSkipVerify {
				t.Fatalf("config: server %q, min %x, skip %v", cfg.ServerName, cfg.MinVersion, cfg.InsecureSkipVerify)
			}
			if (cfg.RootCAs != nil) != tc.wantPool {
				t.Fatalf("RootCAs set = %v, want %v", cfg.RootCAs != nil, tc.wantPool)
			}
		})
	}
}
