package push

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

func sample() protocol.Issue {
	at := time.Date(2026, 12, 13, 9, 59, 0, 0, time.UTC)
	return protocol.Issue{
		ID: "p:src:disk", SourceID: "src", Severity: protocol.SeverityCritical,
		Title: "Disk / is\r\n97% full", Detail: "3 GB left\r\nsecond line\x07",
		URL: "https://example.com/h/1", RouteTags: []string{"ops", "db"},
		Status: protocol.StatusOpen, ResolvedAt: &at,
	}
}

func TestFormat(t *testing.T) {
	is := sample()
	for _, tc := range []struct {
		ev         Event
		title, msg string
	}{
		{Opened, "[CRITICAL] Disk / is 97% full", "Source: src\nTags: ops, db\nLink: https://example.com/h/1\n\n3 GB left\nsecond line"},
		{Escalated, "[CRITICAL] Disk / is 97% full", "Escalated to CRITICAL: this issue needs attention.\nSource: src\nTags: ops, db\nLink: https://example.com/h/1\n\n3 GB left\nsecond line"},
		{Resolved, "Resolved: Disk / is 97% full", "This issue is no longer reported.\nSource: src\nTags: ops, db\nResolved: 2026-12-13 09:59 UTC\nLink: https://example.com/h/1"},
	} {
		got := Format(tc.ev, is, Limits{})
		if got.Title != tc.title || got.Message != tc.msg {
			t.Errorf("event %d:\n got %q / %q\nwant %q / %q", tc.ev, got.Title, got.Message, tc.title, tc.msg)
		}
	}
}

func TestFormatClamps(t *testing.T) {
	is := sample()
	is.Title = strings.Repeat("é", 400)
	is.Detail = strings.Repeat("ü", 5000)
	for _, lim := range []Limits{
		{TitleRunes: 250, MessageRunes: 1024},
		{MessageBytes: 4096},
		{TitleRunes: 10, MessageRunes: 20, MessageBytes: 30},
	} {
		got := Format(Opened, is, lim)
		if lim.TitleRunes > 0 && utf8.RuneCountInString(got.Title) > lim.TitleRunes {
			t.Errorf("%+v: title %d runes", lim, utf8.RuneCountInString(got.Title))
		}
		if lim.MessageRunes > 0 && utf8.RuneCountInString(got.Message) > lim.MessageRunes {
			t.Errorf("%+v: message %d runes", lim, utf8.RuneCountInString(got.Message))
		}
		if lim.MessageBytes > 0 && len(got.Message) > lim.MessageBytes {
			t.Errorf("%+v: message %d bytes", lim, len(got.Message))
		}
		if !utf8.ValidString(got.Title) || !utf8.ValidString(got.Message) {
			t.Errorf("%+v: invalid UTF-8", lim)
		}
		if !strings.HasSuffix(got.Message, Ellipsis) {
			t.Errorf("%+v: cut message without ellipsis", lim)
		}
	}
	// A long link is left out rather than crowding out the detail.
	is = sample()
	is.URL = "https://example.com/" + strings.Repeat("a", 900)
	if got := Format(Opened, is, Limits{MessageRunes: 1024}); strings.Contains(got.Message, "Link:") || !strings.Contains(got.Message, "3 GB left") {
		t.Errorf("long link kept: %q", got.Message)
	}
}

func TestTestText(t *testing.T) {
	got := TestText(Limits{})
	if got.Title != testTitle || got.Message != testMessage {
		t.Errorf("%+v", got)
	}
}

