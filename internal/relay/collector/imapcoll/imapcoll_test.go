package imapcoll_test

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
	"github.com/zeroaggro/zeroaggro/internal/relay/collector/imapcoll"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

func intp(v int) *int { return &v }

var (
	backupFailed = imapcoll.RuleConfig{
		Name:         "backup-failed",
		FromRegex:    `^backup@nas\.example$`,
		SubjectRegex: `^Backup (?P<job>\S+) failed`,
		Severity:     "critical",
		Title:        "Backup {job} failed",
		StableKey:    "backup:{job}",
	}
	backupOK = imapcoll.RuleConfig{
		Name:         "backup-ok",
		Action:       "resolve",
		FromRegex:    `^backup@nas\.example$`,
		SubjectRegex: `^Backup (?P<job>\S+) (OK|succeeded)`,
		StableKey:    "backup:{job}",
	}
	abuse = imapcoll.RuleConfig{
		Name:         "abuse",
		SubjectRegex: `(?i)abuse report`,
		Severity:     "warn",
		Title:        "Abuse notice from {from}",
		Detail:       "Folder {folder}, received {date}",
		StableKey:    "abuse:{from}",
		TTLHours:     intp(24),
	}
)

func fromNAS(subject string, at time.Time) mail {
	return mail{from: "NAS Backup <backup@nas.example>", subject: subject, at: at}
}

func keys(res collector.Result) []string {
	var out []string
	for _, o := range res.Issues {
		out = append(out, string(o.StableKey))
	}
	return out
}

func validSnapshot(t *testing.T, res collector.Result) {
	t.Helper()
	issues := res.Issues
	if issues == nil {
		issues = []protocol.Observation{}
	}
	snap := protocol.Snapshot{SourceID: collector.SourceID("mail"), ObservedAt: now, Issues: issues}
	if err := snap.Validate(); err != nil {
		t.Fatalf("snapshot invalid: %v", err)
	}
}

func TestOpenThenResolve(t *testing.T) {
	ts := newServer(t, serverOpts{})
	c, _ := newCollector(t, ts.config(backupFailed, backupOK), testPassword, "ops")
	ts.add("INBOX", fromNAS("Backup nightly failed: disk full", now.Add(-2*time.Hour)),
		mail{from: "someone@else.example", subject: "Backup nightly failed", at: now.Add(-time.Hour)})

	res := mustCollect(t, c, now, nil)
	validSnapshot(t, res)
	want := []protocol.Observation{{
		StableKey: "backup:nightly",
		Severity:  protocol.SeverityCritical,
		Title:     "Backup nightly failed",
		Detail:    "From: NAS Backup <backup@nas.example>\nSubject: Backup nightly failed: disk full\nDate: 2026-12-12T10:00:00Z",
		RouteTags: []string{"ops"},
	}}
	if !reflect.DeepEqual(res.Issues, want) {
		t.Fatalf("issues = %+v, want %+v", res.Issues, want)
	}

	// Nothing new: the issue stands.
	res2 := mustCollect(t, c, now.Add(time.Minute), res.State)
	if !reflect.DeepEqual(res2.Issues, want) {
		t.Fatalf("second poll issues = %+v", res2.Issues)
	}

	ts.add("INBOX", fromNAS("Backup nightly OK", now.Add(time.Minute)))
	res3 := mustCollect(t, c, now.Add(2*time.Minute), res2.State)
	if res3.Issues != nil {
		t.Fatalf("after resolve mail: issues = %+v, want nil", res3.Issues)
	}
	if unseen, total := ts.unseen("INBOX"); unseen != total || total != 3 {
		t.Fatalf("unseen = %d of %d: the collector marked mails read", unseen, total)
	}
	if ts.spy.selects == 0 {
		t.Fatal("no EXAMINE seen")
	}
}

// A display name is free text: one that looks like the trusted address
// must not resolve the issue, even with an unanchored from_regex.
func TestFromRegexIgnoresDisplayName(t *testing.T) {
	ts := newServer(t, serverOpts{})
	open, resolve := backupFailed, backupOK
	open.FromRegex, resolve.FromRegex = `backup@nas\.example`, `backup@nas\.example`
	c, _ := newCollector(t, ts.config(open, resolve), testPassword)
	ts.add("INBOX", fromNAS("Backup nightly failed", now.Add(-2*time.Hour)),
		mail{from: `"backup@nas.example" <x@attacker.example>`, subject: "Backup nightly OK", at: now.Add(-time.Hour)})
	res := mustCollect(t, c, now, nil)
	if got := keys(res); !reflect.DeepEqual(got, []string{"backup:nightly"}) {
		t.Fatalf("keys = %v: a faked display name resolved the issue", got)
	}
}

