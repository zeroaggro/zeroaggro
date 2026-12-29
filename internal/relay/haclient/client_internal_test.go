package haclient

import (
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector/collectortest"
)

// transport returns the upgrade transport of a client for c.
func transport(t *testing.T, c Config) (*Settings, *http.Client, *http.Transport) {
	t.Helper()
	s, err := c.Compile(collectortest.Secret("tok"))
	if err != nil {
		t.Fatal(err)
	}
	hc := New(s).http
	tr, ok := hc.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport is %T", hc.Transport)
	}
	return s, hc, tr
}

// TestUpgradeTransport pins the guarantees of the upgrade client that no
// behavioural test can see: no proxy (ProxyFromEnvironment skips the
// loopback test servers), no connection reuse, no redirects, and a TLS
// config of its own.
func TestUpgradeTransport(t *testing.T) {
	for _, c := range []Config{
		{URL: "https://ha.local:8123", ServerName: "ha.example.org"},
		{URL: "http://ha.local:8123", AllowInsecureHTTP: true},
	} {
		s, hc, tr := transport(t, c)
		if tr.Proxy != nil {
			t.Fatalf("%s: the upgrade uses a proxy", c.URL)
		}
		if !tr.DisableKeepAlives {
			t.Fatalf("%s: keep-alives are on", c.URL)
		}
		if hc.CheckRedirect == nil || !errors.Is(hc.CheckRedirect(nil, nil), http.ErrUseLastResponse) {
			t.Fatalf("%s: redirects are followed", c.URL)
		}
		if s.tlsConfig == nil {
			if tr.TLSClientConfig != nil {
				t.Fatalf("%s: TLS config for http", c.URL)
			}
			continue
		}
		got := tr.TLSClientConfig
		if got == nil || got == s.tlsConfig {
			t.Fatalf("%s: TLS config not cloned (%p, settings %p)", c.URL, got, s.tlsConfig)
		}
		if got.ServerName != "ha.example.org" || got.ServerName != s.tlsConfig.ServerName ||
			got.RootCAs != s.tlsConfig.RootCAs || got.MinVersion != s.tlsConfig.MinVersion ||
			!slices.Equal(got.NextProtos, []string{"http/1.1"}) {
			t.Fatalf("%s: cloned TLS config differs: %+v", c.URL, got)
		}
		// Changing one side leaves the other alone.
		s.tlsConfig.ServerName = "changed.example"
		if got.ServerName != "ha.example.org" {
			t.Fatalf("%s: client follows changes of the settings' TLS config", c.URL)
		}
		got.InsecureSkipVerify = true
		if s.tlsConfig.InsecureSkipVerify {
			t.Fatalf("%s: settings follow changes of the client's TLS config", c.URL)
		}
	}
}
