package webui_test

import (
	"crypto/sha256"
	"encoding/base64"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/zeroaggro/zeroaggro/pkg/webui"
)

const (
	index       = "<!doctype html><title>SPA</title><script>theme()</script><div id=app></div>"
	placeholder = "<!doctype html><title>placeholder</title>"
	immutable   = "public, max-age=31536000, immutable"
)

func build() fstest.MapFS {
	return fstest.MapFS{
		"index.html":              {Data: []byte(index)},
		"assets/app-Bq3xZ1_9.js":  {Data: []byte("console.log(1)")},
		"assets/app-1k-z5y_7.css": {Data: []byte("body{}")},
		"assets/logo.png":         {Data: []byte("png")},
		"icon.svg":                {Data: []byte("<svg/>")},
		"manifest.webmanifest":    {Data: []byte("{}")},
		"sub/page.txt":            {Data: []byte("nested")},
	}
}

func newHandler(t *testing.T) *webui.Handler {
	t.Helper()
	h, err := webui.New(build(), []byte(placeholder))
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func serve(h http.Handler, method, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}

func scriptHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}

func TestServe(t *testing.T) {
	h := newHandler(t)
	cases := []struct {
		name, path  string
		status      int
		body, cache string
		ctype       string // prefix; empty: any
	}{
		{"root", "/", 200, index, "no-cache", "text/html"},
		{"index", "/index.html", 200, index, "no-cache", "text/html"},
		{"hashed js", "/assets/app-Bq3xZ1_9.js", 200, "console.log(1)", immutable, ""}, // OS mime tables differ for .js,
		{"hashed css", "/assets/app-1k-z5y_7.css", 200, "body{}", immutable, "text/css"},
		{"root icon", "/icon.svg", 200, "<svg/>", "no-cache", "image/svg+xml"},
		{"unhashed file in assets", "/assets/logo.png", 200, "png", "no-cache", "image/png"},
		{"manifest", "/manifest.webmanifest", 200, "{}", "no-cache", "application/manifest+json"},
		{"nested file", "/sub/page.txt", 200, "nested", "no-cache", "text/plain"},
		{"client route", "/projects/home/issues", 200, index, "no-cache", "text/html"},
		{"client route trailing slash", "/nodes/nas-01/", 200, index, "no-cache", "text/html"},
		{"directory", "/assets", 200, index, "no-cache", "text/html"},
		{"directory slash", "/assets/", 200, index, "no-cache", "text/html"},
		{"missing asset", "/assets/missing.js", 404, "", "no-cache", ""},
		{"missing root file", "/foo.js", 404, "", "no-cache", ""},
		{"traversal", "/../../etc/passwd", 200, index, "no-cache", "text/html"},
		{"traversal to file", "/assets/../../index.html", 200, index, "no-cache", "text/html"},
		{"encoded traversal", "/%2e%2e/%2e%2e/secret.txt", 404, "", "no-cache", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := serve(h, http.MethodGet, tc.path)
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body)
			}
			if tc.body != "" && rec.Body.String() != tc.body {
				t.Fatalf("body %q, want %q", rec.Body, tc.body)
			}
			if got := rec.Header().Get("Cache-Control"); got != tc.cache {
				t.Fatalf("Cache-Control %q, want %q", got, tc.cache)
			}
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, tc.ctype) {
				t.Fatalf("Content-Type %q, want prefix %q", ct, tc.ctype)
			}
			if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Fatal("no nosniff")
			}
			if rec.Header().Get("Referrer-Policy") != "no-referrer" {
				t.Fatal("no Referrer-Policy")
			}
		})
	}
}

