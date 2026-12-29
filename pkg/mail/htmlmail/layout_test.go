package htmlmail

import (
	"strings"
	"testing"
)

// A Windows checkout gives layout.html CRLF line endings; the rendered
// mail is the same as from an LF checkout, with "\n" breaks only.
func TestLayoutIgnoresCheckoutLineEndings(t *testing.T) {
	d := view(Doc{Title: "t", Blocks: []Block{Heading("h"), Para(Text("p"))}, Footer: []Line{{Text("f")}}})
	render := func(src string) string {
		var b strings.Builder
		if err := parseLayout(src).ExecuteTemplate(&b, "mail", d); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	lf := strings.ReplaceAll(layoutSource, "\r\n", "\n")
	got, want := render(strings.ReplaceAll(lf, "\n", "\r\n")), render(lf)
	if got != want || strings.Contains(got, "\r") {
		t.Fatal("a CRLF layout renders differently from an LF one")
	}
}
