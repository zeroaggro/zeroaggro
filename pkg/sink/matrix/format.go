package matrix

import (
	"errors"
	"html"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/zeroaggro/zeroaggro/pkg/sink/chat"
)

// MaxContentBytes is the budget for an event's JSON-encoded content.
// Matrix limits a whole event (content plus the server's envelope: IDs,
// signatures, hashes) to 65 536 bytes; the rest is left for the envelope.
const MaxContentBytes = 60000

// Per-field budgets in runes (of the text before escaping). A
// protocol-valid value never reaches them (title: 200 runes; source ID:
// 128 ASCII bytes; tags: 8 × 32 bytes); they bound unvalidated input. If a
// card still does not fit with an empty detail, the link is left out too.
const (
	labelBudget  = 64
	titleBudget  = 256
	sourceBudget = 200
	tagsBudget   = 400
	// linkBudget is in bytes; a longer link is left out rather than cut,
	// which would break it.
	linkBudget = 1000
)

const (
	ellipsis = "…"
	// wordJoiner is inserted after the "@" of "@room" (U+2060, invisible).
	wordJoiner = "⁠"
	// formatHTML is the formatted_body's format.
	formatHTML = "org.matrix.custom.html"
	// timeLayout renders the first-seen time. Matrix HTML has no
	// reader-local time tag, so it is UTC.
	timeLayout = "2006-01-02 15:04 UTC"
)

// errTooLarge is a card that cannot fit MaxContentBytes even without
// detail and link; budgets make it unreachable.
var errTooLarge = errors.New("matrix: message does not fit the event size limit")

// rendering is one card as Matrix content: the plain body and the HTML
// formatted_body.
type rendering struct {
	plain, html string
}

// fit renders m so that encode's result is at most MaxContentBytes and
// returns that result. It tries the full card, then the longest detail
// prefix that fits (cut at a rune boundary, with "…"), then the card
// without detail and link. encode builds the whole event content, so the
// limit covers every copy of the text (an edit carries it twice).
func fit(m chat.Message, encode func(rendering) ([]byte, error)) ([]byte, error) {
	detail := clean(m.Detail)
	try := func(d string, link bool) ([]byte, bool, error) {
		b, err := encode(render(m, d, link))
		return b, err == nil && len(b) <= MaxContentBytes, err
	}
	b, ok, err := try(detail, true)
	if err != nil || ok {
		return b, err
	}
	// Largest n with detail[:n runes]+"…" fitting; n == 0 means no detail.
	runes := []rune(detail)
	lo, hi := 0, len(runes)-1
	var best []byte
	for lo <= hi {
		mid := (lo + hi) / 2
		cut := ""
		if mid > 0 {
			cut = string(runes[:mid]) + ellipsis
		}
		b, ok, err := try(cut, true)
		if err != nil {
			return nil, err
		}
		if ok {
			best, lo = b, mid+1
		} else {
			hi = mid - 1
		}
	}
	if best != nil {
		return best, nil
	}
	if b, ok, err := try("", false); err != nil || ok {
		return b, err
	}
	return nil, errTooLarge
}

// render renders m with the given (already cleaned) detail; link says
// whether the issue's link is shown.
func render(m chat.Message, detail string, link bool) rendering {
	label := field(m.Label(), labelBudget)
	title := field(m.Title, titleBudget)
	source := field(string(m.SourceID), sourceBudget)
	if m.State.Short() {
		r := rendering{
			plain: label + "\n" + title,
			html:  "<b>" + esc(label) + "</b><br><del>" + esc(title) + "</del>",
		}
		if source != "" {
			r.plain += "\n" + source
			r.html += "<br><code>" + esc(source) + "</code>"
		}
		return r
	}
	var p, h strings.Builder
	p.WriteString(label + "\n" + title)
	h.WriteString("<b>" + esc(label) + "</b><br><b>" + esc(title) + "</b>")
	if detail != "" {
		p.WriteString("\n\n" + detail)
		h.WriteString("<br><br>" + escLines(detail))
	}
	var pf, hf []string
	if source != "" {
		pf = append(pf, source)
		hf = append(hf, "<code>"+esc(source)+"</code>")
	}
	if len(m.RouteTags) > 0 {
		tags := make([]string, len(m.RouteTags))
		for i, t := range m.RouteTags {
			tags[i] = "#" + t
		}
		t := field(strings.Join(tags, " "), tagsBudget)
		pf = append(pf, t)
		hf = append(hf, esc(t))
	}
	if !m.FirstSeenAt.IsZero() && m.FirstSeenAt.Unix() > 0 {
		s := chat.SinceText + " " + m.FirstSeenAt.UTC().Format(timeLayout)
		pf = append(pf, s)
		hf = append(hf, esc(s))
	}
	if u, ok := linkURL(m.Link); ok && link {
		// The plain body shows the URL as is, so one holding "@room" is
		// left out there (the HTML keeps it in the href, which no push
		// rule reads).
		if !hasRoomMention(u) {
			pf = append(pf, chat.LinkText+": "+u)
		}
		hf = append(hf, `<a href="`+esc(u)+`">`+esc(chat.LinkText)+"</a>")
	}
	if len(pf) > 0 {
		p.WriteString("\n\n" + strings.Join(pf, " · "))
	}
	if len(hf) > 0 {
		h.WriteString("<br><br>" + strings.Join(hf, " · "))
	}
	return rendering{plain: p.String(), html: h.String()}
}

// field cleans s and cuts it to budget runes, with "…" if cut.
func field(s string, budget int) string {
	s = clean(s)
	if utf8.RuneCountInString(s) <= budget {
		return s
	}
	r := []rune(s)
	return string(r[:budget-1]) + ellipsis
}

// clean replaces invalid UTF-8 and defuses "@room" (see defuseRoom).
func clean(s string) string {
	return defuseRoom(strings.ToValidUTF8(s, "�"))
}

// defuseRoom inserts a word joiner after the "@" of every "@room" (any
// case), so a server that still applies the legacy body rule
// .m.rule.roomnotif does not notify the room. Current servers skip that
// rule for an event with m.mentions.
func defuseRoom(s string) string {
	if !hasRoomMention(s) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		b.WriteByte(s[i])
		if s[i] == '@' && len(s) >= i+5 && strings.EqualFold(s[i+1:i+5], "room") {
			b.WriteString(wordJoiner)
		}
	}
	return b.String()
}

func hasRoomMention(s string) bool {
	return strings.Contains(strings.ToLower(s), "@room")
}

// esc escapes s for HTML text and attribute values (& < > " ').
func esc(s string) string { return html.EscapeString(s) }

// escLines escapes s and turns its line breaks into <br>.
func escLines(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.ReplaceAll(esc(s), "\n", "<br>")
}

// linkURL returns u if it is an absolute http(s) URL with a host, valid
// UTF-8, no whitespace or control characters, and at most linkBudget
// bytes. chat.Message already guarantees the first part; this package does
// not rely on it for an href.
func linkURL(u string) (string, bool) {
	if u == "" || len(u) > linkBudget || !utf8.ValidString(u) || hasSpaceOrControl(u) {
		return "", false
	}
	p, err := url.Parse(u)
	if err != nil || p.Host == "" || (!strings.EqualFold(p.Scheme, "http") && !strings.EqualFold(p.Scheme, "https")) {
		return "", false
	}
	return u, true
}