func TestCSPPinsInlineScripts(t *testing.T) {
	ui := build()
	ui["index.html"] = &fstest.MapFile{Data: []byte("<script>a()</script><script type=module src=/assets/x.js></script><script>\nb()\n</script>")}
	h, err := webui.New(ui, []byte(placeholder))
	if err != nil {
		t.Fatal(err)
	}
	csp := serve(h, http.MethodGet, "/").Header().Get("Content-Security-Policy")
	want := "script-src 'self' " + scriptHash("a()") + " " + scriptHash("\nb()\n") + ";"
	if !strings.Contains(csp, want) {
		t.Fatalf("CSP %q lacks %q", csp, want)
	}
	for _, d := range []string{"default-src 'self'", "object-src 'none'", "frame-ancestors 'none'", "base-uri 'self'"} {
		if !strings.Contains(csp, d) {
			t.Fatalf("CSP %q lacks %q", csp, d)
		}
	}
	// Assets carry the same policy.
	if got := serve(h, http.MethodGet, "/assets/app-Bq3xZ1_9.js").Header().Get("Content-Security-Policy"); got != csp {
		t.Fatalf("asset CSP %q, want %q", got, csp)
	}
}

func TestHead(t *testing.T) {
	h := newHandler(t)
	for _, p := range []string{"/", "/projects/x", "/assets/app-Bq3xZ1_9.js"} {
		rec := serve(h, http.MethodHead, p)
		if rec.Code != 200 || rec.Body.Len() != 0 {
			t.Fatalf("HEAD %s: %d, body %q", p, rec.Code, rec.Body)
		}
		if rec.Header().Get("Content-Length") == "" {
			t.Fatalf("HEAD %s: no Content-Length", p)
		}
	}
}

func TestMethodNotAllowed(t *testing.T) {
	h := newHandler(t)
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodOptions} {
		rec := serve(h, m, "/")
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
			t.Fatalf("%s: %d Allow %q", m, rec.Code, rec.Header().Get("Allow"))
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
			t.Fatalf("%s: Content-Type %q", m, ct)
		}
		// Exact bytes: the envelope must not drift (#40).
		if got, want := rec.Body.String(), `{"error":{"code":"method_not_allowed","message":"use GET"}}`+"\n"; got != want {
			t.Fatalf("%s: body %q, want %q", m, got, want)
		}
	}
}

func TestPlaceholderWithoutBuild(t *testing.T) {
	h, err := webui.New(nil, []byte(placeholder))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/", "/index.html", "/projects/x", "/assets/app.js"} {
		rec := serve(h, http.MethodGet, p)
		if rec.Code != 200 || rec.Body.String() != placeholder {
			t.Fatalf("%s: %d %s", p, rec.Code, rec.Body)
		}
		if rec.Header().Get("Cache-Control") != "no-cache" || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
			t.Fatalf("%s: headers %v", p, rec.Header())
		}
		if !strings.HasPrefix(rec.Header().Get("Content-Security-Policy"), "default-src 'self'") {
			t.Fatalf("%s: CSP %q", p, rec.Header().Get("Content-Security-Policy"))
		}
	}
}

func TestBuildWithoutIndex(t *testing.T) {
	ui := build()
	delete(ui, "index.html")
	h, err := webui.New(ui, []byte(placeholder))
	if err == nil {
		t.Fatal("no error for a build without index.html")
	}
	if h == nil {
		t.Fatal("no handler alongside the error")
	}
	// The broken build is not served at all, only the placeholder.
	for _, p := range []string{"/", "/assets/app-Bq3xZ1_9.js"} {
		if rec := serve(h, http.MethodGet, p); rec.Code != 200 || rec.Body.String() != placeholder {
			t.Fatalf("%s: %d %s", p, rec.Code, rec.Body)
		}
	}
}

// noSeekFS hides io.Seeker from its files, like an fs.FS that streams.
type noSeekFS struct{ fs.FS }

type noSeekFile struct{ fs.File }

func (n noSeekFS) Open(name string) (fs.File, error) {
	f, err := n.FS.Open(name)
	if err != nil {
		return nil, err
	}
	return noSeekFile{f}, nil
}

func TestNonSeekableFiles(t *testing.T) {
	h, err := webui.New(noSeekFS{build()}, []byte(placeholder))
	if err != nil {
		t.Fatal(err)
	}
	rec := serve(h, http.MethodGet, "/assets/app-1k-z5y_7.css")
	if rec.Code != http.StatusOK || rec.Body.String() != "body{}" || rec.Header().Get("Cache-Control") != immutable {
		t.Fatalf("got %d %q %q", rec.Code, rec.Body, rec.Header().Get("Cache-Control"))
	}
}
