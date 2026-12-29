package discord

import (
	"strings"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink/chat"
)

func openMsg() chat.Message {
	return chat.Message{
		State: chat.StateOpen, Severity: protocol.SeverityCritical,
		Title: "Disk full", Detail: "93% used", SourceID: "host-1.disk",
		RouteTags: []string{"ops", "db"}, Link: "https://example.com/x",
		FirstSeenAt: time.Unix(1764583200, 0),
	}
}

func TestRenderOpen(t *testing.T) {
	got := render(openMsg())
	want := "**🔴 CRITICAL**\n**Disk full**\n\n93% used\n\nhost\\-1.disk · \\#ops \\#db · since <t:1764583200:f> · [Open](https://example.com/x)"
	if got != want {
		t.Fatalf("render =\n%q\nwant\n%q", got, want)
	}
}

func TestRenderShortStates(t *testing.T) {
	m := openMsg()
	m.State = chat.StateResolved
	if got, want := render(m), "**✅ RESOLVED**\n~~Disk full~~\nhost\\-1.disk"; got != want {
		t.Errorf("resolved = %q, want %q", got, want)
	}
	m.State = chat.StateSuperseded
	if got, want := render(m), "**↻ Moved to a newer message**\n~~Disk full~~\nhost\\-1.disk"; got != want {
		t.Errorf("superseded = %q, want %q", got, want)
	}
	if got, want := render(chat.TestMessage()), "**🧪 TEST**\n**"+chat.TestTitle+"**\n\n"+chat.TestDetail; got != want {
		t.Errorf("test = %q, want %q", got, want)
	}
}

func TestRenderEscapesMentionsAndMarkdown(t *testing.T) {
	m := openMsg()
	m.Title = "@everyone <@123> <@&9> <#5> @here **x** `c` ||s|| [a](https://evil) <t:1:R> :smile:"
	m.Detail = "# head\n> quote\n-# sub\n~~s~~ __u__ \\"
	m.FirstSeenAt = time.Time{} // no timestamp tag: every "<" is dynamic
	got := render(m)
	// Strip the fixed markup (the bold label and title); everything left
	// is dynamic and must have every special character escaped.
	dynamic := strings.Replace(strings.Replace(got, "**🔴 CRITICAL**\n**", "", 1), "**\n\n", "\n\n", 1)
	dynamic = strings.TrimSuffix(dynamic, " · [Open](https://example.com/x)")
	for i := 0; i < len(dynamic); i++ {
		c := dynamic[i]
		if c == '\\' {
			if i+1 >= len(dynamic) || !strings.ContainsRune(markdownSpecial, rune(dynamic[i+1])) {
				t.Errorf("stray backslash at %d in %q", i, dynamic)
			}
			i++ // skip the escaped character
			continue
		}
		if strings.ContainsRune(markdownSpecial, rune(c)) {
			t.Errorf("unescaped %q at %d in %q", c, i, dynamic)
		}
	}
	for _, esc := range []string{`\@everyone`, `\<\@123\>`, `\@here`, `\*\*x\*\*`, `\# head`, `\> quote`, `\-\# sub`, `\\`, `\:smile\:`} {
		if !strings.Contains(got, esc) {
			t.Errorf("content lacks %q:\n%s", esc, got)
		}
	}
}

func TestRenderTruncationBoundary(t *testing.T) {
	m := openMsg()
	m.Detail = ""
	base := units(render(m))
	fit := MaxContentLen - base - 2 // one more "\n\n" around the detail

	m.Detail = strings.Repeat("é", fit) // multi-byte, one UTF-16 unit each
	got := render(m)
	if n := utf16Len(got); n != MaxContentLen || strings.Contains(got, ellipsis) {
		t.Fatalf("exact fit: %d UTF-16 units, ellipsis %t", n, strings.Contains(got, ellipsis))
	}
	m.Detail += "é"
	got = render(m)
	if n := utf16Len(got); n > MaxContentLen || !strings.Contains(got, ellipsis) {
		t.Fatalf("one over: %d UTF-16 units, ellipsis %t", n, strings.Contains(got, ellipsis))
	}
	// Escaped characters count twice and are never split from their
	// backslash.
	m.Detail = strings.Repeat("*", 5000)
	got = render(m)
	if n := utf16Len(got); n > MaxContentLen {
		t.Fatalf("escaped detail: %d UTF-16 units", n)
	}
	detail := got[strings.Index(got, "\n\n")+2 : strings.LastIndex(got, "\n\n")]
	if !strings.HasSuffix(detail, `\*`+ellipsis) {
		t.Fatalf("escaped detail split an escape: ...%q", detail[len(detail)-10:])
	}
}

// Discord rejects content by its UTF-16 length: an emoji outside the Basic
// Multilingual Plane is one code point but two units. A detail of such
// emoji that fits by code points must still be cut to fit by units.
func TestRenderTruncationAstral(t *testing.T) {
	m := openMsg()
	m.Detail = ""
	fit := MaxContentLen - utf16Len(render(m)) - 2

	m.Detail = strings.Repeat("🔥", fit/2) // exactly fits by units
	got := render(m)
	if n := utf16Len(got); n > MaxContentLen || strings.Contains(got, ellipsis) {
		t.Fatalf("exact fit: %d UTF-16 units, ellipsis %t", n, strings.Contains(got, ellipsis))
	}
	m.Detail = strings.Repeat("🔥", fit) // fits by code points, not by units
	got = render(m)
	if n := utf16Len(got); n > MaxContentLen || !strings.Contains(got, ellipsis) {
		t.Fatalf("astral detail: %d UTF-16 units (%d code points), ellipsis %t",
			n, utf8.RuneCountInString(got), strings.Contains(got, ellipsis))
	}
	if !utf8.ValidString(got) {
		t.Fatal("cut inside a rune")
	}
	if strings.Contains(got, `\🔥`) {
		t.Fatal("an unescaped character was given a backslash")
	}
}

// utf16Len is the reference UTF-16 length, independent of units.
func utf16Len(s string) int { return len(utf16.Encode([]rune(s))) }

func TestRenderUnvalidatedInputFits(t *testing.T) {
	m := openMsg()
	m.Title = strings.Repeat("_", 5000)
	m.SourceID = protocol.SourceID(strings.Repeat("-", 5000))
	m.RouteTags = []string{strings.Repeat("#", 5000)}
	m.Severity = protocol.Severity(strings.Repeat("x", 500))
	m.Detail = strings.Repeat("d", 5000)
	m.Link = "https://example.com/" + strings.Repeat("a", 3000)
	got := render(m)
	if n := utf16Len(got); n > MaxContentLen {
		t.Fatalf("render = %d UTF-16 units", n)
	}
	if strings.Contains(got, "[Open]") {
		t.Error("a link over the budget was rendered")
	}
	if !utf8.ValidString(render(chat.Message{State: chat.StateOpen, Title: "a\xffb"})) {
		t.Error("invalid UTF-8 passed through")
	}
}

func TestLinkCannotBreakOut(t *testing.T) {
	m := openMsg()
	m.Link = "https://example.com/a) [x](https://evil.example/<y>\\"
	got := render(m)
	want := "[Open](https://example.com/a%29%20%5Bx%5D%28https://evil.example/%3Cy%3E%5C)"
	if !strings.HasSuffix(got, want) {
		t.Fatalf("link = %q, want suffix %q", got, want)
	}
}
