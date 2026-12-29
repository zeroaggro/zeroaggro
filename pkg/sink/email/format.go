package email

import (
	"strconv"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/mail"
	"github.com/zeroaggro/zeroaggro/pkg/mail/htmlmail"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink/push"
)

// Reply subject decorations. subjectBudget leaves room for both, so the
// three subjects of a thread always fit mail.MaxSubjectRunes.
const (
	replyPrefix    = "Re: "
	resolvedSuffix = " (resolved)"
	subjectBudget  = mail.MaxSubjectRunes - len(replyPrefix) - len(resolvedSuffix)
)

// TestSubject is the subject of the test mail (Sink.SendTest).
const TestSubject = "[ZeroAggro] Test message"

// Copy shared by the test mail's two parts.
const (
	testHeading = "This is a test message from ZeroAggro"
	testPara    = "It shows that this notification channel can reach you. It does not describe a real issue, and nothing needs to be done."
	footerLine  = "Sent automatically by ZeroAggro."
	threadLine  = "One thread per issue: an escalation and the resolve arrive as replies to the first mail."
)

// testBody is the text of the test mail.
const testBody = testHeading + ".\n\n" + testPara + "\n" + "\n-- \n" + footerLine + "\n"

// testHTML is the HTML of the test mail: a neutral strip, so a test is
// never mistaken for a severity, and no thread sentence in the footer.
var testHTML = htmlmail.Render(htmlmail.Doc{
	Title:     TestSubject,
	Preheader: "This notification channel can reach you. Nothing needs to be done.",
	Strip:     &htmlmail.Strip{Tone: htmlmail.ToneNeutral, Pill: "TEST", Lead: "Not a real issue"},
	Blocks:    []htmlmail.Block{htmlmail.Heading(testHeading), htmlmail.Para(htmlmail.Text(testPara))},
	Footer:    []htmlmail.Line{{htmlmail.Text(footerLine)}},
})

// subject is the root subject: "[SEVERITY] title", one line, at most
// subjectBudget runes.
func subject(is protocol.Issue) string {
	s := "[" + severityLabel(is.Severity) + "] " + push.OneLine(is.Title)
	return push.ClampRunes(s, subjectBudget)
}

// replySubject is the subject of an escalation reply.
func replySubject(is protocol.Issue) string { return replyPrefix + subject(is) }

// resolvedSubject is the subject of a resolve reply.
func resolvedSubject(is protocol.Issue) string { return replyPrefix + subject(is) + resolvedSuffix }

// kindSubject is the subject of the k mail about is.
func kindSubject(is protocol.Issue, k kind) string {
	switch k {
	case kindEscalated:
		return replySubject(is)
	case kindResolved:
		return resolvedSubject(is)
	}
	return subject(is)
}

func severityLabel(sev protocol.Severity) string { return push.SeverityLabel(sev) }

// kind is what a mail announces.
type kind int

const (
	kindOpened kind = iota
	kindEscalated
	kindResolved
)

// body renders the plain-text body. link is the optional dashboard link
// (Options.IssueURL).
func body(is protocol.Issue, k kind, link string) string {
	var b strings.Builder
	switch k {
	case kindEscalated:
		b.WriteString("Escalated: this issue needs attention.\n\n")
	case kindResolved:
		b.WriteString("Resolved: this issue is no longer reported.\n\n")
	}
	b.WriteString(push.OneLine(is.Title))
	b.WriteString("\n\n")
	field(&b, "Severity", severityLabel(is.Severity))
	field(&b, "Source", push.OneLine(string(is.SourceID)))
	if len(is.RouteTags) > 0 {
		field(&b, "Tags", push.OneLine(strings.Join(is.RouteTags, ", ")))
	}
	if !is.FirstSeenAt.IsZero() {
		field(&b, "First seen", push.FormatTime(is.FirstSeenAt))
	}
	if k == kindResolved && is.ResolvedAt != nil {
		field(&b, "Resolved", push.FormatTime(*is.ResolvedAt))
		if d, ok := duration(is); ok {
			field(&b, "Duration", d)
		}
	}
	if d := push.Block(is.Detail); d != "" {
		b.WriteString("\n")
		b.WriteString(d)
		b.WriteString("\n")
	}
	if link != "" || is.URL != "" {
		b.WriteString("\n")
		if link != "" {
			field(&b, "Open in ZeroAggro", push.OneLine(link))
		}
		if is.URL != "" {
			field(&b, "Link", push.OneLine(is.URL))
		}
	}
	b.WriteString("\n-- \n" + footerLine + "\n")
	return b.String()
}

