package slack

import (
	"strings"
	"time"
	"unicode/utf16"

	"github.com/zeroaggro/zeroaggro/pkg/sink/chat"
)

// MaxTextLen is the limit, in UTF-16 code units, of a message's fallback
// text and, separately, of the characters in its rich_text block.
//
// chat.update refuses text over 4000 characters (msg_too_long); Slack does
// not say how it counts, and UTF-16 code units of the text as sent
// (entities included) are never fewer than any other count. The Block Kit
// reference documents no length limit for rich_text or its elements, so the
// block is held to the same budget: the text of every element, the link's
// URL and text, and the date's format and fallback together.
const MaxTextLen = 4000

// Per-field budgets in UTF-16 code units (of escaped text in the fallback).
// A protocol-valid value never reaches the first three (title: 200 runes,
// at most 5 units each when escaped; source ID: 128 ASCII bytes; tags: 8 ×
// "#" + 32 bytes + space); they bound unvalidated input so the detail
// budget can never go negative. A link longer than linkBudget is left out
// rather than cut, which would break it.
const (
	labelBudget  = 64
	titleBudget  = 1100
	sourceBudget = 700
	tagsBudget   = 900
	linkBudget   = 500
)

const (
	ellipsis = "…"
	// sep joins the footer's parts.
	sep = " · "
	// dateFormat is the date element's format: every reader sees the time in
	// their own time zone ("Dec 1st, 2026 at 10:00 AM").
	dateFormat = "{date_short_pretty} at {time}"
)

// rendered is a message as sent: the rich_text blocks Slack shows, and the
// plain fallback text it shows in notifications and in clients without
// block support.
type rendered struct {
	Text   string
	Blocks []richText
}

// richText is a rich_text block with one rich_text_section.
type richText struct {
	Type     string    `json:"type"` // "rich_text"
	Elements []section `json:"elements"`
}

// section is a rich_text_section.
type section struct {
	Type     string    `json:"type"` // "rich_text_section"
	Elements []element `json:"elements"`
}

// element is a rich_text_section's text, link or date element. Slack shows
// a text element's text literally: it parses no mrkdwn, mentions, links or
// entities in it.
type element struct {
	Type string `json:"type"` // "text", "link" or "date"
	// Text is a text element's text, or a link's visible text.
	Text string `json:"text,omitempty"`
	// URL is a link's target.
	URL string `json:"url,omitempty"`
	// Timestamp, Format and Fallback make up a date element.
	Timestamp int64  `json:"timestamp,omitempty"`
	Format    string `json:"format,omitempty"`
	Fallback  string `json:"fallback,omitempty"`
	Style     *style `json:"style,omitempty"`
}

// style is a text element's style.
type style struct {
	Bold   bool `json:"bold,omitempty"`
	Strike bool `json:"strike,omitempty"`
}

var (
	bold   = &style{Bold: true}
	strike = &style{Strike: true}
)

// size is e's share of the block budget (see MaxTextLen).
func (e element) size() int {
	return units(e.Text) + units(e.URL) + units(e.Format) + units(e.Fallback)
}

// card is a Message cut to its per-field budgets in one measure (see
// cost): the fallback and the block each cut their own copy.
type card struct {
	short                bool
	label, title, detail string
	// footer: source ID, route tags ("" if none), first-seen time (zero if
	// none), link ("" if none or over linkBudget).
	source, tags string
	since        time.Time
	link         string
}

// cost is what one rune of dynamic text costs in a measure.
type cost func(rune) int

// blockCost: a block's text is sent as is.
func blockCost(r rune) int { return runeUnits(r) }

// textCost: the fallback text is escaped (escape).
func textCost(r rune) int {
	switch r {
	case '&':
		return len("&amp;")
	case '<', '>':
		return len("&lt;")
	}
	return runeUnits(r)
}

// render renders m as rich_text blocks and the fallback text, each within
// MaxTextLen; the detail is cut first.
func render(m chat.Message) rendered {
	return rendered{Text: renderText(m), Blocks: renderBlocks(m)}
}

// cardOf cuts every field of m but the detail to its budget in measure c.
func cardOf(m chat.Message, c cost) card {
	k := card{
		short:  m.State.Short(),
		label:  trunc(m.Label(), labelBudget, c),
		title:  trunc(m.Title, titleBudget, c),
		source: trunc(string(m.SourceID), sourceBudget, c),
	}
	if k.short {
		return k
	}
	if len(m.RouteTags) > 0 {
		tags := make([]string, len(m.RouteTags))
		for i, t := range m.RouteTags {
			tags[i] = "#" + t
		}
		k.tags = trunc(strings.Join(tags, " "), tagsBudget, c)
	}
	if !m.FirstSeenAt.IsZero() && m.FirstSeenAt.Unix() > 0 {
		k.since = m.FirstSeenAt
	}
	if l := strings.ToValidUTF8(m.Link, ""); l != "" && units(l) <= linkBudget {
		k.link = l
	}
	return k
}