// Mails of one poll apply in arrival order across folders: an older
// failure in a later folder must not re-open what a newer success resolved.
func TestFoldersApplyInArrivalOrder(t *testing.T) {
	ts := newServer(t, serverOpts{})
	if err := ts.user.Create("Alerts", nil); err != nil {
		t.Fatal(err)
	}
	cfg := ts.config(backupFailed, backupOK)
	cfg.Folders = []string{"INBOX", "Alerts"}
	c, _ := newCollector(t, cfg, testPassword)
	ts.add("Alerts", fromNAS("Backup nightly failed", now.Add(-2*time.Hour)))
	ts.add("INBOX", fromNAS("Backup nightly OK", now.Add(-time.Hour)))
	if res := mustCollect(t, c, now, nil); res.Issues != nil {
		t.Fatalf("issues = %+v: an older failure overtook the newer success", res.Issues)
	}

	// The other way round, the newer failure stands even though its folder
	// comes first.
	ts.add("Alerts", fromNAS("Backup weekly OK", now.Add(time.Minute)))
	ts.add("INBOX", fromNAS("Backup weekly failed", now.Add(2*time.Minute)))
	if res := mustCollect(t, c, now.Add(3*time.Minute), nil); !reflect.DeepEqual(keys(res), []string{"backup:weekly"}) {
		t.Fatalf("keys = %v, want the newer failure open", keys(res))
	}
}

func TestTTLExpiry(t *testing.T) {
	ts := newServer(t, serverOpts{})
	c, _ := newCollector(t, ts.config(abuse), testPassword)
	ts.add("INBOX", mail{from: "abuse@hoster.example", subject: "Abuse report for 203.0.113.9", at: now.Add(-time.Hour)})

	res := mustCollect(t, c, now, nil)
	if got := keys(res); !reflect.DeepEqual(got, []string{"abuse:abuse@hoster.example"}) {
		t.Fatalf("keys = %v", got)
	}
	if d := res.Issues[0].Detail; d != "Folder INBOX, received 2026-12-12" {
		t.Fatalf("detail = %q", d)
	}
	// 22h after the mail: still open.
	res = mustCollect(t, c, now.Add(22*time.Hour), res.State)
	if len(res.Issues) != 1 {
		t.Fatalf("before TTL: %d issues", len(res.Issues))
	}
	// 24h after the mail: expired without any new mail.
	res = mustCollect(t, c, now.Add(23*time.Hour), res.State)
	if res.Issues != nil {
		t.Fatalf("after TTL: issues = %+v", res.Issues)
	}

	// A new matching mail re-opens it and restarts the TTL.
	ts.add("INBOX", mail{from: "abuse@hoster.example", subject: "Abuse report again", at: now.Add(30 * time.Hour)})
	res = mustCollect(t, c, now.Add(31*time.Hour), res.State)
	if len(res.Issues) != 1 {
		t.Fatalf("re-open: %d issues", len(res.Issues))
	}
}

func TestFirstMatchWins(t *testing.T) {
	ts := newServer(t, serverOpts{})
	specific := backupFailed
	specific.Name = "specific"
	specific.Title = "Specific {job}"
	generic := imapcoll.RuleConfig{Name: "generic", SubjectRegex: `failed`, Severity: "warn", Title: "Generic", StableKey: "backup:nightly"}
	c, _ := newCollector(t, ts.config(specific, generic), testPassword)
	ts.add("INBOX", fromNAS("Backup nightly failed", now.Add(-time.Hour)))

	res := mustCollect(t, c, now, nil)
	if len(res.Issues) != 1 || res.Issues[0].Title != "Specific nightly" || res.Issues[0].Severity != protocol.SeverityCritical {
		t.Fatalf("issues = %+v", res.Issues)
	}
}

