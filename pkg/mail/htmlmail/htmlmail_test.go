package htmlmail_test

import (
	"strings"
	"testing"

	"github.com/zeroaggro/zeroaggro/pkg/mail/htmlmail"
	"github.com/zeroaggro/zeroaggro/pkg/mail/htmlmail/htmlmailtest"
)

const (
	evil     = `<script>alert(1)</script>" onload="x()" & 'q'`
	evilURL  = "javascript:alert(document.cookie)"
	siteURL  = "https://app.example.com/#/verify?token=za_v_x&y=1"
	issueURL = "http://grafana.home.arpa:3000/d/abc?var=a&b=c"
)

// every is a doc with every block kind, each carrying hostile text and
// links where the block takes them.
func every(tone htmlmail.Tone) htmlmail.Doc {
	return htmlmail.Doc{
		Title:     "Subject " + evil,
		Preheader: "Pre " + evil,
		Strip:     &htmlmail.Strip{Tone: tone, Pill: "CRITICAL " + evil, Lead: "Lead " + evil, Tail: "tail " + evil},
		Blocks: []htmlmail.Block{
			htmlmail.Kicker("Kicker " + evil),
			htmlmail.Heading("Heading " + evil),
			htmlmail.Issue(tone, "Title "+evil, "line one "+evil+"\nline two"),
			htmlmail.Para(htmlmail.Text("Para "+evil+" "), htmlmail.Bold("bold "+evil), htmlmail.Link(siteURL, "site "+evil), htmlmail.Link(evilURL, "evil link "+evil)),
			htmlmail.Small(htmlmail.Text("Small " + evil)).Top(14),
			htmlmail.Button("Button "+evil, siteURL),
			htmlmail.Button("Evil button", evilURL),
			htmlmail.QuietButton("Quiet "+evil, issueURL),
			htmlmail.URLBox("Copy "+evil, siteURL),
			htmlmail.URLBox("Copy evil", evilURL),
			htmlmail.CodeBox("Code " + evil),
			htmlmail.Facts(
				htmlmail.Row("Source "+evil, htmlmail.Mono("src "+evil)),
				htmlmail.Row("Tags", htmlmail.Chip("tag "+evil), htmlmail.Chip("ops")),
				htmlmail.Row("Link", htmlmail.Link(issueURL, issueURL)),
				htmlmail.Row("Evil", htmlmail.Link(evilURL, evilURL)),
			),
			htmlmail.Rule(),
			htmlmail.Note(htmlmail.Bold("Note "+evil), htmlmail.Text(" rest")),
			htmlmail.WarnNote(htmlmail.Text("Warn " + evil)),
			{},
		},
		Footer: []htmlmail.Line{{htmlmail.Text("Footer " + evil + " · "), htmlmail.Link(siteURL, "app.example.com")}, {htmlmail.Text("Second line")}},
	}
}

// Every block renders into a well-formed, self-contained document whose
// only links are the safe ones passed in, with every caller string
// escaped: no tag, attribute or javascript: URL gets through.
func TestRenderEscapesAndLinksOnlySafeURLs(t *testing.T) {
	for _, tone := range []htmlmail.Tone{htmlmail.ToneCritical, htmlmail.ToneWarn, htmlmail.ToneInfo, htmlmail.ToneOK, htmlmail.ToneNeutral, "bogus\" x"} {
		doc := htmlmail.Render(every(tone))
		if doc == "" {
			t.Fatalf("tone %q: Render returned nothing", tone)
		}
		hrefs := htmlmailtest.Check(t, doc, siteURL, issueURL)
		// The safe links: the paragraph link, the button, the quiet
		// button, the URL box, the facts link and the footer link.
		if len(hrefs) != 6 {
			t.Errorf("tone %q: hrefs %q, want 6", tone, hrefs)
		}
		for _, bad := range []string{"<script", "onload=\"", `href="javascript`, `" x`, "'q'"} {
			if strings.Contains(strings.ToLower(doc), bad) {
				t.Errorf("tone %q: document contains %q", tone, bad)
			}
		}
		if strings.Contains(doc, "& ") || !strings.Contains(doc, "&amp; ") {
			t.Errorf("tone %q: a bare & in the text", tone)
		}
		// The refused links keep their visible text.
		text := htmlmailtest.Text(doc)
		for _, want := range []string{"evil link <script>alert(1)</script>", "Copy evil " + evilURL, "Evil " + evilURL, "line one", "line two"} {
			if !strings.Contains(text, want) {
				t.Errorf("tone %q: text lacks %q:\n%s", tone, want, text)
			}
		}
		if strings.Contains(text, "Evil button") {
			t.Errorf("tone %q: the button with an unsafe link was rendered", tone)
		}
	}
}

