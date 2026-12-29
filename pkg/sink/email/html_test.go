package email

import (
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	netmail "net/mail"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/mail"
	"github.com/zeroaggro/zeroaggro/pkg/mail/htmlmail/htmlmailtest"
	"github.com/zeroaggro/zeroaggro/pkg/mail/mailtest"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/sink/push"
)

const dashLink = "https://app.example.com/issues/proj:src:disk-full"

// Every mail of a thread, and the test mail, carries an HTML part next to
// its text: a self-contained document whose only links are the dashboard
// link and the issue's URL, with the facts of the text part.
func TestMailsCarryHTML(t *testing.T) {
	s, f := newTestSink(t, "email:SINKA")
	is := testIssue()
	root, err := s.Open(ctx, is, false)
	if err != nil {
		t.Fatal(err)
	}
	is.Severity = protocol.SeverityCritical
	if _, err := s.Update(ctx, root, is, true); err != nil {
		t.Fatal(err)
	}
	if err := s.Resolve(ctx, root, resolved(is)); err != nil {
		t.Fatal(err)
	}
	if err := s.SendTest(ctx); err != nil {
		t.Fatal(err)
	}
	msgs := f.messages()
	if len(msgs) != 4 {
		t.Fatalf("%d mails, want 4", len(msgs))
	}
	for i, want := range []struct {
		strip, button string
		hrefs         int
		text          []string
	}{
		{`class="za-strip-warn za-pad"`, `class="za-btn"`, 3, []string{"WARN Opened", "Disk / is 91% full", "9 GB left", "Severity WARN", "Source src", "Tags db ops", "First seen 2026-12-13 09:00 UTC", "Link https://example.com/hosts/1", "Open in ZeroAggro"}},
		{`class="za-strip-crit za-pad"`, `class="za-btn"`, 3, []string{"CRITICAL Escalated: this issue needs attention.", "Severity CRITICAL"}},
		{`class="za-strip-ok za-pad"`, `class="za-btn-q"`, 3, []string{"RESOLVED Resolved: this issue is no longer reported.", "Severity CRITICAL", "Resolved 2026-12-13 10:30 UTC", "Duration 1h 30m", "Resolved after 1h 30m. 9 GB left"}},
		{`class="za-strip-neutral za-pad"`, "", 0, []string{"TEST Not a real issue", "This is a test message from ZeroAggro", "nothing needs to be done."}},
	} {
		m := msgs[i]
		if m.HTML == "" {
			t.Fatalf("mail %d (%s) has no HTML", i, m.Subject)
		}
		hrefs := htmlmailtest.Check(t, m.HTML, dashLink, "https://example.com/hosts/1")
		if len(hrefs) != want.hrefs {
			t.Errorf("mail %d: hrefs %q, want %d", i, hrefs, want.hrefs)
		}
		if !strings.Contains(m.HTML, want.strip) {
			t.Errorf("mail %d: no %s", i, want.strip)
		}
		if want.button != "" && !strings.Contains(m.HTML, want.button+` align="center"`) {
			t.Errorf("mail %d: no %s button", i, want.button)
		}
		text := htmlmailtest.Text(m.HTML)
		for _, w := range want.text {
			if !strings.Contains(text, w) {
				t.Errorf("mail %d: HTML text lacks %q:\n%s", i, w, text)
			}
		}
	}
	for _, m := range msgs {
		if !strings.Contains(m.HTML, "<title>"+m.Subject+"</title>") {
			t.Errorf("the document title of %q is not the subject", m.Subject)
		}
	}
	if strings.Contains(htmlmailtest.Text(msgs[3].HTML), "One thread per issue") {
		t.Error("the test mail names a thread")
	}
	if !strings.Contains(htmlmailtest.Text(msgs[0].HTML), "One thread per issue") {
		t.Error("an alert mail lacks the thread line")
	}
}

// The resolve's text part gets the Duration line too.
func TestResolvedTextHasDuration(t *testing.T) {
	is := resolved(testIssue())
	text := body(is, kindResolved, "")
	if !strings.Contains(text, "First seen: 2026-12-13 09:00 UTC\nResolved: 2026-12-13 10:30 UTC\nDuration: 1h 30m\n") {
		t.Fatalf("resolve text:\n%s", text)
	}
	// Without a first-seen time, or with the times out of order, there is
	// no duration to tell.
	is.FirstSeenAt = time.Time{}
	if strings.Contains(body(is, kindResolved, ""), "Duration") || strings.Contains(bodyHTML(is, kindResolved, ""), "Duration") {
		t.Error("a duration without a first-seen time")
	}
	is = resolved(testIssue())
	is.FirstSeenAt = is.ResolvedAt.Add(time.Minute)
	if strings.Contains(body(is, kindResolved, ""), "Duration") {
		t.Error("a negative duration")
	}
	if strings.Contains(body(testIssue(), kindOpened, ""), "Duration") {
		t.Error("an open issue has a duration")
	}
}

func TestFormatDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0:                                "under 1m",
		59 * time.Second:                 "under 1m",
		time.Minute:                      "1m",
		47*time.Minute + 30*time.Second:  "47m",
		time.Hour:                        "1h",
		2*time.Hour + 5*time.Minute:      "2h 5m",
		24 * time.Hour:                   "1d",
		3*24*time.Hour + 4*time.Hour + 9: "3d 4h",
		400 * 24 * time.Hour:             "400d",
	} {
		if got := formatDuration(d); got != want {
			t.Errorf("formatDuration(%v) = %q, want %q", d, got, want)
		}
	}
}

// Everything the source reports is escaped in the HTML, and an issue URL
// that is not http(s) is shown as text, never linked.
func TestHTMLEscapesSourceData(t *testing.T) {
	const evil = `<script>alert(1)</script>" onload="x()" & 'q'`
	is := testIssue()
	is.Title = "Title " + evil
	is.Detail = "Detail " + evil + "\nsecond line"
	is.SourceID = protocol.SourceID("src" + evil)
	is.RouteTags = []string{"tag" + evil}
	for _, u := range []string{"javascript:alert(document.cookie)", "data:text/html,<script>x</script>", "https://example.com/?q=" + evil} {
		is.URL = u
		for _, k := range []kind{kindOpened, kindEscalated, kindResolved} {
			doc := bodyHTML(resolved(is), k, dashLink)
			hrefs := htmlmailtest.Check(t, doc, dashLink, push.OneLine(u))
			lower := strings.ToLower(doc)
			for _, bad := range []string{"<script", `onload="`, `href="javascript`, `href="data`, "'q'"} {
				if strings.Contains(lower, bad) {
					t.Errorf("URL %q kind %d: HTML contains %q", u, k, bad)
				}
			}
			wantHrefs := 2 // button + URL box
			if strings.HasPrefix(u, "https://") {
				wantHrefs = 3
			}
			if len(hrefs) != wantHrefs {
				t.Errorf("URL %q kind %d: hrefs %q", u, k, hrefs)
			}
			text := htmlmailtest.Text(doc)
			for _, want := range []string{"Title " + evil, "Detail " + evil + " second line", "Source src" + evil, "Tags tag" + evil} {
				if !strings.Contains(text, want) {
					t.Errorf("URL %q kind %d: text lacks %q:\n%s", u, k, want, text)
				}
			}
			if !strings.Contains(doc, "Detail &lt;script&gt;alert(1)&lt;/script&gt;&#34; onload=&#34;x()&#34; &amp; &#39;q&#39;<br>second line") {
				t.Errorf("URL %q kind %d: the detail is not escaped line by line", u, k)
			}
		}
	}
}

// The HTML part survives the SMTP wire format: the mail is a
// multipart/alternative of the text and the HTML, each decoding to exactly
// what the sink built.
func TestHTMLRoundTripsThroughSMTP(t *testing.T) {
	srv := mailtest.NewServer(t, mailtest.Options{StartTLS: true})
	mailer, err := mail.NewSMTP(mail.SMTPConfig{
		Addr: srv.Addr(), TLS: mail.TLSStartTLS, Username: "user", Password: "pw",
		From: "ZeroAggro <noreply@example.com>", RootCAs: srv.Pool(), SendTimeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{
		Mailer: mailer, Recipients: fixed("ops@example.com"), SinkID: "email:SINKA", MessageIDDomain: "example.com",
		IssueURL: func(protocol.Issue) string { return dashLink },
	})
	if err != nil {
		t.Fatal(err)
	}
	is := testIssue()
	is.Title = "Disk / is 91% full ✓ <b>&"
	if _, err := s.Open(ctx, is, true); err != nil {
		t.Fatal(err)
	}
	raws := srv.Messages()
	if len(raws) != 1 {
		t.Fatalf("%d mails", len(raws))
	}
	msg, err := netmail.ReadMessage(strings.NewReader(raws[0]))
	if err != nil {
		t.Fatal(err)
	}
	mt, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/alternative" {
		t.Fatalf("Content-Type %q", msg.Header.Get("Content-Type"))
	}
	var types, bodies []string
	mr := multipart.NewReader(msg.Body, params["boundary"])
	for {
		p, err := mr.NextRawPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(quotedprintable.NewReader(p))
		if err != nil {
			t.Fatal(err)
		}
		types = append(types, p.Header.Get("Content-Type"))
		bodies = append(bodies, strings.ReplaceAll(string(b), "\r\n", "\n"))
	}
	if len(types) != 2 || !strings.HasPrefix(types[0], "text/plain") || !strings.HasPrefix(types[1], "text/html") {
		t.Fatalf("parts %q", types)
	}
	if want := body(is, kindOpened, dashLink); bodies[0] != want {
		t.Errorf("text part\n%s\nwant\n%s", bodies[0], want)
	}
	if want := bodyHTML(is, kindOpened, dashLink); bodies[1] != strings.ReplaceAll(want, "\r\n", "\n") {
		t.Errorf("HTML part differs from what the sink built")
	}
	htmlmailtest.Check(t, bodies[1], dashLink, "https://example.com/hosts/1")
	if !strings.Contains(bodies[1], "Disk / is 91% full ✓ &lt;b&gt;&amp;") {
		t.Error("the title is not in the HTML part, escaped")
	}
}
