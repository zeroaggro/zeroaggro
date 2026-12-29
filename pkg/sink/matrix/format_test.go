package matrix

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink/chat"
)

func openMsg() chat.Message {
	return chat.Message{
		State: chat.StateOpen, Severity: protocol.SeverityCritical,
		Title: "Disk full", Detail: "93% used\nsda1", SourceID: "host-1.disk",
		RouteTags: []string{"ops", "db"}, Link: "https://example.com/x?a=1&b=2",
		FirstSeenAt: time.Date(2026, 12, 1, 10, 5, 0, 0, time.FixedZone("CET", 3600)),
	}
}

func full(m chat.Message) rendering { return render(m, clean(m.Detail), true) }

func TestRenderOpen(t *testing.T) {
	r := full(openMsg())
	wantPlain := "🔴 CRITICAL\nDisk full\n\n93% used\nsda1\n\nhost-1.disk · #ops #db · since 2026-12-01 09:05 UTC · Open: https://example.com/x?a=1&b=2"
	wantHTML := "<b>🔴 CRITICAL</b><br><b>Disk full</b><br><br>93% used<br>sda1<br><br>" +
		"<code>host-1.disk</code> · #ops #db · since 2026-12-01 09:05 UTC · " +
		`<a href="https://example.com/x?a=1&amp;b=2">Open</a>`
	if r.plain != wantPlain {
		t.Errorf("plain =\n%q\nwant\n%q", r.plain, wantPlain)
	}
	if r.html != wantHTML {
		t.Errorf("html =\n%q\nwant\n%q", r.html, wantHTML)
	}
}

func TestRenderShortStates(t *testing.T) {
	m := openMsg()
	m.State = chat.StateResolved
	if r := full(m); r.plain != "✅ RESOLVED\nDisk full\nhost-1.disk" ||
		r.html != "<b>✅ RESOLVED</b><br><del>Disk full</del><br><code>host-1.disk</code>" {
		t.Errorf("resolved = %+v", r)
	}
	m.State = chat.StateSuperseded
	if r := full(m); !strings.HasPrefix(r.plain, "↻ Moved to a newer message\n") {
		t.Errorf("superseded = %+v", r)
	}
	tm := chat.TestMessage()
	if r := full(tm); r.plain != "🧪 TEST\n"+chat.TestTitle+"\n\n"+chat.TestDetail {
		t.Errorf("test = %q", r.plain)
	}
}

// tagPattern finds every tag in an HTML rendering.
var tagPattern = regexp.MustCompile(`<[^>]*>`)

// allowedTag is the complete set of tags this package may emit.
var allowedTag = regexp.MustCompile(`^(<b>|</b>|<br>|<code>|</code>|<del>|</del>|<a href="https?://[^"<>]*">|</a>)$`)

func TestRenderHTMLInjection(t *testing.T) {
	m := openMsg()
	m.Title = `<script>alert(1)</script> "q" 'a' & <a href=javascript:alert(1)>x</a>`
	m.Detail = "<img src=x onerror=alert(1)>\n</code><b>bold</b>"
	m.SourceID = `src"><script>`
	m.RouteTags = []string{"<i>", `"t"`}
	m.Link = "javascript:alert(1)"
	for _, st := range []chat.State{chat.StateOpen, chat.StateResolved} {
		m.State = st
		r := full(m)
		for _, tag := range tagPattern.FindAllString(r.html, -1) {
			if !allowedTag.MatchString(tag) {
				t.Errorf("%s: html has tag %q: %s", st, tag, r.html)
			}
		}
		if strings.ContainsAny(stripTags(r.html), `"'`) {
			t.Errorf("%s: unescaped quote: %s", st, r.html)
		}
	}
	m.State = chat.StateOpen
	if r := full(m); !strings.Contains(r.html, "&lt;script&gt;alert(1)&lt;/script&gt; &#34;q&#34; &#39;a&#39; &amp;") {
		t.Errorf("title not escaped: %s", r.html)
	}
	// A link that is not http(s) is left out of both renderings.
	if r := full(m); strings.Contains(r.plain, chat.LinkText+":") || strings.Contains(r.html, "<a ") {
		t.Errorf("non-http link shown: %+v", r)
	}
	// A link with a quote cannot break out of the attribute.
	m.Link = `https://example.com/"><script>`
	r := full(m)
	if !strings.Contains(r.html, `<a href="https://example.com/&#34;&gt;&lt;script&gt;">`) {
		t.Errorf("link attribute = %s", r.html)
	}
}

func stripTags(s string) string { return tagPattern.ReplaceAllString(s, "") }

