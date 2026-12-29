package telegram

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// maxIssue returns an issue at every protocol limit, with characters that
// expand most under HTML escaping or UTF-16.
func maxIssue(detailRune string) protocol.Issue {
	tags := make([]string, protocol.MaxRouteTags)
	for i := range tags {
		tags[i] = fmt.Sprintf("%d%s", i, strings.Repeat("t", protocol.MaxRouteTagLen-1))
	}
	u := "https://example.com/?" + strings.Repeat("&", protocol.MaxURLLen-len("https://example.com/?"))
	is := protocol.Issue{
		ProjectID: "p", SourceID: protocol.SourceID(strings.Repeat("s", protocol.MaxIDLen)),
		StableKey: "k", Severity: protocol.SeverityCritical,
		Title:  strings.Repeat(`"`, protocol.MaxTitleLen-1) + "T",
		Detail: strings.Repeat(detailRune, protocol.MaxDetailLen),
		URL:    u, RouteTags: tags, Status: protocol.StatusOpen,
		FirstSeenAt: testNow, LastSeenAt: testNow,
	}
	is.ID = is.Key().String()
	return is
}

// countedLen is the message length this package measures: the escaped HTML
// minus the href value, which Telegram keeps in the entity.
func countedLen(text string) int {
	if i := strings.Index(text, `href="`); i >= 0 {
		i += len(`href="`)
		j := strings.Index(text[i:], `"`)
		text = text[:i] + text[i+j:]
	}
	return utf16Len(text)
}

func TestRenderMaxIssueFits(t *testing.T) {
	for _, r := range []string{"&", "<", "a", "ä", "😀", "€"} {
		t.Run(r, func(t *testing.T) {
			is := maxIssue(r)
			if err := is.Validate(); err != nil {
				t.Fatalf("test issue invalid: %v", err)
			}
			text := renderIssue(is)
			if n := countedLen(text); n > MaxMessageLen {
				t.Errorf("message is %d UTF-16 units, limit %d", n, MaxMessageLen)
			}
			if !utf8.ValidString(text) {
				t.Error("message is not valid UTF-8")
			}
			if !strings.Contains(text, "<b>"+strings.Repeat("&#34;", protocol.MaxTitleLen-1)+"T</b>") {
				t.Error("title missing or truncated")
			}
			if strings.Contains(text, "…") != (r != "a" && r != "ä" && r != "€") {
				t.Error("detail truncation does not match its size")
			}
			for _, tag := range is.RouteTags {
				if !strings.Contains(text, "#"+tag) {
					t.Errorf("tag %q missing", tag)
				}
			}
			if !strings.Contains(text, "<code>"+string(is.SourceID)+"</code>") || !strings.Contains(text, ">Open</a>") {
				t.Error("footer incomplete")
			}
		})
	}
}

func TestRenderNoTruncationWhenShort(t *testing.T) {
	is := testIssue(protocol.SeverityWarn)
	got := renderIssue(is)
	want := "🟡 WARN\n<b>Disk full</b>\n\n/var at 99%\n\n<code>src</code> #ops · <a href=\"https://example.com/d\">Open</a>"
	if got != want {
		t.Errorf("render =\n%q\nwant\n%q", got, want)
	}
	is.Detail, is.URL, is.RouteTags = "", "", nil
	is.Severity = protocol.SeverityInfo
	if got, want := renderIssue(is), "🔵 INFO\n<b>Disk full</b>\n\n<code>src</code>"; got != want {
		t.Errorf("minimal render = %q, want %q", got, want)
	}
}

func TestEscapeTrunc(t *testing.T) {
	tests := []struct {
		s      string
		budget int
		want   string
	}{
		{"hello", 5, "hello"},
		{"hello", 4, "hel…"},
		{"a&b", 5, "a…"},       // "&amp;" does not fit after "a"
		{"a&bc", 7, "a&amp;…"}, // 1 + 5 + 1
		{"😀😀😀", 6, "😀😀😀"},      // 3 × 2 units
		{"😀😀😀", 5, "😀😀…"},
		{"😀😀😀", 4, "😀…"}, // never splits a surrogate pair
		{"\xff\xfeab", 4, "�ab"},
		{"abc", 0, ""},
	}
	for _, tt := range tests {
		got := escapeTrunc(tt.s, tt.budget)
		if got != tt.want {
			t.Errorf("escapeTrunc(%q, %d) = %q, want %q", tt.s, tt.budget, got, tt.want)
		}
		if tt.budget > 0 && utf16Len(got) > tt.budget {
			t.Errorf("escapeTrunc(%q, %d) = %q exceeds budget", tt.s, tt.budget, got)
		}
		if !utf8.ValidString(got) {
			t.Errorf("escapeTrunc(%q, %d) = %q is invalid UTF-8", tt.s, tt.budget, got)
		}
	}
}

func TestChatIDsFor(t *testing.T) {
	routes := map[string]int64{"ops": -100, "dev": 5, "dup": -100, "zero": 0}
	tests := []struct {
		tags []string
		def  int64
		want []int64
	}{
		{[]string{"ops"}, 1, []int64{-100}},
		{[]string{"dev", "ops", "dup"}, 1, []int64{-100, 5}},
		{[]string{"unknown"}, 1, []int64{1}},
		{nil, 1, []int64{1}},
		{[]string{"unknown"}, 0, nil},
		{[]string{"zero"}, 1, []int64{1}},
		{[]string{"dev"}, 5, []int64{5}},
	}
	for _, tt := range tests {
		if got := ChatIDsFor(tt.tags, routes, tt.def); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("ChatIDsFor(%v, %d) = %v, want %v", tt.tags, tt.def, got, tt.want)
		}
	}
	if got := ChatIDsFor([]string{"x"}, nil, 0); len(got) != 0 {
		t.Errorf("nil routes = %v", got)
	}
}

func TestSinkName(t *testing.T) {
	for _, id := range []int64{1, -1001234567890, 9223372036854775807} {
		name := SinkName(id)
		got, err := ParseSinkName(name)
		if err != nil || got != id {
			t.Errorf("ParseSinkName(%q) = %d, %v; want %d", name, got, err, id)
		}
	}
	if SinkName(-42) != "telegram:-42" {
		t.Errorf("SinkName(-42) = %q", SinkName(-42))
	}
	for _, bad := range []string{"", "telegram:", "telegram:0", "telegram:+5", "telegram:05", "telegram:x", "webhook:5", "Telegram:5", "telegram:-0"} {
		if _, err := ParseSinkName(bad); err == nil {
			t.Errorf("ParseSinkName(%q) accepted", bad)
		}
	}
}

// The package is shared, so it renders a link only for http(s) URLs even if a
// caller skipped protocol validation.
func TestRenderLinksOnlyHTTP(t *testing.T) {
	for _, tc := range []struct {
		url  string
		link bool
	}{
		{"https://example.com/x", true},
		{"HTTP://example.com", true},
		{"javascript:alert(1)", false},
		{"data:text/html,hi", false},
		{"//example.com/x", false},
		{"", false},
	} {
		is := testIssue(protocol.SeverityWarn)
		is.URL = tc.url
		got := strings.Contains(renderIssue(is), "<a href=")
		if got != tc.link {
			t.Errorf("URL %q: link rendered = %v, want %v", tc.url, got, tc.link)
		}
	}
}