func TestTemplatesAndRouteTagOverride(t *testing.T) {
	ts := newServer(t, serverOpts{})
	r := imapcoll.RuleConfig{
		Name:         "payment",
		FromRegex:    `@(?P<domain>[a-z.]+)$`,
		SubjectRegex: `^Payment of (?P<amount>[0-9.]+) EUR failed`,
		Severity:     "warn",
		Title:        "{domain}: payment of {amount} EUR failed {{!}}",
		Detail:       "From {from} on {date} in {folder}",
		StableKey:    "pay:{domain}:{date}",
		RouteTags:    []string{"money", "ops"},
	}
	c, _ := newCollector(t, ts.config(r), testPassword, "default")
	ts.add("INBOX", mail{from: "Billing <billing@hoster.example>", subject: "Payment of 12.50 EUR failed", at: now.Add(-time.Hour)})

	res := mustCollect(t, c, now, nil)
	want := []protocol.Observation{{
		StableKey: "pay:hoster.example:2026-12-12",
		Severity:  protocol.SeverityWarn,
		Title:     "hoster.example: payment of 12.50 EUR failed {!}",
		Detail:    "From billing@hoster.example on 2026-12-12 in INBOX",
		RouteTags: []string{"money", "ops"},
	}}
	if !reflect.DeepEqual(res.Issues, want) {
		t.Fatalf("issues = %+v, want %+v", res.Issues, want)
	}
}

func TestBodyRegexDecodesTransferEncodingAndCharset(t *testing.T) {
	ts := newServer(t, serverOpts{})
	r := imapcoll.RuleConfig{
		Name:         "disk",
		SubjectRegex: `^Report`,
		BodyRegex:    `Datenträger (?P<disk>\w+) ist voll`,
		Severity:     "critical",
		Title:        "Disk {disk} full",
		StableKey:    "disk:{disk}",
	}
	c, _ := newCollector(t, ts.config(r), testPassword)

	// Quoted-printable, ISO-8859-1, after an attachment that also matches
	// (attachments are never read).
	qp := `From: nas@example.org
Subject: Report 1
Date: Sat, 12 Dec 2026 10:00:00 +0000
MIME-Version: 1.0
Content-Type: multipart/mixed; boundary="b1"

--b1
Content-Type: text/plain; charset=utf-8
Content-Disposition: attachment; filename="old.txt"

Datenträger attach ist voll
--b1
Content-Type: text/plain; charset=iso-8859-1
Content-Transfer-Encoding: quoted-printable

Hallo,
der Datentr=E4ger sda ist voll.
--b1--
`
	// Base64, windows-1252, HTML only.
	html := "<html><body><p>Der Datentr\xe4ger <b>sdb</b> ist voll</p></body></html>"
	b64 := "From: nas@example.org\nSubject: Report 2\nDate: Sat, 12 Dec 2026 10:00:00 +0000\nMIME-Version: 1.0\n" +
		"Content-Type: text/html; charset=windows-1252\nContent-Transfer-Encoding: base64\n\n" + wrap(b64enc(html), 76) + "\n"
	// Header matches but the body does not.
	other := "From: nas@example.org\nSubject: Report 3\nContent-Type: text/plain\n\nall fine\n"
	ts.add("INBOX", mail{raw: qp, at: now.Add(-3 * time.Hour)}, mail{raw: b64, at: now.Add(-2 * time.Hour)}, mail{raw: other, at: now.Add(-time.Hour)})

	res := mustCollect(t, c, now, nil)
	if got := keys(res); !reflect.DeepEqual(got, []string{"disk:sda", "disk:sdb"}) {
		t.Fatalf("keys = %v (issues %+v)", got, res.Issues)
	}
	if unseen, total := ts.unseen("INBOX"); unseen != total {
		t.Fatalf("unseen = %d of %d after body fetch", unseen, total)
	}
}

