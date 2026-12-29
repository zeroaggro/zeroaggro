// Package mailtest provides a fake TLS SMTP server for tests of mail
// senders (pkg/mail, the relay's email sinks).
package mailtest

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// Cert returns a self-signed certificate for 127.0.0.1 and localhost, and
// the pool that trusts it.
func Cert(t testing.TB) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "fake smtp"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1)},
		DNSNames:              []string{"localhost"},
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}

// Options configures a Server.
type Options struct {
	// StartTLS advertises STARTTLS on a plain connection.
	StartTLS bool
	// Implicit speaks TLS from the first byte.
	Implicit bool
}

// Server is a minimal SMTP server. It records the commands it got (AUTH
// lines with their credentials), whether they arrived over TLS, and the
// DATA of each message. Set the Reject fields before the first connection.
type Server struct {
	// RejectRcpt answers every RCPT with a 550 that quotes the address, as
	// real servers do.
	RejectRcpt bool
	// RejectAddr, if set, refuses only the RCPT that names it (550).
	RejectAddr string
	// RejectCode replaces the "550 5.1.1" of a refused RCPT, if set.
	RejectCode string

	ln     net.Listener
	tlsCfg *tls.Config
	pool   *x509.CertPool
	der    []byte
	opts   Options

	mu    sync.Mutex
	cmds  []Command
	data  []string
	conns sync.WaitGroup
}

// Command is one command line the server got.
type Command struct {
	Line string
	// TLS is whether it arrived over TLS.
	TLS bool
}

// NewServer starts a Server on 127.0.0.1 with a fresh certificate (Pool
// trusts it); it stops when the test ends.
func NewServer(t testing.TB, opts Options) *Server {
	t.Helper()
	cert, pool := Cert(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &Server{ln: ln, tlsCfg: &tls.Config{Certificates: []tls.Certificate{cert}}, pool: pool, der: cert.Certificate[0], opts: opts}
	go f.accept()
	t.Cleanup(func() {
		_ = ln.Close()
		f.conns.Wait()
	})
	return f
}

// Addr is the server's host:port.
func (f *Server) Addr() string { return f.ln.Addr().String() }

// Pool trusts the server's certificate.
func (f *Server) Pool() *x509.CertPool { return f.pool }

// CertPEM is the server's certificate in PEM, for a ca_file.
func (f *Server) CertPEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.der})
}

// Commands returns the commands received so far.
func (f *Server) Commands() []Command {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Command(nil), f.cmds...)
}

// Messages returns the DATA of every accepted message so far (dot
// unstuffed, CRLF line ends).
func (f *Server) Messages() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.data...)
}

func (f *Server) accept() {
	for {
		c, err := f.ln.Accept()
		if err != nil {
			return
		}
		f.conns.Add(1)
		go func() {
			defer f.conns.Done()
			f.serve(c)
		}()
	}
}

func (f *Server) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	isTLS := false
	if f.opts.Implicit {
		c = tls.Server(c, f.tlsCfg)
		isTLS = true
	}
	rd := bufio.NewReader(c)
	reply := func(s string) { _, _ = io.WriteString(c, s+"\r\n") }
	reply("220 fake ESMTP")
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		f.mu.Lock()
		f.cmds = append(f.cmds, Command{Line: line, TLS: isTLS})
		f.mu.Unlock()
		verb := strings.ToUpper(strings.SplitN(line, " ", 2)[0])
		switch verb {
		case "EHLO", "HELO":
			ext := []string{"fake"}
			if f.opts.StartTLS && !isTLS {
				ext = append(ext, "STARTTLS")
			}
			ext = append(ext, "AUTH PLAIN")
			for i, e := range ext {
				sep := "-"
				if i == len(ext)-1 {
					sep = " "
				}
				reply("250" + sep + e)
			}
		case "STARTTLS":
			reply("220 go ahead")
			tc := tls.Server(c, f.tlsCfg)
			if err := tc.Handshake(); err != nil {
				return
			}
			c, rd, isTLS = tc, bufio.NewReader(tc), true
		case "AUTH":
			reply("235 ok")
		case "MAIL", "RCPT":
			if verb == "RCPT" && (f.RejectRcpt || (f.RejectAddr != "" && strings.Contains(line, "<"+f.RejectAddr+">"))) {
				code := "550 5.1.1"
				if f.RejectCode != "" {
					code = f.RejectCode
				}
				reply(code + " " + strings.TrimPrefix(line, "RCPT TO:") + ": recipient unknown")
				continue
			}
			reply("250 ok")
		case "DATA":
			reply("354 go ahead")
			var b strings.Builder
			for {
				l, err := rd.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				b.WriteString(strings.TrimPrefix(l, "."))
			}
			f.mu.Lock()
			f.data = append(f.data, b.String())
			f.mu.Unlock()
			reply("250 queued")
		case "RSET":
			reply("250 reset")
		case "QUIT":
			reply("221 bye")
			return
		default:
			reply("502 unknown")
		}
	}
}