// An unknown tone renders as the neutral one, never as a class or colour
// of its own.
func TestUnknownToneIsNeutral(t *testing.T) {
	doc := htmlmail.Render(every("bogus"))
	if strings.Contains(doc, "bogus") || !strings.Contains(doc, `class="za-strip-neutral za-pad"`) || !strings.Contains(doc, `class="za-bar-neutral"`) {
		t.Fatalf("unknown tone not neutral:\n%s", doc)
	}
}

// Colours are spliced in as template text, so html/template leaves them
// as written (no ZgotmplZ), and a strip's tone picks its palette.
func TestToneColours(t *testing.T) {
	doc := htmlmail.Render(every(htmlmail.ToneCritical))
	for _, want := range []string{
		`bgcolor="#fdf1f1" style="padding:12px 32px;background-color:#fdf1f1;border-bottom:1px solid #f5d6d6;`,
		`class="za-bar-crit" width="3" bgcolor="#cf3a3a"`,
		"font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,Helvetica,Arial,sans-serif;",
		"mso-padding-alt:13px 22px;",
		`width="560" style="width:100%;max-width:560px;"`,
		"margin:14px 0 0;",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("document lacks %q", want)
		}
	}
	if strings.Contains(doc, "ZgotmplZ") {
		t.Error("html/template refused a value (ZgotmplZ)")
	}
}

// Clients that ignore the dark @media block and auto-invert light colours
// (Gmail, Outlook, forced-dark clients) leave dark inline colours alone, so
// anything drawn in near-black ink vanishes on the inverted card. The
// primary button, the brand ring and the note bar therefore use colours
// that read on both the light card and its inverted dark version, and the
// dark @media block keeps them that way.
func TestInversionSafeColours(t *testing.T) {
	doc := htmlmail.Render(every(htmlmail.ToneCritical))
	for _, want := range []string{
		`class="za-btn" align="center" bgcolor="#0f7347" style="background-color:#0f7347;border-radius:8px;border:1px solid #0f7347;`,
		`class="za-btn-q" align="center" bgcolor="#ffffff" style="background-color:#ffffff;border-radius:8px;border:1px solid #6e7781;`,
		`class="za-ring" width="12" height="20" align="center" valign="middle" style="width:12px;height:20px;border:3px solid #6e7781;`,
		`class="za-rule" width="3" bgcolor="#6e7781" style="width:3px;background-color:#6e7781;`,
		`class="za-rule-warn" width="3" bgcolor="#a86400" style="width:3px;background-color:#a86400;`,
		`.za-btn { background-color: #0f7347 !important; border-color: #0f7347 !important; }`,
		`.za-btn-a { color: #ffffff !important; }`,
		`.za-btn-q { background-color: #121416 !important; border-color: #6e7781 !important; }`,
		`.za-ring { border-color: #868e95 !important; }`,
		`.za-rule { background-color: #6e7781 !important; }`,
		`.za-rule-warn { background-color: #e3a63a !important; }`,
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("document lacks %q", want)
		}
	}
	// The label of the primary button is white inline too.
	if i := strings.Index(doc, `class="za-btn-a"`); i < 0 || !strings.Contains(doc[i:i+400], "color:#ffffff;") {
		t.Error("primary button label is not white inline")
	}
}

// A doc with no strip, blocks or footer is still a complete document.
func TestRenderEmptyDoc(t *testing.T) {
	doc := htmlmail.Render(htmlmail.Doc{Title: "t"})
	htmlmailtest.Check(t, doc)
	if !strings.Contains(doc, "padding:30px 32px 32px;") {
		t.Error("a card without a strip uses the strip's padding")
	}
}

func TestSafeURL(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://app.example.com/":           true,
		"HTTP://app.example.com/x?a=b#/frag": true,
		"http://192.0.2.1:8080/":             true,
		"":                                   false,
		"javascript:alert(1)":                false,
		"JavaScript://app.example.com/%0aalert(1)": false,
		"data:text/html,<script>x</script>":        false,
		"vbscript:x":                               false,
		"mailto:a@example.com":                     false,
		"//app.example.com/x":                      false,
		"/relative":                                false,
		"https:opaque":                             false,
		"https:///nohost":                          false,
		"https://:443/":                            false,
		"http://:80/x":                             false,
		"https://[::1]:8443/":                      true,
		" https://app.example.com/":                false,
		"https://app.example.com/\nx":              false,
		"ftp://example.com/":                       false,
	} {
		got, ok := htmlmail.SafeURL(raw)
		if ok != want || (ok && got != raw) || (!ok && got != "") {
			t.Errorf("SafeURL(%q) = %q, %v; want ok %v", raw, got, ok, want)
		}
	}
}