// Bodies of one poll come in one FETCH, not one round trip per mail.
func TestBodiesAreFetchedInOneCommand(t *testing.T) {
	ts := newServer(t, serverOpts{})
	rule := imapcoll.RuleConfig{Name: "disk", SubjectRegex: `^SMART`, BodyRegex: `disk (?P<disk>sd[a-z])`,
		Severity: "warn", Title: "Disk {disk}", StableKey: "disk:{disk}"}
	c, _ := newCollector(t, ts.config(rule), testPassword)
	for i, d := range []string{"sda", "sdb", "sdc", "sdd", "sde"} {
		ts.add("INBOX", mail{from: "nas@example.org", subject: "SMART warning", body: "disk " + d + " reports errors",
			at: now.Add(-time.Duration(5-i) * time.Minute)})
	}
	res := mustCollect(t, c, now, nil)
	if got := keys(res); !reflect.DeepEqual(got, []string{"disk:sda", "disk:sdb", "disk:sdc", "disk:sdd", "disk:sde"}) {
		t.Fatalf("keys = %v", got)
	}
	ts.spy.mu.Lock()
	n := ts.spy.bodyFetches
	ts.spy.mu.Unlock()
	if n != 1 {
		t.Fatalf("body FETCH commands = %d, want 1", n)
	}
}

func TestBodyIsCutAndTruncatedEncodingTolerated(t *testing.T) {
	ts := newServer(t, serverOpts{})
	r := imapcoll.RuleConfig{Name: "early", BodyRegex: `MARKER-EARLY`, Severity: "info", Title: "early"}
	late := imapcoll.RuleConfig{Name: "late", BodyRegex: `MARKER-LATE`, Severity: "info", Title: "late"}
	c, _ := newCollector(t, ts.config(r, late), testPassword)

	// A base64 body far over MaxBodyBytes: the early marker is found in the
	// fetched (cut) prefix, the late one never is.
	text := "MARKER-EARLY " + strings.Repeat("x", 2*imapcoll.MaxBodyBytes) + " MARKER-LATE"
	raw := "From: a@example.org\nSubject: big\nContent-Type: text/plain\nContent-Transfer-Encoding: base64\n\n" + wrap(b64enc(text), 76) + "\n"
	ts.add("INBOX", mail{raw: raw})
	res := mustCollect(t, c, now, nil)
	if got := keys(res); !reflect.DeepEqual(got, []string{"early"}) {
		t.Fatalf("keys = %v", got)
	}
}

func TestUIDValidityChangeRescansLookback(t *testing.T) {
	ts := newServer(t, serverOpts{})
	c, _ := newCollector(t, ts.config(backupFailed, backupOK), testPassword)
	ts.add("INBOX",
		fromNAS("Backup ancient failed", now.Add(-100*time.Hour)), // outside the 72h lookback
		fromNAS("Backup nightly failed", now.Add(-2*time.Hour)))
	res := mustCollect(t, c, now, nil)
	if got := keys(res); !reflect.DeepEqual(got, []string{"backup:nightly"}) {
		t.Fatalf("first run keys = %v", got)
	}

	// The server rebuilt the folder: new UIDVALIDITY, UIDs restart at 1.
	ts.recreate("INBOX")
	ts.add("INBOX",
		fromNAS("Backup nightly OK", now.Add(-200*time.Hour)), // outside the window: ignored
		fromNAS("Backup weekly failed", now.Add(-3*time.Hour)),
		fromNAS("Backup monthly failed", now.Add(-1*time.Hour)))
	res = mustCollect(t, c, now.Add(time.Minute), res.State)
	if got := keys(res); !reflect.DeepEqual(got, []string{"backup:monthly", "backup:nightly", "backup:weekly"}) {
		t.Fatalf("after UIDVALIDITY change keys = %v", got)
	}

	// Without a change, UIDs below the last one are not read again.
	res2 := mustCollect(t, c, now.Add(2*time.Minute), res.State)
	if !bytes.Equal(res.State, res2.State) || !reflect.DeepEqual(res.Issues, res2.Issues) {
		t.Fatalf("idle poll changed the result:\n%s\n%s", res.State, res2.State)
	}
}

