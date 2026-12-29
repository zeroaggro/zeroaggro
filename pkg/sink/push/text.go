package push

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Ellipsis ends every clamped text.
const Ellipsis = "…"

// OneLine makes s valid UTF-8 on one line: every control character (CR
// and LF included) becomes a space, runs of spaces collapse, and the ends
// are trimmed.
func OneLine(s string) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// Block makes s a valid UTF-8 text block: "\r\n" and "\r" become "\n",
// tabs stay, other control characters are removed, and the ends are
// trimmed.
func Block(s string) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(s)
}

// ClampRunes cuts s to at most n runes, ending in Ellipsis when cut. n < 1
// gives "".
func ClampRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	if n < 1 {
		return ""
	}
	r := []rune(s)
	return strings.TrimRightFunc(string(r[:n-1]), unicode.IsSpace) + Ellipsis
}

// ClampBytes cuts valid UTF-8 s to at most n bytes at a rune boundary,
// ending in Ellipsis when cut. n below the ellipsis' length gives "".
func ClampBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	limit := n - len(Ellipsis)
	if limit < 0 {
		return ""
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return strings.TrimRightFunc(s[:limit], unicode.IsSpace) + Ellipsis
}

// SeverityLabel is the severity in capitals ("CRITICAL"); an unknown
// value is made one line and cut to 16 runes.
func SeverityLabel(sev protocol.Severity) string {
	switch sev {
	case protocol.SeverityCritical, protocol.SeverityWarn, protocol.SeverityInfo:
		return strings.ToUpper(string(sev))
	}
	return ClampRunes(strings.ToUpper(OneLine(string(sev))), 16)
}

// Limits bound a notification's text. A zero field means no limit.
type Limits struct {
	// TitleRunes bounds the title in runes.
	TitleRunes int
	// MessageRunes bounds the message in runes.
	MessageRunes int
	// MessageBytes bounds the message in UTF-8 bytes.
	MessageBytes int
}

// Text is a notification's plain text.
type Text struct {
	Title   string
	Message string
}

// Event is what a notification announces.
type Event int

// Events.
const (
	// Opened announces a new issue.
	Opened Event = iota
	// Escalated announces an issue whose severity rose.
	Escalated
	// Resolved announces an issue that is no longer reported.
	Resolved
)

const (
	testTitle   = "ZeroAggro test message"
	testMessage = "This notification channel can receive ZeroAggro alerts. It does not describe a real issue, and nothing needs to be done."
)

// Format renders issue's notification for ev within lim, as plain text
// with no markup.
//
// The title is "[SEVERITY] title", or "Resolved: title". The message
// starts with an escalation or resolve line where there is one, then the
// source, tags and link, then a blank line and the detail. The detail goes
// last so only it is cut when the message is clamped; the link is left
// out if the lines before the detail would take more than half the
// limit.
func Format(ev Event, issue protocol.Issue, lim Limits) Text {
	title := "[" + SeverityLabel(issue.Severity) + "] " + OneLine(issue.Title)
	if ev == Resolved {
		title = "Resolved: " + OneLine(issue.Title)
	}
	head := func(link bool) string {
		var b strings.Builder
		switch ev {
		case Escalated:
			b.WriteString("Escalated to " + SeverityLabel(issue.Severity) + ": this issue needs attention.\n")
		case Resolved:
			b.WriteString("This issue is no longer reported.\n")
		}
		if src := OneLine(string(issue.SourceID)); src != "" {
			b.WriteString("Source: " + src + "\n")
		}
		if len(issue.RouteTags) > 0 {
			b.WriteString("Tags: " + OneLine(strings.Join(issue.RouteTags, ", ")) + "\n")
		}
		if ev == Resolved && issue.ResolvedAt != nil {
			b.WriteString("Resolved: " + FormatTime(*issue.ResolvedAt) + "\n")
		}
		if link && issue.URL != "" {
			b.WriteString("Link: " + OneLine(issue.URL) + "\n")
		}
		return strings.TrimRight(b.String(), "\n")
	}
	msg := head(true)
	if !lim.fitsHalf(msg) {
		msg = head(false)
	}
	if d := Block(issue.Detail); d != "" && ev != Resolved {
		if msg != "" {
			msg += "\n\n"
		}
		msg += d
	}
	return lim.clamp(Text{Title: title, Message: msg})
}

// TestText is the test notification within lim.
func TestText(lim Limits) Text {
	return lim.clamp(Text{Title: testTitle, Message: testMessage})
}

// fitsHalf reports whether s takes at most half of the message limits.
func (l Limits) fitsHalf(s string) bool {
	return (l.MessageRunes == 0 || utf8.RuneCountInString(s) <= l.MessageRunes/2) &&
		(l.MessageBytes == 0 || len(s) <= l.MessageBytes/2)
}

// Clamp cuts t to l, as Format does; a zero bound is no bound. A sink
// that rewrites Format's text clamps it again with this.
func (l Limits) Clamp(t Text) Text { return l.clamp(t) }

func (l Limits) clamp(t Text) Text {
	if l.TitleRunes > 0 {
		t.Title = ClampRunes(t.Title, l.TitleRunes)
	}
	if l.MessageRunes > 0 {
		t.Message = ClampRunes(t.Message, l.MessageRunes)
	}
	if l.MessageBytes > 0 {
		t.Message = ClampBytes(t.Message, l.MessageBytes)
	}
	return t
}

// FormatTime renders t in UTC to the minute, e.g. "2026-12-13 09:04 UTC".
func FormatTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 MST") }

// Redacted is how a secret prints in a config's String: "[redacted]", or
// "[none]" for an empty one. No part of the secret is shown.
func Redacted(secret string) string {
	if secret == "" {
		return "[none]"
	}
	return "[redacted]"
}
