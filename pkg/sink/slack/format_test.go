package slack

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink/chat"
)

const firstSeen = 1764583200 // 2025-12-01 10:00 UTC

func openMsg() chat.Message {
	return chat.Message{
		State: chat.StateOpen, Severity: protocol.SeverityCritical,
		Title: "Disk full", Detail: "93% used", SourceID: "host-1.disk",
		RouteTags: []string{"ops", "db"}, Link: "https://example.com/x?a=1&b=2",
		FirstSeenAt: time.Unix(firstSeen, 0),
	}
}

func blocksJSON(t *testing.T, m chat.Message) string {
	t.Helper()
	b, err := json.Marshal(render(m).Blocks)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// elems returns the elements of the single section of the single block.
func elems(t *testing.T, r rendered) []element {
	t.Helper()
	if len(r.Blocks) != 1 || r.Blocks[0].Type != "rich_text" || len(r.Blocks[0].Elements) != 1 ||
		r.Blocks[0].Elements[0].Type != "rich_text_section" {
		t.Fatalf("block shape: %+v", r.Blocks)
	}
	return r.Blocks[0].Elements[0].Elements
}

func TestRenderOpen(t *testing.T) {
	r := render(openMsg())
	if want := "🔴 CRITICAL\nDisk full\n\n93% used\n\nhost-1.disk · #ops #db · since 2025-12-01 10:00 UTC"; r.Text != want {
		t.Errorf("text =\n%q\nwant\n%q", r.Text, want)
	}
	want := `[{"type":"rich_text","elements":[{"type":"rich_text_section","elements":[` +
		`{"type":"text","text":"🔴 CRITICAL","style":{"bold":true}},` +
		`{"type":"text","text":"\n"},` +
		`{"type":"text","text":"Disk full","style":{"bold":true}},` +
		`{"type":"text","text":"\n\n93% used\n\nhost-1.disk · #ops #db · since "},` +
		`{"type":"date","timestamp":1764583200,"format":"{date_short_pretty} at {time}","fallback":"2025-12-01 10:00 UTC"},` +
		`{"type":"text","text":" · "},` +
		`{"type":"link","text":"Open","url":"https://example.com/x?a=1\u0026b=2"}]}]}]`
	if got := blocksJSON(t, openMsg()); got != want {
		t.Errorf("blocks =\n%s\nwant\n%s", got, want)
	}
}

func TestRenderWithoutFooter(t *testing.T) {
	m := chat.Message{State: chat.StateOpen, Severity: protocol.SeverityWarn, Title: "t", Link: "https://e.com"}
	r := render(m)
	if r.Text != "🟡 WARN\nt" {
		t.Errorf("text = %q", r.Text)
	}
	es := elems(t, r)
	if n := len(es); n != 5 || es[3].Text != "\n\n" || es[4].Type != "link" || es[4].URL != "https://e.com" {
		t.Errorf("elements = %+v", es)
	}
	m.Link = ""
	if es := elems(t, render(m)); len(es) != 3 {
		t.Errorf("no footer: %+v", es)
	}
}

func TestRenderShortStates(t *testing.T) {
	m := openMsg()
	for st, label := range map[chat.State]string{chat.StateResolved: "✅ RESOLVED", chat.StateSuperseded: "↻ Moved to a newer message"} {
		m.State = st
		r := render(m)
		if want := label + "\nDisk full\nhost-1.disk"; r.Text != want {
			t.Errorf("%s text = %q, want %q", st, r.Text, want)
		}
		want := `[{"type":"rich_text","elements":[{"type":"rich_text_section","elements":[` +
			`{"type":"text","text":"` + label + `","style":{"bold":true}},{"type":"text","text":"\n"},` +
			`{"type":"text","text":"Disk full","style":{"strike":true}},{"type":"text","text":"\nhost-1.disk"}]}]}]`
		if got := blocksJSON(t, m); got != want {
			t.Errorf("%s blocks =\n%s\nwant\n%s", st, got, want)
		}
	}
	r := render(chat.TestMessage())
	if want := "🧪 TEST\n" + chat.TestTitle + "\n\n" + chat.TestDetail; r.Text != want {
		t.Errorf("test = %q, want %q", r.Text, want)
	}
}

// fallbackOK checks that s, the fallback text, holds no raw "<" or ">" and
// no "&" that is not an entity.
func fallbackOK(t *testing.T, s string) {
	t.Helper()
	if strings.ContainsAny(s, "<>") {
		t.Errorf("raw angle bracket in %q", s)
	}
	for rest := s; ; {
		i := strings.IndexByte(rest, '&')
		if i < 0 {
			break
		}
		tail := rest[i:]
		if !strings.HasPrefix(tail, "&amp;") && !strings.HasPrefix(tail, "&lt;") && !strings.HasPrefix(tail, "&gt;") {
			t.Errorf("raw & in %q", s)
		}
		rest = rest[i+1:]
	}
}

func TestRenderInjection(t *testing.T) {
	inject := []string{"<!channel>", "<@U1>", "*b*", "<https://evil|x>", "@here", "<!here>", "_i_ ~s~ `c`", "> quote", "&lt;"}
	all := strings.Join(inject, " ")
	m := openMsg()
	m.Title = all
	m.Detail = all
	m.SourceID = protocol.SourceID("src" + all)
	m.RouteTags = []string{"a_b", "<!here>"}
	m.Severity = "<!channel>*x*"
	r := render(m)

	// Fallback: escaped, nothing formed.
	fallbackOK(t, r.Text)
	if !strings.Contains(r.Text, "&lt;!channel&gt; &lt;@U1&gt; *b* &lt;https://evil|x&gt; @here") {
		t.Errorf("fallback = %q", r.Text)
	}
	if strings.ContainsRune(r.Text, '​') {
		t.Errorf("fallback holds a zero-width space")
	}
	// Blocks: literal text, in text elements only.
	es := elems(t, r)
	var texts []string
	for _, e := range es {
		switch e.Type {
		case "text":
			texts = append(texts, e.Text)
		case "date", "link":
			if e.Type == "link" && e.URL != m.Link {
				t.Errorf("link = %q", e.URL)
			}
		default:
			t.Errorf("unexpected element %+v", e)
		}
	}
	joined := strings.Join(texts, "")
	for _, s := range inject {
		if strings.Count(joined, s) < 2 { // title and detail at least
			t.Errorf("%q is not kept literally in the text elements: %q", s, joined)
		}
	}
	if es[0].Text != "⚪ <!CHANNEL>*X*" || es[0].Style == nil || !es[0].Style.Bold {
		t.Errorf("label = %+v", es[0])
	}
	if strings.ContainsRune(joined, '​') {
		t.Errorf("blocks hold a zero-width space")
	}
}

func TestRenderLinks(t *testing.T) {
	m := openMsg()
	m.Link = "https://e.com/a|b<c>d"
	es := elems(t, render(m))
	if l := es[len(es)-1]; l.Type != "link" || l.URL != m.Link || l.Text != chat.LinkText {
		t.Errorf("link = %+v", l)
	}
	m.Link = "https://e.com/" + strings.Repeat("a", linkBudget)
	for _, e := range elems(t, render(m)) {
		if e.Type == "link" {
			t.Errorf("an over-long link is kept")
		}
	}
	if strings.Contains(render(m).Text, "https://") {
		t.Errorf("the fallback text holds the link")
	}
}

func blockUnits(r rendered) int {
	n := 0
	for _, b := range r.Blocks {
		for _, s := range b.Elements {
			n += blockSize(s.Elements)
		}
	}
	return n
}

func TestRenderTruncationBoundary(t *testing.T) {
	m := openMsg()
	m.Detail = ""
	base := render(m)
	fitBlock := MaxTextLen - blockUnits(base) - 2
	fitText := MaxTextLen - units(base.Text) - 2
	if fitText <= fitBlock {
		t.Fatalf("expected the fallback (no link, no date format) to be shorter: %d %d", fitText, fitBlock)
	}
	m.Detail = strings.Repeat("é", fitBlock)
	r := render(m)
	if blockUnits(r) != MaxTextLen || strings.Contains(joinTexts(r), ellipsis) {
		t.Fatalf("exact fit: %d units", blockUnits(r))
	}
	m.Detail = strings.Repeat("é", fitBlock+1)
	r = render(m)
	if blockUnits(r) != MaxTextLen || !strings.Contains(joinTexts(r), ellipsis) {
		t.Fatalf("one over: %d units, ellipsis %t", blockUnits(r), strings.Contains(joinTexts(r), ellipsis))
	}
	if strings.Contains(r.Text, ellipsis) {
		t.Errorf("the fallback was cut although it fits")
	}
	// Escapes count in the fallback, not in the block.
	m.Detail = strings.Repeat("&<", 1500)
	r = render(m)
	if units(r.Text) > MaxTextLen || !strings.HasSuffix(strings.SplitN(r.Text, "\n\n", 3)[1], ellipsis) {
		t.Errorf("escaped fallback: %d units", units(r.Text))
	}
	fallbackOK(t, r.Text)
	if strings.Contains(joinTexts(r), ellipsis) {
		t.Errorf("block cut although 3000 units fit")
	}
}

func joinTexts(r rendered) string {
	var b strings.Builder
	for _, bl := range r.Blocks {
		for _, s := range bl.Elements {
			for _, e := range s.Elements {
				b.WriteString(e.Text)
			}
		}
	}
	return b.String()
}

func TestRenderTruncationAstral(t *testing.T) {
	m := openMsg()
	m.Detail = strings.Repeat("😀", 3000)
	r := render(m)
	for name, s := range map[string]string{"text": r.Text, "block": joinTexts(r)} {
		if !utf8.ValidString(s) || !strings.Contains(s, ellipsis) {
			t.Errorf("%s: cut text invalid or without ellipsis", name)
		}
	}
	if n := len(utf16.Encode([]rune(r.Text))); n > MaxTextLen || n < MaxTextLen-1 {
		t.Errorf("fallback: %d UTF-16 units", n)
	}
	if n := blockUnits(r); n > MaxTextLen || n < MaxTextLen-1 {
		t.Errorf("block: %d UTF-16 units", n)
	}
	// The footer survives the cut.
	es := elems(t, r)
	if es[len(es)-1].Type != "link" || es[len(es)-3].Type != "date" {
		t.Errorf("footer lost: %+v", es[len(es)-3:])
	}
	if !strings.HasSuffix(r.Text, "since 2025-12-01 10:00 UTC") {
		t.Errorf("fallback footer lost")
	}
}

func TestRenderHugeFieldsStayInLimit(t *testing.T) {
	m := openMsg()
	m.Title = strings.Repeat("<", 5000)
	m.SourceID = protocol.SourceID(strings.Repeat("&", 5000))
	m.RouteTags = []string{strings.Repeat("_", 5000)}
	m.Severity = protocol.Severity(strings.Repeat("😀", 500))
	m.Detail = strings.Repeat("x", 5000)
	for _, st := range []chat.State{chat.StateOpen, chat.StateResolved} {
		m.State = st
		r := render(m)
		if units(r.Text) > MaxTextLen || !utf8.ValidString(r.Text) || blockUnits(r) > MaxTextLen {
			t.Errorf("%s: text %d, block %d units", st, units(r.Text), blockUnits(r))
		}
		for _, e := range elems(t, r) {
			if e.Type == "text" && e.Text == "" {
				t.Errorf("%s: empty text element", st)
			}
		}
	}
}

func TestTrunc(t *testing.T) {
	if got := trunc("a\xffb", 10, blockCost); got != "a�b" {
		t.Errorf("trunc = %q", got)
	}
	if got := trunc("abcdef", 3, blockCost); got != "ab"+ellipsis {
		t.Errorf("trunc = %q", got)
	}
	// An escape counts whole in the fallback measure.
	if got := trunc("a&b", 5, textCost); got != "a"+ellipsis {
		t.Errorf("trunc = %q", got)
	}
	// A surrogate pair is never split.
	if got := trunc("😀😀", 3, blockCost); got != "😀"+ellipsis {
		t.Errorf("trunc = %q", got)
	}
	if got := trunc("abc", 0, blockCost); got != "" {
		t.Errorf("trunc = %q", got)
	}
}