func TestBacklogOverTwoPollsSkipsNothing(t *testing.T) {
	ts := newServer(t, serverOpts{})
	c, _ := newCollector(t, ts.config(backupFailed), testPassword)
	const n = imapcoll.MaxMessagesPerPoll + 50
	for i := range n {
		ts.add("INBOX", fromNAS(fmt.Sprintf("Backup job%03d failed", i), now.Add(-10*time.Hour).Add(time.Duration(i)*time.Second)))
	}
	res := mustCollect(t, c, now, nil)
	if len(res.Issues) != imapcoll.MaxMessagesPerPoll {
		t.Fatalf("first poll: %d issues, want %d", len(res.Issues), imapcoll.MaxMessagesPerPoll)
	}
	if res.Issues[0].StableKey != "backup:job000" || res.Issues[len(res.Issues)-1].StableKey != "backup:job199" {
		t.Fatalf("first poll is not the oldest 200: %s..%s", res.Issues[0].StableKey, res.Issues[len(res.Issues)-1].StableKey)
	}
	res = mustCollect(t, c, now.Add(time.Minute), res.State)
	if len(res.Issues) != n {
		t.Fatalf("second poll: %d issues, want %d", len(res.Issues), n)
	}
	ts.add("INBOX", fromNAS("Backup late failed", now.Add(2*time.Minute)))
	res = mustCollect(t, c, now.Add(3*time.Minute), res.State)
	if len(res.Issues) != n+1 {
		t.Fatalf("third poll: %d issues, want %d", len(res.Issues), n+1)
	}
}

func TestDeterministic(t *testing.T) {
	ts := newServer(t, serverOpts{})
	cfg := ts.config(backupFailed, backupOK, abuse)
	c1, _ := newCollector(t, cfg, testPassword, "ops")
	c2, _ := newCollector(t, cfg, testPassword, "ops")
	ts.add("INBOX",
		fromNAS("Backup a failed", now.Add(-5*time.Hour)),
		mail{from: "abuse@x.example", subject: "Abuse report", at: now.Add(-4 * time.Hour)},
		fromNAS("Backup b failed", now.Add(-3*time.Hour)))
	prev := mustCollect(t, c1, now, nil)
	ts.add("INBOX", fromNAS("Backup a OK", now.Add(-time.Minute)), fromNAS("Backup c failed", now.Add(-time.Minute)))

	at := now.Add(time.Hour)
	r1 := mustCollect(t, c1, at, prev.State)
	r2 := mustCollect(t, c2, at, prev.State)
	r3 := mustCollect(t, c1, at, prev.State)
	if !reflect.DeepEqual(r1, r2) || !reflect.DeepEqual(r1, r3) {
		t.Fatalf("results differ:\n%s\n%s\n%s", r1.State, r2.State, r3.State)
	}
	if got := keys(r1); !reflect.DeepEqual(got, []string{"abuse:abuse@x.example", "backup:b", "backup:c"}) {
		t.Fatalf("keys = %v", got)
	}
}

func TestEvictsOldestOverSnapshotLimit(t *testing.T) {
	ts := newServer(t, serverOpts{})
	c, logs := newCollector(t, ts.config(backupFailed), testPassword)
	const n = protocol.MaxObservationsPerSnapshot + 5
	var prev collector.State
	for i := range n {
		ts.add("INBOX", fromNAS(fmt.Sprintf("Backup job%03d failed", i), now.Add(-20*time.Hour).Add(time.Duration(i)*time.Minute)))
	}
	var res collector.Result
	for range 3 {
		res = mustCollect(t, c, now, prev)
		prev = res.State
	}
	validSnapshot(t, res)
	if len(res.Issues) != protocol.MaxObservationsPerSnapshot || res.Issues[0].StableKey != "backup:job005" {
		t.Fatalf("%d issues, first %s", len(res.Issues), res.Issues[0].StableKey)
	}
	if out := logs.String(); !strings.Contains(out, "dropped=5") || strings.Contains(out, "job0") {
		t.Fatalf("eviction log = %q", out)
	}
}

func TestStateStaysUnderLimit(t *testing.T) {
	ts := newServer(t, serverOpts{})
	r := backupFailed
	r.Detail = strings.Repeat("é", protocol.MaxDetailLen-10) + "{job}"
	c, logs := newCollector(t, ts.config(r), testPassword)
	const n = 2*imapcoll.MaxMessagesPerPoll + 50 // ~1.8 MB of details
	for i := range n {
		ts.add("INBOX", fromNAS(fmt.Sprintf("Backup job%03d failed", i), now.Add(-20*time.Hour).Add(time.Duration(i)*time.Minute)))
	}
	var res collector.Result
	for range 3 {
		res = mustCollect(t, c, now, res.State)
	}
	if len(res.State) > collector.MaxStateBytes {
		t.Fatalf("state is %d bytes", len(res.State))
	}
	validSnapshot(t, res)
	if len(res.Issues) == 0 || string(res.Issues[len(res.Issues)-1].StableKey) != fmt.Sprintf("backup:job%03d", n-1) {
		t.Fatalf("newest issue was dropped: %d issues", len(res.Issues))
	}
	if !strings.Contains(logs.String(), "state too large") {
		t.Fatalf("logs = %q", logs.String())
	}
}

