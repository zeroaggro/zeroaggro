package engine

import (
	"net/http"
	"testing"
)

// LAN sinks (webhook, ntfy, Gotify) never use a proxy; Pushover, an
// internet API like Telegram, honours HTTP(S)_PROXY / NO_PROXY.
func TestSinkHTTPClientProxies(t *testing.T) {
	transport := func(c *http.Client) *http.Transport {
		t.Helper()
		tr, ok := c.Transport.(*http.Transport)
		if !ok {
			t.Fatalf("transport %T", c.Transport)
		}
		return tr
	}
	if tr := transport(lanHTTPClient(nil)); tr.Proxy != nil {
		t.Error("a LAN sink client uses a proxy")
	}
	tr := transport(internetHTTPClient())
	if tr.Proxy == nil {
		t.Fatal("the Pushover client ignores HTTP(S)_PROXY")
	}
	if tr.TLSClientConfig == nil || tr.TLSClientConfig.RootCAs != nil {
		t.Error("the Pushover client does not verify against the system roots")
	}
}
