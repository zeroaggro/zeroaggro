package telegram

import (
	"html"
	"net/url"
	"strings"
	"unicode/utf16"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// MaxMessageLen is Telegram's message text limit in UTF-16 code units.
const MaxMessageLen = 4096

// Per-field budgets in UTF-16 units of escaped HTML. A protocol-valid value
// never reaches them (title: 200 runes, at most 5 units each when escaped;
// source ID: 128 ASCII bytes; tags: 8 × "#" + 32 bytes + space); they only
// bound unvalidated input so the detail budget can never go negative.
const (
	titleBudget  = 1024
	sourceBudget = 256
	tagsBudget   = 512
)

const ellipsis = "…"

// testText is the test message (Sink.SendTest), Telegram HTML.
const testText = "🧪 <b>ZeroAggro test message</b>\n\nThis chat can receive ZeroAggro alerts. It does not describe a real issue."

// renderIssue renders an open issue as Telegram HTML of at most
// MaxMessageLen UTF-16 units (the href value excluded, see linkLine).
func renderIssue(is protocol.Issue) string {
	head := severityMarker(is.Severity) + "\n<b>" + escapeTrunc(is.Title, titleBudget) + "</b>"
	foot := footer(is)
	// Two "\n\n" separators around the detail.
	budget := MaxMessageLen - utf16Len(head) - utf16Len(foot) - 4
	link := linkable(is.URL)
	if link {
		budget -= utf16Len(linkLine("")) // the href value is not counted
	}
	var b strings.Builder
	b.WriteString(head)
	if is.Detail != "" && budget > 0 {
		b.WriteString("\n\n")
		b.WriteString(escapeTrunc(is.Detail, budget))
	}
	b.WriteString("\n\n")
	b.WriteString(foot)
	if link {
		b.WriteString(linkLine(is.URL))
	}
	return b.String()
}

// renderResolved renders the fallback text for a resolved issue whose
// message could not be deleted.
func renderResolved(is protocol.Issue) string {
	return "✅ RESOLVED\n<s>" + escapeTrunc(is.Title, titleBudget) + "</s>\n<code>" +
		escapeTrunc(string(is.SourceID), sourceBudget) + "</code>"
}

// renderSuperseded renders the fallback text for a message that was replaced
// by a newer one but could not be deleted.
func renderSuperseded(is protocol.Issue) string {
	return "↻ Moved to a newer message\n<s>" + escapeTrunc(is.Title, titleBudget) + "</s>"
}

func severityMarker(sev protocol.Severity) string {
	switch sev {
	case protocol.SeverityCritical:
		return "🔴 CRITICAL"
	case protocol.SeverityWarn:
		return "🟡 WARN"
	case protocol.SeverityInfo:
		return "🔵 INFO"
	default:
		return "⚪ " + escapeTrunc(strings.ToUpper(string(sev)), 32)
	}
}

// footer renders the source ID and route tags (without the link).
func footer(is protocol.Issue) string {
	f := "<code>" + escapeTrunc(string(is.SourceID), sourceBudget) + "</code>"
	if len(is.RouteTags) > 0 {
		tags := make([]string, len(is.RouteTags))
		for i, t := range is.RouteTags {
			tags[i] = "#" + t
		}
		f += " " + escapeTrunc(strings.Join(tags, " "), tagsBudget)
	}
	return f
}

// linkable reports whether u is rendered as a link: only absolute http(s)
// URLs with a host. protocol validation already guarantees this, but the
// package is shared, so it does not rely on its callers for it.
func linkable(u string) bool {
	if u == "" {
		return false
	}
	p, err := url.Parse(u)
	return err == nil && p.Host != "" &&
		(strings.EqualFold(p.Scheme, "http") || strings.EqualFold(p.Scheme, "https"))
}

// linkLine renders the "Open" link. Its href value is not counted against
// MaxMessageLen: Telegram stores it in the text_link entity, not in the
// message text, and a protocol URL (2048 bytes, up to 5x longer when
// escaped) would otherwise crowd out the detail.
func linkLine(u string) string {
	return ` · <a href="` + html.EscapeString(strings.ToValidUTF8(u, "")) + `">Open</a>`
}

// escapeTrunc HTML-escapes s and, if the result exceeds budget UTF-16 units,
// cuts s at a rune boundary and appends "…" so the escaped result fits.
// Invalid UTF-8 is replaced with U+FFFD.
func escapeTrunc(s string, budget int) string {
	s = strings.ToValidUTF8(s, "�")
	full := html.EscapeString(s)
	if utf16Len(full) <= budget {
		return full
	}
	limit := budget - utf16Len(ellipsis)
	var b strings.Builder
	used := 0
	for _, r := range s {
		e := html.EscapeString(string(r))
		n := utf16Len(e)
		if used+n > limit {
			break
		}
		b.WriteString(e)
		used += n
	}
	if limit >= 0 {
		b.WriteString(ellipsis)
	}
	return b.String()
}

// utf16Len returns the length of s in UTF-16 code units, the unit Telegram
// measures message length in.
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}