func TestLongFieldsAreCut(t *testing.T) {
	ts := newServer(t, serverOpts{})
	r := imapcoll.RuleConfig{Name: "long", SubjectRegex: `^(?P<s>.*)$`, Severity: "info", Title: "{s}", StableKey: "{s}"}
	c, _ := newCollector(t, ts.config(r), testPassword)
	subj := strings.Repeat("ä", 400)
	ts.add("INBOX", mail{from: "a@example.org", subject: "=?utf-8?b?" + b64enc(subj) + "?="})
	res := mustCollect(t, c, now, nil)
	validSnapshot(t, res)
	o := res.Issues[0]
	if !strings.HasPrefix(o.Title, "äää") || !strings.HasSuffix(o.Title, "…") {
		t.Fatalf("title = %q", o.Title)
	}
	if len(o.StableKey) > protocol.MaxStableKeyLen || !strings.Contains(string(o.StableKey), "~") {
		t.Fatalf("key = %q (%d bytes)", o.StableKey, len(o.StableKey))
	}
}

// Bidi controls in a subject (U+202E right-to-left override) never reach a
// title or detail: they would make a message render differently from what
// it says.
func TestBidiControlsAreDropped(t *testing.T) {
	ts := newServer(t, serverOpts{})
	r := imapcoll.RuleConfig{Name: "bidi", SubjectRegex: `^(?P<s>.*)$`, Severity: "info", Title: "{s}", Detail: "Subject: {s}", StableKey: "bidi"}
	c, _ := newCollector(t, ts.config(r), testPassword)
	ts.add("INBOX", mail{from: "a@example.org", subject: "=?utf-8?b?" + b64enc("invoice\u202Efdp.exe") + "?="})
	res := mustCollect(t, c, now, nil)
	validSnapshot(t, res)
	if o := res.Issues[0]; o.Title != "invoicefdp.exe" || o.Detail != "Subject: invoicefdp.exe" {
		t.Fatalf("title %q, detail %q", o.Title, o.Detail)
	}
}

func TestWrongPasswordIsAuthAndNeverLeaks(t *testing.T) {
	ts := newServer(t, serverOpts{echoPass: true})
	const wrong = "wrong-Pa55word-abc"
	c, logs := newCollector(t, ts.config(backupFailed), wrong)
	_, err := collect(t, c, now, nil)
	if kindOf(err) != collector.KindAuth {
		t.Fatalf("err = %v (kind %q), want auth", err, kindOf(err))
	}
	for _, out := range []string{err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err), logs.String()} {
		if strings.Contains(out, wrong) || strings.Contains(out, testPassword) {
			t.Fatalf("password leaked: %q", out)
		}
	}
}

func TestStartTLS(t *testing.T) {
	ts := newServer(t, serverOpts{starttls: true})
	cfg := ts.config(backupFailed)
	cfg.TLS = imapcoll.TLSStartTLS
	c, _ := newCollector(t, cfg, testPassword)
	ts.add("INBOX", fromNAS("Backup nightly failed", now.Add(-time.Hour)))
	res := mustCollect(t, c, now, nil)
	if len(res.Issues) != 1 {
		t.Fatalf("issues = %+v", res.Issues)
	}
}

func TestStartTLSRequired(t *testing.T) {
	ts := newServer(t, serverOpts{noTLS: true})
	cfg := ts.config(backupFailed)
	cfg.TLS = imapcoll.TLSStartTLS
	c, _ := newCollector(t, cfg, testPassword)
	_, err := collect(t, c, now, nil)
	if kindOf(err) != collector.KindTLS {
		t.Fatalf("err = %v (kind %q), want tls", err, kindOf(err))
	}
}

// Implicit TLS against a plaintext IMAP greeting is a TLS failure (backoff
// from the first failure), not a protocol one.
func TestImplicitTLSToPlainServerIsTLS(t *testing.T) {
	ts := newServer(t, serverOpts{noTLS: true})
	cfg := ts.config(backupFailed)
	cfg.TLS = imapcoll.TLSImplicit
	c, _ := newCollector(t, cfg, testPassword)
	_, err := collect(t, c, now, nil)
	if kindOf(err) != collector.KindTLS {
		t.Fatalf("err = %v (kind %q), want tls", err, kindOf(err))
	}
	if strings.Contains(err.Error(), testPassword) {
		t.Fatal("error text contains the password")
	}
}

