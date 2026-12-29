package collector

import (
	"fmt"
	"strings"
)

// MaxTemplateLen bounds the source of a Template.
const MaxTemplateLen = 4096

// Template is a parsed issue template: literal text with {name}
// placeholders, where "{{" and "}}" stand for literal braces. The adapter
// decides which placeholder names exist (see ParseTemplate) and supplies
// their values to Render. The zero Template renders nothing.
type Template struct {
	parts []tmplPart
}

type tmplPart struct {
	lit string // literal text (when ph == "")
	ph  string // placeholder name
}

// ParseTemplate parses s. known reports whether a placeholder name exists;
// an unknown one, an unclosed "{", a lone "}" or a source over
// MaxTemplateLen bytes is an error. The error text does not name a config
// field: the adapter prefixes it.
func ParseTemplate(s string, known func(name string) bool) (Template, error) {
	if len(s) > MaxTemplateLen {
		return Template{}, fmt.Errorf("must be at most %d bytes", MaxTemplateLen)
	}
	var t Template
	var lit strings.Builder
	flush := func() {
		if lit.Len() > 0 {
			t.parts = append(t.parts, tmplPart{lit: lit.String()})
			lit.Reset()
		}
	}
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '{' && i+1 < len(s) && s[i+1] == '{':
			lit.WriteByte('{')
			i += 2
		case c == '}' && i+1 < len(s) && s[i+1] == '}':
			lit.WriteByte('}')
			i += 2
		case c == '{':
			end := strings.IndexByte(s[i+1:], '}')
			if end < 0 {
				return Template{}, fmt.Errorf("unclosed \"{\" at byte %d (write \"{{\" for a literal brace)", i)
			}
			name := s[i+1 : i+1+end]
			if !known(name) {
				return Template{}, fmt.Errorf("unknown placeholder {%s}", name)
			}
			flush()
			t.parts = append(t.parts, tmplPart{ph: name})
			i += end + 2
		case c == '}':
			return Template{}, fmt.Errorf("lone \"}\" at byte %d (write \"}}\" for a literal brace)", i)
		default:
			lit.WriteByte(c)
			i++
		}
	}
	flush()
	return t, nil
}

// LiteralTemplate returns a Template that renders s verbatim (braces
// included); "" gives the empty Template.
func LiteralTemplate(s string) Template {
	if s == "" {
		return Template{}
	}
	return Template{parts: []tmplPart{{lit: s}}}
}

// Empty reports whether t renders nothing.
func (t Template) Empty() bool { return len(t.parts) == 0 }

// Uses reports whether t contains the placeholder {name}, so an adapter can
// skip fetching values no template needs.
func (t Template) Uses(name string) bool {
	for _, p := range t.parts {
		if p.ph != "" && p.ph == name {
			return true
		}
	}
	return false
}

// Render fills the placeholders from vals (a missing value renders as "").
// The result is raw: pass it through SanitizeTitle, SanitizeDetail or
// SanitizeKey before it leaves the relay.
func (t Template) Render(vals map[string]string) string {
	var b strings.Builder
	for _, p := range t.parts {
		if p.ph == "" {
			b.WriteString(p.lit)
		} else {
			b.WriteString(vals[p.ph])
		}
	}
	return b.String()
}
