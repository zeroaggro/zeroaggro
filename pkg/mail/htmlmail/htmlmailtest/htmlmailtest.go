// Package htmlmailtest checks rendered mail HTML (htmlmail.Render) in the
// tests of the packages that build mails: the cloud's account mails and
// the email sink.
package htmlmailtest

import (
	"html"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var (
	tagRE = regexp.MustCompile(`<(/?)([a-zA-Z][a-zA-Z0-9]*)\b[^>]*>`)
	// hrefRE matches an href attribute quoted with ", with ' or not at all.
	hrefRE = regexp.MustCompile(`(?i)\bhref\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+))`)
	// remote are the ways a document can load something: none may appear.
	remote = []string{"<img", "<script", "<link", "<iframe", "<object", "<embed", "<svg", "<video", "<audio",
		"src=", "srcset=", "background=", "url(", "@import", "<!--"}
	void = map[string]bool{"meta": true, "br": true, "hr": true, "img": true, "input": true, "link": true}
)

// Check fails t unless doc is a well-formed mail document: a doctype, every
// element closed in order, no HTML comment, nothing that loads a resource
// (images, scripts, stylesheets, fonts, CSS url()), and links only to
// allowed URLs (compared after HTML unescaping and after undoing the
// percent-encoding html/template adds for bytes a URL must not hold raw;
// "%2F" and other escapes of characters it leaves alone still count).
// Any other http(s) URL in the text fails t as well. It returns the hrefs
// in document order.
func Check(t testing.TB, doc string, allowed ...string) []string {
	t.Helper()
	if !strings.HasPrefix(doc, "<!doctype html>") || !strings.HasSuffix(strings.TrimSpace(doc), "</html>") {
		t.Errorf("not a complete HTML document:\n%s", doc)
	}
	lower := strings.ToLower(doc)
	for _, r := range remote {
		if strings.Contains(lower, r) {
			t.Errorf("document contains %q", r)
		}
	}
	var stack []string
	for _, m := range tagRE.FindAllStringSubmatch(doc, -1) {
		name := strings.ToLower(m[2])
		switch {
		case void[name]:
		case m[1] == "":
			stack = append(stack, name)
		case len(stack) == 0 || stack[len(stack)-1] != name:
			t.Fatalf("</%s> does not close the open <%v>", name, stack)
		default:
			stack = stack[:len(stack)-1]
		}
	}
	if len(stack) != 0 {
		t.Errorf("unclosed elements %v", stack)
	}
	var hrefs []string
	for _, m := range hrefRE.FindAllStringSubmatch(doc, -1) {
		h := html.UnescapeString(m[1] + m[2] + m[3])
		if !slices.ContainsFunc(allowed, func(a string) bool { return a == h || unescape(a) == unescape(h) }) {
			t.Errorf("link to %q, allowed %q", h, allowed)
		}
		hrefs = append(hrefs, h)
	}
	if n := strings.Count(lower, "http://") + strings.Count(lower, "https://"); n > 0 {
		// Every URL in the document is one of the allowed links (as an
		// href or as its copyable text); nothing else names a host.
		rest := hrefRE.ReplaceAllString(lower, "")
		for _, a := range allowed {
			rest = strings.ReplaceAll(rest, strings.ToLower(html.EscapeString(a)), "")
			rest = strings.ReplaceAll(rest, strings.ToLower(a), "")
		}
		if strings.Contains(rest, "http://") || strings.Contains(rest, "https://") {
			t.Errorf("document names a URL that is not an allowed link:\n%s", doc)
		}
	}
	return hrefs
}

// unescape decodes the %XX escapes html/template's URL normalizer adds:
// those of bytes it would not leave as they are. An escape of an
// unreserved or reserved character ("%2F", "%3F") stays, since decoding it
// changes the URL.
func unescape(u string) string {
	var b strings.Builder
	for i := 0; i < len(u); i++ {
		if u[i] == '%' && i+2 < len(u) {
			if v, err := strconv.ParseUint(u[i+1:i+3], 16, 8); err == nil && !keptByTemplate(byte(v)) {
				b.WriteByte(byte(v))
				i += 2
				continue
			}
		}
		b.WriteByte(u[i])
	}
	return b.String()
}

// keptByTemplate reports whether html/template leaves c unescaped in a URL.
func keptByTemplate(c byte) bool {
	switch {
	case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		return true
	}
	return strings.IndexByte("-._~!#$&*+,/:;=?@[]%", c) >= 0
}

// Text returns the visible text of doc's body, tags removed, entities
// decoded and whitespace collapsed, for asserting on the copy.
func Text(doc string) string {
	_, body, _ := strings.Cut(doc, "<body")
	body = tagRE.ReplaceAllString(body, " ")
	return strings.Join(strings.Fields(html.UnescapeString(strings.ReplaceAll(body, "&nbsp;", " "))), " ")
}