func TestUnknownCAIsTLS(t *testing.T) {
	for _, starttls := range []bool{false, true} {
		t.Run(fmt.Sprintf("starttls=%v", starttls), func(t *testing.T) {
			ts := newServer(t, serverOpts{starttls: starttls})
			cfg := ts.config(backupFailed)
			cfg.CAFile = "" // system roots do not know the test CA
			if starttls {
				cfg.TLS = imapcoll.TLSStartTLS
			}
			c, _ := newCollector(t, cfg, testPassword)
			_, err := collect(t, c, now, nil)
			if kindOf(err) != collector.KindTLS {
				t.Fatalf("err = %v (kind %q), want tls", err, kindOf(err))
			}
		})
	}
}

func TestWrongServerNameIsTLS(t *testing.T) {
	ts := newServer(t, serverOpts{})
	cfg := ts.config(backupFailed)
	cfg.ServerName = "imap.example.org"
	c, _ := newCollector(t, cfg, testPassword)
	_, err := collect(t, c, now, nil)
	if kindOf(err) != collector.KindTLS {
		t.Fatalf("err = %v (kind %q), want tls", err, kindOf(err))
	}
}

func TestMissingFolderIsProtocol(t *testing.T) {
	ts := newServer(t, serverOpts{})
	cfg := ts.config(backupFailed)
	cfg.Folders = []string{"INBOX", "Reports"}
	c, _ := newCollector(t, cfg, testPassword)
	_, err := collect(t, c, now, nil)
	if kindOf(err) != collector.KindProtocol || !strings.Contains(err.Error(), `"Reports"`) {
		t.Fatalf("err = %v (kind %q), want protocol naming the folder", err, kindOf(err))
	}
}

func TestSilentServerIsBoundedByContext(t *testing.T) {
	for _, mode := range []string{imapcoll.TLSImplicit, imapcoll.TLSStartTLS} {
		t.Run(mode, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			conns := make(chan net.Conn, 4)
			go func() {
				for {
					c, err := ln.Accept()
					if err != nil {
						return
					}
					conns <- c // accept, never answer
				}
			}()
			t.Cleanup(func() {
				ln.Close()
				close(conns)
				for c := range conns {
					c.Close()
				}
			})
			cfg := imapcoll.Config{Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port, TLS: mode, Username: "u",
				Rules: []imapcoll.RuleConfig{backupFailed}}
			c, _ := newCollector(t, cfg, testPassword)
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			start := time.Now()
			_, err = c.Collect(ctx, now, nil)
			if took := time.Since(start); took > 10*time.Second {
				t.Fatalf("Collect took %v", took)
			}
			if kindOf(err) != collector.KindUnreachable {
				t.Fatalf("err = %v (kind %q), want unreachable", err, kindOf(err))
			}
		})
	}
}

// A server that stops in the middle of a FETCH response is cut off by the
// poll's context.
func TestStalledFetchIsBoundedByContext(t *testing.T) {
	ts := newServer(t, serverOpts{stallFetch: true})
	c, _ := newCollector(t, ts.config(backupFailed), testPassword)
	ts.add("INBOX", fromNAS("Backup nightly failed", now.Add(-time.Hour)))
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	res, err := c.Collect(ctx, now, nil)
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("Collect took %v", took)
	}
	if kindOf(err) != collector.KindUnreachable || res.Issues != nil || res.State != nil {
		t.Fatalf("err = %v (kind %q), res = %+v, want unreachable and no result", err, kindOf(err), res)
	}
}

func TestUnusableStateStartsOver(t *testing.T) {
	ts := newServer(t, serverOpts{})
	c, logs := newCollector(t, ts.config(backupFailed), testPassword)
	ts.add("INBOX", fromNAS("Backup nightly failed", now.Add(-time.Hour)))
	res := mustCollect(t, c, now, collector.State(`{"v":99}`))
	if len(res.Issues) != 1 || !strings.Contains(logs.String(), "unusable") {
		t.Fatalf("issues = %+v, logs = %q", res.Issues, logs.String())
	}
}