func TestRenderDefusesRoomMention(t *testing.T) {
	m := openMsg()
	m.Title = "@room look"
	m.Detail = "hey @ROOM and @Room!"
	m.SourceID = "x@room"
	m.Link = "https://example.com/@room"
	r := full(m)
	// The href keeps the URL as is (no push rule reads it); the text
	// around it must not hold a raw @room.
	for _, s := range []string{r.plain, stripTags(r.html)} {
		if strings.Contains(strings.ToLower(s), "@room") {
			t.Errorf("rendering has a raw @room: %q", s)
		}
		if !strings.Contains(s, "@⁠room look") || !strings.Contains(s, "@⁠ROOM") {
			t.Errorf("rendering lost the text: %q", s)
		}
	}
	// The URL cannot be changed, so it is left out of the plain body but
	// kept in the href.
	if strings.Contains(r.plain, "Open:") || !strings.Contains(r.html, `href="https://example.com/@room"`) {
		t.Errorf("link = %+v", r)
	}
}

func encodeText(r rendering) ([]byte, error) { return encodeJSON(newText(r, msgTypeText)) }

func encodeEdit(r rendering) ([]byte, error) { return encodeJSON(newEdit(r, "$e")) }

func TestFitTruncation(t *testing.T) {
	details := map[string]string{
		"ascii":      strings.Repeat("a", 100000),
		"html heavy": strings.Repeat(`<&>"'`, 20000),
		"multi-byte": strings.Repeat("é€", 40000),
		"astral":     strings.Repeat("😀", 30000),
		"mixed":      strings.Repeat("a😀<é\n", 20000),
	}
	// Shifted starts, so a cut by bytes instead of runes would split a
	// character for at least one of them.
	for k := 1; k <= 3; k++ {
		details["astral shifted "+strings.Repeat("a", k)] = strings.Repeat("a", k) + strings.Repeat("😀", 30000)
		details["multi-byte shifted "+strings.Repeat("a", k)] = strings.Repeat("a", k) + strings.Repeat("€", 40000)
	}
	for name, d := range details {
		for enc, encode := range map[string]func(rendering) ([]byte, error){"text": encodeText, "edit": encodeEdit} {
			m := openMsg()
			m.Detail = d
			b, err := fit(m, encode)
			if err != nil {
				t.Fatalf("%s/%s: %v", name, enc, err)
			}
			if len(b) > MaxContentBytes {
				t.Errorf("%s/%s: %d bytes", name, enc, len(b))
			}
			// The cut keeps most of the budget and ends in "…", on a rune
			// boundary.
			if len(b) < MaxContentBytes-200 {
				t.Errorf("%s/%s: only %d bytes used", name, enc, len(b))
			}
			var c textContent
			if err := json.Unmarshal(b, &c); err != nil || !utf8.ValidString(c.Body) {
				t.Fatalf("%s/%s: bad content: %v", name, enc, err)
			}
			if !strings.Contains(c.Body, "…\n\nhost-1.disk") || strings.Contains(c.Body, "�") {
				t.Errorf("%s/%s: body tail = %q", name, enc, c.Body[len(c.Body)-120:])
			}
		}
	}
}

func TestFitShortDetailUntouched(t *testing.T) {
	m := openMsg()
	b, err := fit(m, encodeText)
	if err != nil {
		t.Fatal(err)
	}
	var c textContent
	_ = json.Unmarshal(b, &c)
	if c.Body != full(m).plain {
		t.Fatalf("body = %q", c.Body)
	}
}

func TestFitUnvalidatedFields(t *testing.T) {
	// Fields far beyond protocol limits still fit: budgets cut them, and
	// the link is dropped if nothing else helps.
	m := openMsg()
	m.Title = strings.Repeat(`"`, 10000)
	m.SourceID = protocol.SourceID(strings.Repeat("&", 10000))
	m.RouteTags = []string{strings.Repeat("<", 10000)}
	m.Link = "https://example.com/" + strings.Repeat("&", linkBudget-30)
	m.Detail = strings.Repeat("&", 50000)
	b, err := fit(m, encodeEdit)
	if err != nil || len(b) > MaxContentBytes {
		t.Fatalf("fit = %d bytes, %v", len(b), err)
	}
}

func TestRenderInvalidUTF8(t *testing.T) {
	m := openMsg()
	m.Title = "bad \xff title"
	r := full(m)
	if !utf8.ValidString(r.plain) || !utf8.ValidString(r.html) {
		t.Fatal("invalid UTF-8 in rendering")
	}
}
