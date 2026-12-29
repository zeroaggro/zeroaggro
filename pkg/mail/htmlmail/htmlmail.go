// Package htmlmail renders the HTML part of ZeroAggro's mails: the account
// mails of the cloud and the email sink's alert mails share one layout
// (docs/mockups/zeroaggro-emails.html, issue #215).
//
// A caller describes a mail as a Doc of typed Blocks and Spans and gets the
// complete text/html document from Render. The layout is one html/template,
// so every string a caller passes (a project name, an issue title, a link)
// is escaped for the context it lands in; there is no way to pass markup.
//
// The rendered document is email-safe and self-contained:
//
//   - one 560px column of role="presentation" tables, every colour and font
//     inline (the light scheme), plus one <style> block that only adds the
//     dark scheme and small-screen tweaks, so a client that drops it still
//     shows the complete light mail;
//   - no images, SVG, web fonts, scripts, stylesheets or HTML comments: the
//     only URLs in it are the links a caller passes;
//   - a link whose URL is not an absolute http or https URL with a host
//     (SafeURL) never becomes an href: a Link span shows its label as text,
//     a Button is left out, a URLBox shows the URL as text.
//
// The plain-text part stays the caller's: it carries the same facts and
// links, and Render never derives one from the other.
package htmlmail

import (
	_ "embed"
	"html/template"
	"net/url"
	"strings"
)

// Span is a run of text inside a paragraph, a note or a fact's value.
// Build one with Text, Bold, Mono, Chip or Link.
type Span struct {
	text  string
	url   string
	style spanStyle
}

type spanStyle string

const (
	stylePlain spanStyle = ""
	styleBold  spanStyle = "bold"
	styleMono  spanStyle = "mono"
	styleChip  spanStyle = "chip"
)

// Text is plain text.
func Text(s string) Span { return Span{text: s} }

// Bold is emphasized text in the ink colour.
func Bold(s string) Span { return Span{text: s, style: styleBold} }

// Mono is text in the monospace font (an ID, a source).
func Mono(s string) Span { return Span{text: s, style: styleMono} }

// Chip is a short label in a small box (a route tag).
func Chip(s string) Span { return Span{text: s, style: styleChip} }

// Link is label linking to rawURL. A rawURL SafeURL refuses renders as the
// label alone, without a link.
func Link(rawURL, label string) Span { return Span{text: label, url: rawURL} }

// Line is a run of spans: a paragraph's content or one footer line.
type Line []Span

// Tone is the colour set of an alert's status strip and issue bar.
type Tone string

// Tones.
const (
	ToneCritical Tone = "crit"
	ToneWarn     Tone = "warn"
	ToneInfo     Tone = "info"
	ToneOK       Tone = "ok"
	ToneNeutral  Tone = "neutral"
)

// Strip is the status strip on top of an alert mail's card: a solid pill
// (e.g. "CRITICAL"), a bold lead and an optional tail.
type Strip struct {
	Tone Tone
	Pill string
	Lead string
	Tail string
}

// Fact is one row of a Facts table.
type Fact struct {
	Label string
	Value Line
}

// Row is a Fact.
func Row(label string, value ...Span) Fact { return Fact{Label: label, Value: value} }

// Block is one element of a mail's card, top to bottom. Build one with the
// constructors below; the zero Block renders nothing.
type Block struct {
	kind  string
	text  string
	url   string
	spans Line
	rows  []Fact
	lines []string
	tone  Tone
	quiet bool
	warn  bool
	top   int
}

// Kicker is the small monospace line above a heading ("Account notice").
func Kicker(s string) Block { return Block{kind: "kicker", text: s} }

// Heading is the mail's heading.
func Heading(s string) Block { return Block{kind: "heading", text: s} }

// Para is a body paragraph.
func Para(spans ...Span) Block { return Block{kind: "para", spans: spans, top: 12} }

// Small is a paragraph of muted small print.
func Small(spans ...Span) Block { return Block{kind: "small", spans: spans, top: 12} }

// Button is the mail's one solid button, linking to rawURL; it renders
// nothing if SafeURL refuses rawURL. Follow it with a URLBox of the same
// link.
func Button(label, rawURL string) Block { return Block{kind: "button", text: label, url: rawURL} }

