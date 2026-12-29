package imapcoll

import (
	"bytes"
	"encoding/base64"
	"html"
	"io"
	"mime/quotedprintable"
	"regexp"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-message/charset"
)

// message is what the rules see of one mail.
type message struct {
	uid      imap.UID
	folder   string
	date     time.Time // INTERNALDATE
	from     string    // "Name <addr>" or "addr" of the first From address: shown, never matched
	fromAddr string    // addr of the first From address: what from_regex sees ("" if none)
	subject  string
	// textPart is the part to fetch for body_regex (nil: none found).
	textPart *bodyPart
	body     string // decoded text, set only when fetched; dropped after matching
	// rule is the first rule that matched (nil: none), vals its template
	// values; set by Collector.match.
	rule *rule
	vals map[string]string
}

// arrived is when m arrived: its INTERNALDATE, or now if that is missing
// or in the future.
func (m *message) arrived(now time.Time) time.Time {
	if m.date.IsZero() || m.date.After(now) {
		return now
	}
	return m.date
}

// bodyPart is the text part of a message picked for body_regex.
type bodyPart struct {
	path     []int
	encoding string // Content-Transfer-Encoding
	charset  string
	html     bool
}

// fromEnvelope fills the header fields from an ENVELOPE. The sender is the
// first From entry with a mailbox and a host: group markers (whose mailbox
// field is the sender-chosen group name) and host-less entries are skipped,
// so from_regex never sees free text. A From without a real address leaves
// from and fromAddr empty.
func (m *message) fromEnvelope(env *imap.Envelope) {
	if env == nil {
		return
	}
	m.subject = env.Subject
	for i := range env.From {
		a := &env.From[i]
		addr := a.Addr() // "" for group markers and host-less entries
		if addr == "" {
			continue
		}
		m.fromAddr, m.from = addr, addr
		if a.Name != "" {
			m.from = a.Name + " <" + addr + ">"
		}
		return
	}
}

// pickTextPart returns the first text/plain part that is not an
// attachment, else the first such text/html part, else nil.
func pickTextPart(bs imap.BodyStructure) *bodyPart {
	if bs == nil {
		return nil
	}
	var plain, htm *bodyPart
	bs.Walk(func(path []int, part imap.BodyStructure) bool {
		sp, ok := part.(*imap.BodyStructureSinglePart)
		if !ok {
			return true
		}
		if d := sp.Disposition(); d != nil && strings.EqualFold(d.Value, "attachment") {
			return false
		}
		p := &bodyPart{
			path:     append([]int(nil), path...),
			encoding: strings.ToLower(sp.Encoding),
			charset:  sp.Params["charset"],
		}
		switch sp.MediaType() {
		case "text/plain":
			if plain == nil {
				plain = p
			}
		case "text/html":
			if htm == nil {
				p.html = true
				htm = p
			}
		}
		return true
	})
	if plain != nil {
		return plain
	}
	return htm
}

// decodeBody turns the (possibly cut) raw bytes of part into text: it
// undoes the transfer encoding, tolerating a truncated tail, converts the
// charset to UTF-8 and strips HTML tags.
func decodeBody(raw []byte, part *bodyPart) string {
	var r io.Reader = bytes.NewReader(raw)
	switch part.encoding {
	case "base64":
		r = base64.NewDecoder(base64.StdEncoding, newlineStripper{r})
	case "quoted-printable":
		r = quotedprintable.NewReader(r)
	}
	// A cut message ends mid-encoding: keep what decoded before the error.
	data, _ := io.ReadAll(r)
	text := string(data)
	if cs := strings.ToLower(strings.TrimSpace(part.charset)); cs != "" && cs != "utf-8" && cs != "us-ascii" && cs != "utf8" {
		if cr, err := charset.Reader(cs, bytes.NewReader(data)); err == nil {
			if conv, _ := io.ReadAll(cr); len(conv) > 0 || len(data) == 0 {
				text = string(conv)
			}
		}
	}
	text = strings.ToValidUTF8(text, "�")
	if part.html {
		text = stripHTML(text)
	}
	return text
}

// newlineStripper drops CR and LF so base64 decoding sees one stream.
type newlineStripper struct{ r io.Reader }

func (n newlineStripper) Read(p []byte) (int, error) {
	for {
		k, err := n.r.Read(p)
		j := 0
		for _, c := range p[:k] {
			if c != '\r' && c != '\n' && c != ' ' && c != '\t' {
				p[j] = c
				j++
			}
		}
		if j > 0 || err != nil {
			return j, err
		}
	}
}

var (
	htmlDropRe = regexp.MustCompile(`(?is)<(script|style)\b.*?</(script|style)\s*>|<!--.*?-->`)
	htmlTagRe  = regexp.MustCompile(`(?s)<[^>]*>`)
	spaceRunRe = regexp.MustCompile(`[ \t]+`)
)

// stripHTML reduces an HTML body to its text, good enough for regexes.
func stripHTML(s string) string {
	s = htmlDropRe.ReplaceAllString(s, " ")
	s = htmlTagRe.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	return spaceRunRe.ReplaceAllString(s, " ")
}
