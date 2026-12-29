package discord

import (
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/zeroaggro/zeroaggro/pkg/sink/chat"
)

// MaxContentLen is Discord's message content limit in characters. Discord
// documents "characters" but rejects content by its UTF-16 length (an emoji
// outside the Basic Multilingual Plane counts twice), so this package counts
// UTF-16 code units, which is safe under either rule.
const MaxContentLen = 2000

// Per-field budgets in UTF-16 code units of escaped text. A protocol-valid
// value never reaches the first three (title: 200 runes, at most 2 each when
// escaped; source ID: 128 ASCII bytes; tags: 8 × "#" + 32 bytes + space);
// they bound unvalidated input so the detail budget can never go negative.
// A link longer than linkBudget is left out rather than cut, which would
// break it.
const (
	labelBudget  = 64
	titleBudget  = 450
	sourceBudget = 300
	tagsBudget   = 600
	linkBudget   = 500
)

const ellipsis = "…"

// markdownSpecial are the characters escaped with a backslash in every
// dynamic value: Discord markdown (bold, italics, underline, strike,
// spoilers, code, quotes, headings, lists, masked links), "@" and "<" so
// that no mention, channel link or timestamp can form. Discord lets a
// backslash escape any ASCII punctuation, so escaping more than needed is
// harmless.
const markdownSpecial = "\\*_~`|>#-[]()<@:"

// render renders m as Discord message content of at most MaxContentLen
// UTF-16 code units.
func render(m chat.Message) string {
	if m.State.Short() {
		return renderShort(m)
	}
	head := "**" + escapeTrunc(m.Label(), labelBudget) + "**\n**" + escapeTrunc(m.Title, titleBudget) + "**"
	foot := footer(m)
	link := ""
	if m.Link != "" {
		if l := linkLine(m.Link); units(l) <= linkBudget {
			link = l
		}
	}
	var b strings.Builder
	b.WriteString(head)
	// Two "\n\n" separators around the detail.
	budget := MaxContentLen - units(head) - units(foot) - units(link) - 4
	if m.Detail != "" && budget > 0 {
		b.WriteString("\n\n")
		b.WriteString(escapeTrunc(m.Detail, budget))
	}
	if foot != "" || link != "" {
		b.WriteString("\n\n")
		b.WriteString(foot)
		b.WriteString(link)
	}
	return b.String()
}

// renderShort renders the fallback card of a message whose delete was
// refused: the label, the title struck through, the source.
func renderShort(m chat.Message) string {
	s := "**" + escapeTrunc(m.Label(), labelBudget) + "**\n~~" + escapeTrunc(m.Title, titleBudget) + "~~"
	if m.SourceID != "" {
		s += "\n" + escapeTrunc(string(m.SourceID), sourceBudget)
	}
	return s
}

// footer renders the source ID, route tags and first-seen time (without
// the link). The time is a Discord timestamp tag in the short date-time
// style (":f", "since 13 December 2026 08:05"), which every reader sees in
// their own time zone.
func footer(m chat.Message) string {
	var parts []string
	if m.SourceID != "" {
		parts = append(parts, escapeTrunc(string(m.SourceID), sourceBudget))
	}
	if len(m.RouteTags) > 0 {
		tags := make([]string, len(m.RouteTags))
		for i, t := range m.RouteTags {
			tags[i] = "#" + t
		}
		parts = append(parts, escapeTrunc(strings.Join(tags, " "), tagsBudget))
	}
	if !m.FirstSeenAt.IsZero() && m.FirstSeenAt.Unix() > 0 {
		parts = append(parts, chat.SinceText+" <t:"+strconv.FormatInt(m.FirstSeenAt.Unix(), 10)+":f>")
	}
	return strings.Join(parts, " · ")
}

// linkLine renders the issue's link as a masked link. The URL's characters
// that could end the link target or start markup are percent-encoded,
// which keeps it the same URL. Embeds are suppressed (flag), so no preview
// is shown.
func linkLine(u string) string {
	return " · [" + chat.LinkText + "](" + linkEscaper.Replace(strings.ToValidUTF8(u, "")) + ")"
}

var linkEscaper = strings.NewReplacer(
	"(", "%28", ")", "%29", "<", "%3C", ">", "%3E", " ", "%20",
	"[", "%5B", "]", "%5D", "\\", "%5C", "\n", "", "\r", "", "\t", "",
)

// escapeTrunc escapes s for Discord markdown and, if the result exceeds
// budget UTF-16 code units, cuts s at a rune boundary and appends "…" so the
// escaped result fits. Invalid UTF-8 is replaced with U+FFFD.
func escapeTrunc(s string, budget int) string {
	s = strings.ToValidUTF8(s, "�")
	full := escape(s)
	if units(full) <= budget {
		return full
	}
	limit := budget - units(ellipsis)
	var b strings.Builder
	used := 0
	for _, r := range s {
		n := utf16.RuneLen(r)
		if n < 1 { // invalid runes were replaced above; never count 0
			n = 1
		}
		escaped := strings.ContainsRune(markdownSpecial, r)
		if escaped {
			n++
		}
		if used+n > limit {
			break
		}
		if escaped {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
		used += n
	}
	if limit >= 0 {
		b.WriteString(ellipsis)
	}
	return b.String()
}

// escape backslash-escapes every markdownSpecial character of s.
func escape(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if strings.ContainsRune(markdownSpecial, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// units is s's length in UTF-16 code units, the measure of Discord's
// limit.
func units(s string) int {
	n := 0
	for _, r := range s {
		if l := utf16.RuneLen(r); l > 0 {
			n += l
		} else {
			n++
		}
	}
	return n
}