func TestClamp(t *testing.T) {
	if got := ClampRunes("abcdef", 4); got != "abc…" {
		t.Errorf("ClampRunes = %q", got)
	}
	if got := ClampRunes("ab", 0); got != "" {
		t.Errorf("ClampRunes 0 = %q", got)
	}
	if got := ClampBytes("aééé", 5); got != "a…" { // 7 bytes; "é" is 2 bytes, "…" 3
		t.Errorf("ClampBytes = %q", got)
	}
	if got := ClampBytes("abcdef", 2); got != "" {
		t.Errorf("ClampBytes tiny = %q", got)
	}
	if got := OneLine(" a\r\n\tb  c\x00 "); got != "a b c" {
		t.Errorf("OneLine = %q", got)
	}
	if got := Block("a\r\nb\rc\x00\td "); got != "a\nb\nc\td" {
		t.Errorf("Block = %q", got)
	}
	if got := SeverityLabel("weird\nvalue that is long"); got != "WEIRD VALUE THA…" {
		t.Errorf("SeverityLabel = %q", got)
	}
}

func TestPriorities(t *testing.T) {
	p := Priorities{Info: 1, Warn: 2, Critical: 3}
	for sev, want := range map[protocol.Severity]int{protocol.SeverityInfo: 1, protocol.SeverityWarn: 2, protocol.SeverityCritical: 3, "odd": 1} {
		if got := p.For(sev); got != want {
			t.Errorf("For(%q) = %d", sev, got)
		}
	}
	if err := p.Validate(1, 3); err != nil {
		t.Error(err)
	}
	for _, tc := range []struct {
		p    Priorities
		want string
	}{
		{Priorities{0, 2, 3}, "priorities.info must be between 1 and 3"},
		{Priorities{1, 4, 3}, "priorities.warn must be between 1 and 3"},
		{Priorities{1, 2, -1}, "priorities.critical must be between 1 and 3"},
	} {
		if err := tc.p.Validate(1, 3); err == nil || err.Error() != tc.want {
			t.Errorf("%+v: %v", tc.p, err)
		}
	}
}

func TestParseServerURL(t *testing.T) {
	lan := func(h string) bool { return h == "nas.lan" }
	for _, tc := range []struct {
		in, want, err string
	}{
		{"https://ntfy.sh", "https://ntfy.sh", ""},
		{"https://ntfy.sh/", "https://ntfy.sh", ""},
		{"https://example.org/ntfy/", "https://example.org/ntfy", ""},
		{"http://nas.lan:8080", "http://nas.lan:8080", ""},
		{"http://ntfy.sh", "", "must use https"},
		{"ftp://ntfy.sh", "", "must use https"},
		{"", "", "is required"},
		{"https://u:p@ntfy.sh", "", "must not contain userinfo"},
		{"https://ntfy.sh/?token=x", "", "must not contain a query"},
		{"https://ntfy.sh/?", "", "must not contain a query"},
		{"https://ntfy.sh/#x", "", "must not contain a fragment"},
		{"https://ntfy.sh/a b", "", "contains spaces or control characters"},
		{"/relative", "", "must be absolute with a host"},
		{"https://h.example/a/../b", "", "must not contain . or .. path segments"},
		{"https://h.example/a/./b", "", "must not contain . or .. path segments"},
		{"https://h.example/..", "", "must not contain . or .. path segments"},
		{"https://h.example/a/%2e%2E/b", "", "must not contain . or .. path segments"},
		{"https://h.example/%2E", "", "must not contain . or .. path segments"},
		{"https://h.example/a%2f..%2fb", "", "must not contain . or .. path segments"},
		{"https://h.example/a..b/.c/", "https://h.example/a..b/.c", ""},
		{"https://" + strings.Repeat("a", MaxURLBytes), "", "is longer than 2048 bytes"},
	} {
		got, err := ParseServerURL(tc.in, lan)
		if tc.err != "" {
			if err == nil || err.Error() != tc.err {
				t.Errorf("%q: err %v, want %q", tc.in, err, tc.err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%q: %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
}

func TestFormatTime(t *testing.T) {
	at := time.Date(2026, 12, 13, 10, 4, 59, 0, time.FixedZone("CET", 3600))
	if got := FormatTime(at); got != "2026-12-13 09:04 UTC" {
		t.Errorf("FormatTime = %q", got)
	}
}
