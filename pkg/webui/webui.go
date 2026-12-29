// Package webui serves the dashboard SPA (the built public/ui/dist) for the
// relay and the cloud: one http.Handler for every non-API path.
//
// It answers GET and HEAD only; other methods get 405 with Allow: GET, HEAD
// and the ADR 0003 JSON error envelope. A path naming a file of the build
// serves that file. Any other path without a dot in its last segment is a
// client-side route and gets index.html (SPA fallback); a missing path whose
// last segment has a dot (a file) gets 404.
//
// Every response carries a Content-Security-Policy that allows only
// same-origin resources plus the inline <script> elements of index.html by
// their SHA-256 hash, Referrer-Policy: no-referrer and
// X-Content-Type-Options: nosniff.
//
// Caching: Vite's content-hashed output (assets/<name>-<8-char hash>.<ext>)
// is sent with Cache-Control: public, max-age=31536000, immutable. Everything
// else (index.html, the fallback, the placeholder, root files such as
// icon.svg or manifest.webmanifest, and an unhashed file under assets/) is
// sent with Cache-Control: no-cache, so a new build is picked up on the next
// load.
package webui

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/zeroaggro/zeroaggro/pkg/api"
)

// Cache-Control values.
const (
	cacheImmutable  = "public, max-age=31536000, immutable"
	cacheRevalidate = "no-cache"
)

// hashedAsset matches Vite's content-hashed build output: assets/, then a
// name ending in "-" and an 8-character base64url hash, then the extension.
// A file copied unhashed into assets/ (from public/ui/public/assets) does not
// match, so it is revalidated instead of cached for a year.
var hashedAsset = regexp.MustCompile(`^assets/[^/]*-[A-Za-z0-9_-]{8}\.[A-Za-z0-9]+$`)

// contentTypes overrides the platform MIME table for build files it may
// lack.
var contentTypes = map[string]string{
	".webmanifest": "application/manifest+json",
}

// Handler serves a dashboard build, or a placeholder page without one.
type Handler struct {
	ui    fs.FS  // nil: serve the placeholder for every path
	index []byte // index.html of ui, or the placeholder
	csp   string
}

// New returns a handler serving ui (a build with index.html at its root). A
// nil ui serves placeholder (a self-contained HTML page) for every path. A
// non-nil ui without a readable index.html also serves placeholder, and New
// returns the read error alongside the usable handler so the caller can log
// it.
func New(ui fs.FS, placeholder []byte) (*Handler, error) {
	if ui == nil {
		return &Handler{index: placeholder, csp: contentSecurityPolicy(placeholder)}, nil
	}
	index, err := fs.ReadFile(ui, "index.html")
	if err != nil {
		return &Handler{index: placeholder, csp: contentSecurityPolicy(placeholder)}, err
	}
	return &Handler{ui: ui, index: index, csp: contentSecurityPolicy(index)}, nil
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hdr := w.Header()
	hdr.Set("Cache-Control", cacheRevalidate)
	hdr.Set("X-Content-Type-Options", "nosniff")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		hdr.Set("Allow", "GET, HEAD")
		api.WriteError(w, api.CodeMethodNotAllowed, "use GET", "")
		return
	}
	hdr.Set("Content-Security-Policy", h.csp)
	hdr.Set("Referrer-Policy", "no-referrer")
	// Clean keeps name inside the build: no "..", no leading slash.
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if h.ui != nil && name != "" && name != "index.html" {
		if h.serveFile(w, r, name) {
			return
		}
		if strings.Contains(path.Base(name), ".") {
			// A missing file, not a client-side route: no HTML fallback.
			http.NotFound(w, r)
			return
		}
	}
	hdr.Set("Content-Type", "text/html; charset=utf-8")
	hdr.Set("Content-Length", strconv.Itoa(len(h.index)))
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(h.index)
}

// serveFile serves the regular file name of the build and reports whether
// it exists. Range and conditional requests are handled by
// http.ServeContent.
func (h *Handler) serveFile(w http.ResponseWriter, r *http.Request, name string) bool {
	f, err := h.ui.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	content, ok := f.(io.ReadSeeker)
	if !ok {
		data, err := io.ReadAll(f)
		if err != nil {
			return false
		}
		content = bytes.NewReader(data)
	}
	if hashedAsset.MatchString(name) {
		w.Header().Set("Cache-Control", cacheImmutable)
	}
	if ct, ok := contentTypes[path.Ext(name)]; ok {
		w.Header().Set("Content-Type", ct)
	}
	// embed.FS reports a zero ModTime, which ServeContent ignores.
	http.ServeContent(w, r, name, st.ModTime(), content)
	return true
}

// inlineScript matches an inline <script> element (no attributes) of
// index.html, e.g. the SPA's pre-paint theme switch.
var inlineScript = regexp.MustCompile(`(?s)<script>(.*?)</script>`)

// contentSecurityPolicy allows only same-origin resources, since the SPA
// self-hosts every asset (no third-party URLs). The inline scripts of index
// are allowed by their SHA-256 hash, so no other inline script runs.
func contentSecurityPolicy(index []byte) string {
	script := "script-src 'self'"
	for _, m := range inlineScript.FindAllSubmatch(index, -1) {
		sum := sha256.Sum256(m[1])
		script += " 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	}
	return "default-src 'self'; " + script + "; img-src 'self' data:; style-src 'self' 'unsafe-inline'; " +
		"object-src 'none'; base-uri 'self'; frame-ancestors 'none'; form-action 'self'"
}
