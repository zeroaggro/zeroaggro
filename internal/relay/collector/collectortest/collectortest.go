// Package collectortest holds test helpers shared by the relay-local
// collector adapters: a throwaway CA with a server certificate for
// 127.0.0.1 / localhost, and a redacting collector.Secret. It is imported
// by tests only.
package collectortest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
)

// CA is a test CA and a server certificate it signed for 127.0.0.1,
// ::1 and localhost.
type CA struct {
	// File is a PEM file holding the CA certificate (for ca_file).
	File string
	// Server is the server certificate with its key.
	Server tls.Certificate
}

// NewCA creates a CA valid for an hour around now.
func NewCA(t testing.TB) *CA {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "zeroaggro test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return &CA{File: file, Server: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}}
}

// ServerTLS returns a server TLS config presenting the server certificate.
func (ca *CA) ServerTLS() *tls.Config {
	return &tls.Config{Certificates: []tls.Certificate{ca.Server}, MinVersion: tls.VersionTLS12}
}

// Redacted is what Secret prints.
const Redacted = "[REDACTED]"

// Secret is a collector.Secret whose fmt output is always Redacted.
type Secret string

var _ collector.Secret = Secret("")

func (s Secret) Reveal() string   { return string(s) }
func (s Secret) IsZero() bool     { return s == "" }
func (s Secret) String() string   { return Redacted }
func (s Secret) GoString() string { return Redacted }
func (s Secret) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, Redacted)
}