// fitDetail sets k's detail to detail, cut so that size(k) stays within
// MaxTextLen. size must grow by exactly 2 (the "\n\n" in front) plus the
// detail's cost when a detail is set.
func fitDetail(k card, detail string, c cost, size func(card) int) card {
	k.detail = ""
	if k.short || detail == "" {
		return k
	}
	if budget := MaxTextLen - size(k) - 2; budget > 0 {
		k.detail = trunc(detail, budget, c)
	}
	return k
}

// utcTime is the absolute time of the fallback text and the date element's
// fallback.
func utcTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }

// renderText renders the fallback text: the card as plain text, "&", "<"
// and ">" escaped (Slack's only escapes, so no <!channel>, <@U…> or
// <url|text> can form), no markup and no link. It is what notifications
// and clients without block support show.
func renderText(m chat.Message) string {
	k := fitDetail(cardOf(m, textCost), m.Detail, textCost, func(k card) int { return units(cardText(k)) })
	return cardText(k)
}

func cardText(k card) string {
	var b strings.Builder
	b.WriteString(escape(k.label) + "\n" + escape(k.title))
	if k.short {
		if k.source != "" {
			b.WriteString("\n" + escape(k.source))
		}
		return b.String()
	}
	if k.detail != "" {
		b.WriteString("\n\n" + escape(k.detail))
	}
	var foot []string
	if k.source != "" {
		foot = append(foot, escape(k.source))
	}
	if k.tags != "" {
		foot = append(foot, escape(k.tags))
	}
	if !k.since.IsZero() {
		foot = append(foot, chat.SinceText+" "+utcTime(k.since))
	}
	if len(foot) > 0 {
		b.WriteString("\n\n" + strings.Join(foot, sep))
	}
	return b.String()
}

// renderBlocks renders the card as one rich_text block: the label and the
// title in bold (the title struck through on a short card), the detail,
// and a footer with the source ID, route tags, a date element for the
// first-seen time, and an "Open" link element.
func renderBlocks(m chat.Message) []richText {
	k := fitDetail(cardOf(m, blockCost), m.Detail, blockCost, func(k card) int { return blockSize(cardElements(k)) })
	return []richText{{Type: "rich_text", Elements: []section{{Type: "rich_text_section", Elements: cardElements(k)}}}}
}

func blockSize(es []element) int {
	n := 0
	for _, e := range es {
		n += e.size()
	}
	return n
}

func cardElements(k card) []element {
	var es []element
	text := func(s string, st *style) {
		if s == "" {
			return // Slack refuses an empty text element.
		}
		// Merge plain text into a plain predecessor, so separators do not
		// become elements of their own.
		if n := len(es); st == nil && n > 0 && es[n-1].Type == "text" && es[n-1].Style == nil {
			es[n-1].Text += s
			return
		}
		es = append(es, element{Type: "text", Text: s, Style: st})
	}
	titleStyle := bold
	if k.short {
		titleStyle = strike
	}
	text(k.label, bold)
	text("\n", nil)
	text(k.title, titleStyle)
	if k.short {
		if k.source != "" {
			text("\n"+k.source, nil)
		}
		return es
	}
	if k.detail != "" {
		text("\n\n"+k.detail, nil)
	}
	var foot []string
	if k.source != "" {
		foot = append(foot, k.source)
	}
	if k.tags != "" {
		foot = append(foot, k.tags)
	}
	if len(foot) == 0 && k.since.IsZero() && k.link == "" {
		return es
	}
	text("\n\n"+strings.Join(foot, sep), nil)
	if !k.since.IsZero() {
		if len(foot) > 0 {
			text(sep, nil)
		}
		text(chat.SinceText+" ", nil)
		es = append(es, element{Type: "date", Timestamp: k.since.Unix(), Format: dateFormat, Fallback: utcTime(k.since)})
	}
	if k.link != "" {
		if len(foot) > 0 || !k.since.IsZero() {
			text(sep, nil)
		}
		es = append(es, element{Type: "link", URL: k.link, Text: chat.LinkText})
	}
	return es
}

// trunc returns s if it costs at most budget in measure c; otherwise s cut
// at a rune boundary, plus "…", so that it fits ("" if not even "…" fits).
// Invalid UTF-8 is replaced with U+FFFD.
func trunc(s string, budget int, c cost) string {
	s = strings.ToValidUTF8(s, "�")
	total := 0
	for _, r := range s {
		total += c(r)
	}
	if total <= budget {
		return s
	}
	limit := budget - units(ellipsis)
	if limit < 0 {
		return ""
	}
	used := 0
	for i, r := range s {
		if used+c(r) > limit {
			return s[:i] + ellipsis
		}
		used += c(r)
	}
	return s + ellipsis // unreachable: total > budget
}

// escaper escapes "&", "<" and ">", Slack's only escapes in text.
var escaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

func escape(s string) string { return escaper.Replace(s) }

// runeUnits is r's length in UTF-16 code units.
func runeUnits(r rune) int {
	if l := utf16.RuneLen(r); l > 0 {
		return l
	}
	return 1
}

// units is s's length in UTF-16 code units, the measure of MaxTextLen.
func units(s string) int {
	n := 0
	for _, r := range s {
		n += runeUnits(r)
	}
	return n
}