// QuietButton is an outline Button, for a mail that asks for nothing.
func QuietButton(label, rawURL string) Block {
	return Block{kind: "button", text: label, url: rawURL, quiet: true}
}

// URLBox is a muted lead line and rawURL in a box, as a link to copy. A
// rawURL SafeURL refuses shows as text.
func URLBox(lead, rawURL string) Block {
	return Block{kind: "box", spans: Line{Text(lead)}, text: rawURL, url: rawURL, top: 18}
}

// CodeBox is s in a box, to copy (a token).
func CodeBox(s string) Block { return Block{kind: "box", text: s} }

// Facts is a ruled table of label/value rows.
func Facts(rows ...Fact) Block { return Block{kind: "facts", rows: rows, top: 20} }

// Note is the callout box with a grey rule ("if this was not you").
func Note(spans ...Span) Block { return Block{kind: "note", spans: spans} }

// WarnNote is a Note with an amber rule: it asks the reader to act.
func WarnNote(spans ...Span) Block { return Block{kind: "note", spans: spans, warn: true} }

// Rule is a hairline across the card.
func Rule() Block { return Block{kind: "rule"} }

// Issue is an alert's title with the tone's bar beside it and detail
// below, one line per "\n" of detail (empty: no detail).
func Issue(tone Tone, title, detail string) Block {
	var lines []string
	if detail != "" {
		lines = strings.Split(detail, "\n")
	}
	return Block{kind: "issue", text: title, lines: lines, tone: tone}
}

// Top sets the space above a Para, Small, Facts or URLBox in pixels (their
// defaults: 12, 12, 20, 18).
func (b Block) Top(px int) Block {
	b.top = max(px, 0)
	return b
}

// Doc is one mail's HTML part.
type Doc struct {
	// Title is the document title, usually the subject.
	Title string
	// Preheader is the hidden line inbox lists show after the subject.
	Preheader string
	// Strip, if set, tops the card (alert mails).
	Strip *Strip
	// Blocks fill the card.
	Blocks []Block
	// Footer lines go below the card, muted.
	Footer []Line
}

// SafeURL returns rawURL and true if it is an absolute http or https URL
// with a host name, the only links a mail carries, and "" and false
// otherwise (javascript:, data:, relative and malformed URLs, and a port
// without a host such as "https://:443/").
func SafeURL(rawURL string) (string, bool) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" || u.Opaque != "" {
		return "", false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return rawURL, true
	}
	return "", false
}

//go:embed layout.html
var layoutSource string

// Light-scheme colours, written inline (the <style> block holds the dark
// ones). Shared with the mockup's swatches.
//
// Clients that ignore the dark <style> and auto-invert light colours
// (Gmail, Outlook, forced-dark clients) leave dark inline colours as they
// are, so nothing that must stay visible is drawn in ink on the card: the
// primary button is ok green with a white label, and the brand ring, the
// note bar and the quiet button's outline are slate, which reads on both
// the light card and its inverted dark one.
const (
	font    = "-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,Helvetica,Arial,sans-serif"
	mono    = "ui-monospace,SFMono-Regular,Menlo,Consolas,'Liberation Mono',monospace"
	bg      = "#f1f2f4"
	card    = "#ffffff"
	line    = "#e3e5e8"
	ink     = "#14171a"
	text    = "#525a62"
	muted   = "#5f676f"
	box     = "#f6f7f8"
	slate   = "#6e7781"
	btn     = "#0f7347"
	ok      = "#168a58"
	warnBar = "#a86400"
)

// layout is parsed once. The colours and fonts are constants spliced into
// the template source before parsing, so html/template sees them as
// literal template text; only caller data is ever interpolated. "\r\n"
// becomes "\n", so the output is the same whatever line endings the
// checkout gave layout.html.
var layout = parseLayout(layoutSource)

