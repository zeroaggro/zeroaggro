package htmlmailtest

import (
	"fmt"
	"testing"
)

// recorder is a testing.TB that records failures instead of stopping.
type recorder struct {
	testing.TB
	failures []string
}

func (r *recorder) Helper() {}

func (r *recorder) Errorf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

func (r *recorder) Fatalf(format string, args ...any) { r.Errorf(format, args...) }

func doc(body string) string {
	return "<!doctype html>\n<html><head><title>t</title></head><body>" + body + "</body></html>\n"
}

func TestCheck(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		allowed    []string
		fail       bool
	}{
		{"allowed link", `<a href="https://a.example/x?a=1&amp;b=2">x</a>`, []string{"https://a.example/x?a=1&b=2"}, false},
		{"template escapes", `<a href="https://a.example/?q=%3cb%3e%20%27q%27">x</a>`, []string{"https://a.example/?q=<b> 'q'"}, false},
		{"single-quoted href", `<a href='https://evil.example/'>x</a>`, []string{"https://a.example/"}, true},
		{"unquoted href", `<a href=https://evil.example/>x</a>`, []string{"https://a.example/"}, true},
		{"decoded slash is another URL", `<a href="https://a.example/a/b">x</a>`, []string{"https://a.example/a%2Fb"}, true},
		{"URL in text", `<p>see https://evil.example/</p>`, nil, true},
		{"image", `<img alt="">`, nil, true},
		{"comment", `<!-- x -->`, nil, true},
		{"unclosed", `<p><b>x</p>`, nil, true},
	} {
		r := &recorder{TB: t}
		Check(r, doc(tc.body), tc.allowed...)
		if failed := len(r.failures) > 0; failed != tc.fail {
			t.Errorf("%s: failed %v, want %v (%q)", tc.name, failed, tc.fail, r.failures)
		}
	}
}