// bodyHTML renders the HTML body: the same facts and links as body, as a
// status strip, the title with the severity bar, a facts table and the
// dashboard link as a button. A resolve is green with an outline button.
func bodyHTML(is protocol.Issue, k kind, link string) string {
	sev := severityLabel(is.Severity)
	detail := push.Block(is.Detail)
	tone := severityTone(is.Severity)
	strip := &htmlmail.Strip{Tone: tone, Pill: sev, Lead: "Opened"}
	preheader := ""
	switch k {
	case kindEscalated:
		strip.Lead, strip.Tail = "Escalated:", "this issue needs attention."
		preheader = "Escalated. "
	case kindResolved:
		tone = htmlmail.ToneOK
		strip = &htmlmail.Strip{Tone: tone, Pill: "RESOLVED", Lead: "Resolved:", Tail: "this issue is no longer reported."}
		preheader = "Resolved. "
		if d, ok := duration(is); ok {
			preheader = "Resolved after " + d + ". "
		}
	}
	if summary := push.OneLine(detail); summary != "" {
		preheader += summary
	} else {
		preheader += push.OneLine(is.Title)
	}

	rows := []htmlmail.Fact{
		htmlmail.Row("Severity", htmlmail.Text(sev)),
		htmlmail.Row("Source", htmlmail.Mono(push.OneLine(string(is.SourceID)))),
	}
	if len(is.RouteTags) > 0 {
		var tags htmlmail.Line
		for _, t := range is.RouteTags {
			tags = append(tags, htmlmail.Chip(push.OneLine(t)))
		}
		rows = append(rows, htmlmail.Row("Tags", tags...))
	}
	if !is.FirstSeenAt.IsZero() {
		rows = append(rows, htmlmail.Row("First seen", htmlmail.Text(push.FormatTime(is.FirstSeenAt))))
	}
	if k == kindResolved && is.ResolvedAt != nil {
		rows = append(rows, htmlmail.Row("Resolved", htmlmail.Text(push.FormatTime(*is.ResolvedAt))))
		if d, ok := duration(is); ok {
			rows = append(rows, htmlmail.Row("Duration", htmlmail.Text(d)))
		}
	}
	if u := push.OneLine(is.URL); u != "" {
		// A URL that is not http(s) shows as text, never as a link.
		rows = append(rows, htmlmail.Row("Link", htmlmail.Link(u, u)))
	}
	blocks := []htmlmail.Block{
		htmlmail.Issue(tone, push.OneLine(is.Title), detail),
		htmlmail.Facts(rows...).Top(22),
	}
	if link = push.OneLine(link); link != "" {
		button := htmlmail.Button
		if k == kindResolved {
			button = htmlmail.QuietButton
		}
		blocks = append(blocks, button("Open in ZeroAggro", link), htmlmail.URLBox("Or copy this link into your browser:", link))
	}
	return htmlmail.Render(htmlmail.Doc{
		Title:     kindSubject(is, k),
		Preheader: push.ClampRunes(preheader, 200),
		Strip:     strip,
		Blocks:    blocks,
		Footer:    []htmlmail.Line{{htmlmail.Text(footerLine)}, {htmlmail.Text(threadLine)}},
	})
}

// severityTone is the colour set of a severity; an unknown one is neutral.
func severityTone(sev protocol.Severity) htmlmail.Tone {
	switch sev {
	case protocol.SeverityCritical:
		return htmlmail.ToneCritical
	case protocol.SeverityWarn:
		return htmlmail.ToneWarn
	case protocol.SeverityInfo:
		return htmlmail.ToneInfo
	}
	return htmlmail.ToneNeutral
}

// duration is how long a resolved issue was open, first seen to resolved,
// in at most two units ("47m", "2h 5m", "3d 4h", "under 1m"); false
// without both times or when they are out of order.
func duration(is protocol.Issue) (string, bool) {
	if is.ResolvedAt == nil || is.FirstSeenAt.IsZero() || is.ResolvedAt.Before(is.FirstSeenAt) {
		return "", false
	}
	return formatDuration(is.ResolvedAt.Sub(is.FirstSeenAt)), true
}

func formatDuration(d time.Duration) string {
	if d < time.Minute {
		return "under 1m"
	}
	m := int64(d / time.Minute)
	days, hours, mins := m/(24*60), m/60%24, m%60
	unit := func(n int64, u string) string { return strconv.FormatInt(n, 10) + u }
	switch {
	case days > 0 && hours > 0:
		return unit(days, "d") + " " + unit(hours, "h")
	case days > 0:
		return unit(days, "d")
	case hours > 0 && mins > 0:
		return unit(hours, "h") + " " + unit(mins, "m")
	case hours > 0:
		return unit(hours, "h")
	}
	return unit(mins, "m")
}

func field(b *strings.Builder, name, value string) {
	b.WriteString(name)
	b.WriteString(": ")
	b.WriteString(value)
	b.WriteString("\n")
}