func parseLayout(src string) *template.Template {
	return template.Must(template.New("htmlmail").Parse(strings.NewReplacer(
		"\r\n", "\n", "%FONT%", font, "%MONO%", mono, "%BG%", bg, "%CARD%", card, "%LINE%", line,
		"%INK%", ink, "%TEXT%", text, "%MUTED%", muted, "%BOX%", box, "%SLATE%", slate,
		"%BTN%", btn, "%OK%", ok, "%WARNBAR%", warnBar,
	).Replace(src)))
}

// palette is a tone's colours: Solid the pill (white text), Tint and Edge
// the strip, Text the strip's text, Bar the issue bar.
type palette struct{ Solid, Tint, Edge, Text, Bar string }

var palettes = map[Tone]palette{
	ToneCritical: {Solid: "#cf3a3a", Tint: "#fdf1f1", Edge: "#f5d6d6", Text: "#a82929", Bar: "#cf3a3a"},
	ToneWarn:     {Solid: "#a86400", Tint: "#fdf5e7", Edge: "#f1dfbd", Text: "#854f00", Bar: "#a86400"},
	ToneInfo:     {Solid: "#2b66c4", Tint: "#eef4fd", Edge: "#d3e2f8", Text: "#1f4f9c", Bar: "#2b66c4"},
	ToneOK:       {Solid: "#0f7347", Tint: "#ecf7f1", Edge: "#cce8da", Text: "#0d6b42", Bar: "#168a58"},
	ToneNeutral:  {Solid: "#525a62", Tint: "#f6f7f8", Edge: "#e3e5e8", Text: "#525a62", Bar: "#868e95"},
}

// tone returns t if it is a known tone, else ToneNeutral, so a class name
// or colour is always one of the template's own.
func tone(t Tone) Tone {
	if _, ok := palettes[t]; ok {
		return t
	}
	return ToneNeutral
}

// The template's view of a Doc: exported fields, URLs already checked.
type (
	docView struct {
		Title, Preheader string
		Strip            *stripView
		Blocks           []blockView
		Footer           [][]spanView
	}
	stripView struct {
		Tone             Tone
		Pal              palette
		Pill, Lead, Tail string
	}
	spanView struct {
		Text, URL string
		Style     spanStyle
	}
	rowView struct {
		Label string
		Value []spanView
		Last  bool
	}
	blockView struct {
		Kind, Text, URL string
		Spans           []spanView
		Rows            []rowView
		Lines           []string
		Tone            Tone
		Pal             palette
		Quiet, Warn     bool
		Top             int
	}
)

func safe(rawURL string) string {
	u, _ := SafeURL(rawURL)
	return u
}

func spans(l Line) []spanView {
	out := make([]spanView, len(l))
	for i, s := range l {
		out[i] = spanView{Text: s.text, URL: safe(s.url), Style: s.style}
	}
	return out
}

func view(d Doc) docView {
	v := docView{Title: d.Title, Preheader: d.Preheader}
	if d.Strip != nil {
		t := tone(d.Strip.Tone)
		v.Strip = &stripView{Tone: t, Pal: palettes[t], Pill: d.Strip.Pill, Lead: d.Strip.Lead, Tail: d.Strip.Tail}
	}
	for _, b := range d.Blocks {
		if b.kind == "" {
			continue
		}
		t := tone(b.tone)
		bv := blockView{Kind: b.kind, Text: b.text, URL: safe(b.url), Spans: spans(b.spans), Lines: b.lines,
			Tone: t, Pal: palettes[t], Quiet: b.quiet, Warn: b.warn, Top: b.top}
		for i, r := range b.rows {
			bv.Rows = append(bv.Rows, rowView{Label: r.Label, Value: spans(r.Value), Last: i == len(b.rows)-1})
		}
		v.Blocks = append(v.Blocks, bv)
	}
	for _, l := range d.Footer {
		v.Footer = append(v.Footer, spans(l))
	}
	return v
}

// Render returns d as a complete HTML document for a mail's text/html
// part (mail.Message.HTML). Rendering fails only on a bug in the layout,
// which the package's tests cover; Render then returns "", and the mail
// goes out as plain text alone.
func Render(d Doc) string {
	var b strings.Builder
	if err := layout.ExecuteTemplate(&b, "mail", view(d)); err != nil {
		return ""
	}
	return b.String()
}
