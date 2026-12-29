package hostupdate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/agent/ingest"
	"github.com/zeroaggro/zeroaggro/internal/boundary/monorepotest"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// reportConfig is the config of a reporting cloud updater.
func reportConfig(t *testing.T) Config {
	t.Helper()
	cfg, err := ParseConfig([]byte(fullConfig))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// post is one request a fakeTransport got.
type post struct {
	url, token string
	batch      protocol.Batch
}

// fakeTransport records requests and answers per URL prefix.
type fakeTransport struct {
	mu    sync.Mutex
	posts []post
	// fail returns the error for a URL (nil: accepted).
	fail func(url string) error
	// block makes every Post wait for its context.
	block bool
}

func (f *fakeTransport) Post(ctx context.Context, url, token string, body []byte) error {
	var b protocol.Batch
	if err := json.Unmarshal(body, &b); err != nil {
		return err
	}
	f.mu.Lock()
	f.posts = append(f.posts, post{url: url, token: token, batch: b})
	f.mu.Unlock()
	if f.block {
		<-ctx.Done()
		return ctx.Err()
	}
	if f.fail != nil {
		return f.fail(url)
	}
	return nil
}

func (f *fakeTransport) urls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, p := range f.posts {
		out = append(out, p.url)
	}
	return out
}

func noSleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

func healthyResult() Result {
	return Result{Outcome: OutcomeOK, Status: Status{
		Component: "cloud", Mode: protocol.UpdateModeAuto, Channel: "edge", State: protocol.UpdateStateUpToDate,
		CurrentVersion: "v1.2.0", CheckedAt: testNow.Add(-time.Minute),
	}}
}

func TestReportBatchShape(t *testing.T) {
	cfg := reportConfig(t)
	b, err := ReportBatch(cfg, healthyResult(), "v0.9.1", testNow)
	if err != nil {
		t.Fatal(err)
	}
	hb := b.Heartbeat
	if hb.AgentVersion != "v0.9.1" || hb.Hostname != "vps2.example.net" || hb.IntervalSec != 10800 || hb.ActiveEndpoint != "" {
		t.Fatalf("heartbeat %+v", hb)
	}
	u := hb.Update
	if u == nil || u.Component != "cloud" || u.CurrentVersion != "v1.2.0" || u.Mode != protocol.UpdateModeAuto ||
		u.Channel != "edge" || u.State != protocol.UpdateStateUpToDate || u.LastCheckAt == nil || !u.LastCheckAt.Equal(testNow.Add(-time.Minute)) {
		t.Fatalf("update %+v", u)
	}
	if len(b.Snapshots) != 1 || b.Snapshots[0].SourceID != "vps2.example.net/updater-cloud" || b.Snapshots[0].Issues == nil || len(b.Snapshots[0].Issues) != 0 {
		t.Fatalf("snapshots %+v", b.Snapshots)
	}
	// An empty snapshot encodes as [], which resolves earlier issues.
	js, _ := json.Marshal(b.Snapshots[0])
	if !strings.Contains(string(js), `"observations":[]`) && !strings.Contains(string(js), `"issues":[]`) {
		t.Fatalf("snapshot %s", js)
	}
	// The source never collides with the agent's "<host>/update".
	if strings.HasSuffix(string(b.Snapshots[0].SourceID), "/update") {
		t.Fatal("agent source name")
	}
}

func TestReportObservations(t *testing.T) {
	failed := func(code string) Result {
		r := healthyResult()
		r.Outcome, r.Status.State, r.Status.LastError = OutcomeFailed, protocol.UpdateStateError, code
		return r
	}
	rolledBack := healthyResult()
	rolledBack.Outcome = OutcomeRolledBack
	rolledBack.Status.State, rolledBack.Status.LastError, rolledBack.Status.RolledBackFrom = protocol.UpdateStateRolledBack, "not_ready", "v1.3.0"
	rolledBack.LastRollback = &Rollback{From: "v1.3.0", To: "v1.2.0", Reason: "not_ready", At: testNow}
	rollbackFailed := failed(codeRollbackFailed)
	rollbackFailed.LastRollback = rolledBack.LastRollback
	swapFailed := failed(codeSwapFailed)
	swapFailed.LastRollback = rolledBack.LastRollback
	restored := rolledBack
	restored.Status.LastError = codeRolledBackRestored
	restored.FailedDatabases = []DBName{"zeroaggro_failed_v1_3_0"}
	keptAfterwards := healthyResult()
	keptAfterwards.FailedDatabases = restored.FailedDatabases
	// A standby that skips a release the primary rolled back.
	skipped := healthyResult()
	skipped.Status.State, skipped.Status.LastError = protocol.UpdateStateRolledBack, codeVersionFailed
	skipped.LastRollback = &Rollback{From: "v1.3.0", To: "v1.2.0", Reason: reasonPrimaryRolledBack, At: testNow}

	for name, tc := range map[string]struct {
		res  Result
		keys []protocol.StableKey
		sev  protocol.Severity
	}{
		"healthy":          {healthyResult(), nil, ""},
		"unreachable feed": {failed("feed_unreachable"), nil, ""},
		"expired feed":     {failed("expired"), nil, ""},
		"rolled back":      {rolledBack, []protocol.StableKey{keyRollback}, protocol.SeverityWarn},
		"rollback failed":  {rollbackFailed, []protocol.StableKey{keyRollback, keyRollbackFailed}, protocol.SeverityCritical},
		"plain mismatch":   {failed(codeComposePlainMismatch), []protocol.StableKey{keyRefused}, protocol.SeverityWarn},
		"readiness":        {failed(codeReadinessMismatch), []protocol.StableKey{keyRefused}, protocol.SeverityWarn},
		"corrupt state":    {failed(codeStateCorrupt), []protocol.StableKey{keyState}, protocol.SeverityWarn},
		"bad signature":    {failed("invalid_signature"), []protocol.StableKey{keyFeedRejected}, protocol.SeverityWarn},
		"backup failed":    {failed(codeBackupFailed), []protocol.StableKey{keyFailed}, protocol.SeverityWarn},
		"unknown code":     {failed("something_new"), []protocol.StableKey{keyFailed}, protocol.SeverityWarn},
		"swap failed":      {swapFailed, []protocol.StableKey{keyRollback, keySwapFailed}, protocol.SeverityCritical},
		"restored":         {restored, []protocol.StableKey{keyFailedDatabase, keyRollback}, protocol.SeverityCritical},
		"db kept":          {keptAfterwards, []protocol.StableKey{keyFailedDatabase}, protocol.SeverityCritical},
		"no disk space":    {failed(codeNoDiskSpace), []protocol.StableKey{keyRefused}, protocol.SeverityWarn},
		"snapshot exists":  {failed(codeSnapshotExists), []protocol.StableKey{keyRefused}, protocol.SeverityWarn},
		"snapshot failed":  {failed(codeSnapshotFailed), []protocol.StableKey{keyFailed}, protocol.SeverityWarn},
		"stop failed":      {failed(codeStopFailed), []protocol.StableKey{keyFailed}, protocol.SeverityWarn},
		"interrupted":      {failed(codeInterrupted), nil, ""},
		"switch cut off":   {failed(codeSwitchCutOff), []protocol.StableKey{keyFailed}, protocol.SeverityCritical},
		"standby skips":    {skipped, []protocol.StableKey{keyRollback}, protocol.SeverityWarn},
		"rollback unsafe": {func() Result {
			r := healthyResult()
			r.Status.State, r.Status.LastError, r.Status.AvailableVersion = protocol.UpdateStateAvailable, codeRollbackUnsafeUnconfigured, "v2.0.0"
			return r
		}(), []protocol.StableKey{keyRollbackUnsafe}, protocol.SeverityWarn},
		"available, no err": {func() Result {
			r := healthyResult()
			r.Status.State, r.Status.AvailableVersion = protocol.UpdateStateAvailable, "v2.0.0"
			return r
		}(), nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			b, err := ReportBatch(reportConfig(t), tc.res, "v0.9.1", testNow)
			if err != nil {
				t.Fatal(err)
			}
			obs := b.Snapshots[0].Issues
			var keys []protocol.StableKey
			worst := protocol.Severity("")
			for _, o := range obs {
				keys = append(keys, o.StableKey)
				if worst == "" || o.Severity == protocol.SeverityCritical {
					worst = o.Severity
				}
				if !strings.HasPrefix(o.Title, "Cloud ") {
					t.Errorf("title %q", o.Title)
				}
			}
			if !slices.Equal(keys, tc.keys) || worst != tc.sev {
				t.Fatalf("observations %+v, want keys %v severity %q", obs, tc.keys, tc.sev)
			}
			// The same fault gives the same text, so a standing issue does
			// not notify again; the error text never reaches the receivers.
			again, _ := ReportBatch(reportConfig(t), tc.res, "v0.9.1", testNow.Add(time.Hour))
			if !reflect.DeepEqual(again.Snapshots[0].Issues, obs) {
				t.Fatal("observations depend on the time")
			}
		})
	}
}

func TestSendReportPrimary(t *testing.T) {
	cfg := reportConfig(t)
	tr := &fakeTransport{}
	if err := SendReport(context.Background(), ReportOptions{Config: cfg, Result: healthyResult(), Version: "v0.9.1", Transport: tr, Sleep: noSleep}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"https://in.example.com" + ingest.IngestPath,
		"https://in.example.com" + ingest.HeartbeatPath,
		"https://relay.example.net:8443" + ingest.HeartbeatPath,
	}
	if got := tr.urls(); !slices.Equal(got, want) {
		t.Fatalf("posts %v, want %v", got, want)
	}
	for _, p := range tr.posts {
		wantTok := "za_primary_secret"
		if strings.HasPrefix(p.url, "https://relay.") {
			wantTok = "za_fallback_secret"
			// The mirror tells the relay the cloud holds the current issues.
			if p.batch.Heartbeat.ActiveEndpoint != protocol.ActiveEndpointPrimary {
				t.Errorf("mirror stamp %q", p.batch.Heartbeat.ActiveEndpoint)
			}
		}
		if p.token != wantTok {
			t.Errorf("%s got token %q", p.url, p.token)
		}
		if p.batch.Heartbeat.Update == nil || p.batch.Heartbeat.Update.Component != "cloud" {
			t.Errorf("%s: no update status", p.url)
		}
	}
}

func TestSendReportFallsBack(t *testing.T) {
	cfg := reportConfig(t)
	tr := &fakeTransport{fail: func(url string) error {
		if strings.HasPrefix(url, "https://in.example.com") {
			return &ingest.HTTPError{Status: 503}
		}
		return nil
	}}
	var logs bytes.Buffer
	err := SendReport(context.Background(), ReportOptions{
		Config: cfg, Result: healthyResult(), Version: "v0.9.1", Transport: tr, Sleep: noSleep,
		Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	if err != nil {
		t.Fatal(err)
	}
	urls := tr.urls()
	last := urls[len(urls)-1]
	if last != "https://relay.example.net:8443"+ingest.IngestPath || slices.Contains(urls, "https://relay.example.net:8443"+ingest.HeartbeatPath) {
		t.Fatalf("posts %v", urls)
	}
	if tr.posts[len(tr.posts)-1].batch.Heartbeat.ActiveEndpoint != protocol.ActiveEndpointFallback {
		t.Fatal("the fallback batch is not stamped")
	}
	if strings.Contains(logs.String(), "secret") {
		t.Fatalf("a token reached the log: %s", logs.String())
	}
}

func TestSendReportBoundedAndQuiet(t *testing.T) {
	cfg := reportConfig(t)
	// A receiver that never answers: ctx bounds the report.
	tr := &fakeTransport{block: true}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := SendReport(ctx, ReportOptions{Config: cfg, Result: healthyResult(), Transport: tr, Sleep: noSleep}); err == nil {
		t.Fatal("a hung receiver reported success")
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("the report took %s", d)
	}

	// Busy and disabled send nothing.
	tr = &fakeTransport{}
	busy := healthyResult()
	busy.Outcome = OutcomeBusy
	if err := SendReport(context.Background(), ReportOptions{Config: cfg, Result: busy, Transport: tr}); err != nil || len(tr.posts) != 0 {
		t.Fatalf("busy: %v %v", err, tr.urls())
	}
	cfg.Report = Report{Disabled: true}
	if err := SendReport(context.Background(), ReportOptions{Config: cfg, Result: healthyResult(), Transport: tr}); err != nil || len(tr.posts) != 0 {
		t.Fatalf("disabled: %v %v", err, tr.urls())
	}
}

func TestSendReportFailureIsOnlyAnError(t *testing.T) {
	cfg := reportConfig(t)
	tr := &fakeTransport{fail: func(string) error { return errors.New("connection refused") }}
	err := SendReport(context.Background(), ReportOptions{Config: cfg, Result: healthyResult(), Transport: tr, Sleep: noSleep})
	if err == nil {
		t.Fatal("no error")
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatalf("the error carries a token: %v", err)
	}
}

// The token never reaches status.json: the run persists Status, which has
// no field for it, and a full run with a reporting config shows that.
func TestStatusFileHasNoToken(t *testing.T) {
	e := newEnv(t)
	e.cfg.Report = reportConfig(t).Report
	e.publish("v1.1.0", 'b')
	e.expect(e.run(), OutcomeOK, protocol.UpdateStateUpToDate, "")
	entries, err := os.ReadDir(e.cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, de := range entries {
		data, err := os.ReadFile(filepath.Join(e.cfg.StateDir, de.Name()))
		if err != nil {
			continue
		}
		if bytes.Contains(data, []byte("secret")) {
			t.Fatalf("%s holds a token: %s", de.Name(), data)
		}
	}
}

// Each refusal says what it means: the codes that are not about who can
// change the host's files have their own text, and every text fits the
// observation limits.
func TestRefusedDetails(t *testing.T) {
	for _, component := range []string{update.ComponentCloud, update.ComponentRelay} {
		t.Run(component, func(t *testing.T) { testRefusedDetails(t, docsFor(component)) })
	}
}

func testRefusedDetails(t *testing.T, docs opsDocs) {
	refusedDetail := func(code string) string { return refusedDetail(docs, code) }
	trust := refusedDetail(codeComposeInsecure)
	seen := map[string]string{}
	for code, kind := range faultKinds {
		if kind != faultRefused {
			continue
		}
		d := refusedDetail(code)
		switch code {
		case codeComposeInsecure, codeDockerInsecure, codeBinaryInsecure:
			if d != trust {
				t.Errorf("%s: %q", code, d)
			}
			continue
		case codeUnknownImage, codeUnknownVersion:
			continue
		}
		if d == trust {
			t.Errorf("%s has the trust checks' text", code)
		}
		if other, ok := seen[d]; ok {
			t.Errorf("%s and %s share %q", code, other, d)
		}
		seen[d] = code
	}
	for code, want := range map[string]string{
		codeNoTrustedKeys:        "signing key",
		codeNoContainer:          "no container",
		codeRepositoryMismatch:   "repository",
		codeComposePlainMismatch: "COMPOSE_FILE",
		codeReadinessMismatch:    "readiness_status",
	} {
		if !strings.Contains(refusedDetail(code), want) {
			t.Errorf("%s: %q does not mention %q", code, refusedDetail(code), want)
		}
	}
}

// faultResults is one result for each text the report has: every fault
// code, a rollback, a kept database and each rollback-unsafe state.
// standby holds the results only a cloud standby has.
func faultResults() (all, standby []Result) {
	failed := func(code string) Result {
		r := healthyResult()
		r.Outcome, r.Status.State, r.Status.LastError = OutcomeFailed, protocol.UpdateStateError, code
		r.Status.AvailableVersion, r.Status.RolledBackFrom = "v1.3.0", "v1.3.0"
		return r
	}
	for code := range faultKinds {
		all = append(all, failed(code))
	}
	for _, code := range []string{codeRollbackFailed, codeSwapFailed, codeRestoredUnverified, codeSwitchCutOff, "something_new"} {
		all = append(all, failed(code))
	}
	rolledBack := healthyResult()
	rolledBack.LastRollback = &Rollback{From: "v1.3.0", To: "v1.2.0", Reason: "not_ready", At: testNow}
	rolledBack.FailedDatabases = []DBName{"zeroaggro_failed_v1_3_0"}
	all = append(all, rolledBack)
	for _, code := range []string{codeRollbackUnsafeUnconfigured, codeRollbackPointUnsupported, codeUnsafeBackoff} {
		r := healthyResult()
		r.Status.State, r.Status.LastError, r.Status.AvailableVersion = protocol.UpdateStateAvailable, code, "v2.0.0"
		all = append(all, r)
	}
	all = append(all, selfResults()...)
	skipped := healthyResult()
	skipped.LastRollback = &Rollback{From: "v1.3.0", To: "v1.2.0", Reason: reasonPrimaryRolledBack, At: testNow}
	waits := healthyResult()
	waits.Status.State, waits.Status.LastError, waits.Status.AvailableVersion = protocol.UpdateStateAvailable, codeStandbyWaits, "v2.0.0"
	return all, []Result{skipped, waits, failed(codeStandbyRunsFailed)}
}

// selfResults are healthy service runs with every self-update code, and
// both kinds of self rollback.
func selfResults() []Result {
	var out []Result
	for _, code := range []string{codeSelfStateDir, codeSelfStateDirInsecure, codeSelfStateCorrupt, codeSelfLockFailed, codeSelfBusy,
		codeSelfWaitsForService, codeSelfInContainer, codeSelfNotInstalled, codeSelfUnguarded, codeSelfBinaryInsecure,
		codeSelfVersionFailed, codeSelfDownloadFailed, codeSelfHashMismatch, codeSelfSizeMismatch, codeSelfCheckFailed,
		codeSelfCheckTimeout, codeSelfSwapFailed, codeSelfUnversioned, codeSelfConfigInvalid, "feed_unreachable"} {
		r := healthyResult()
		r.Status.Self = &SelfStatus{State: protocol.UpdateStateError, LastError: code, CurrentVersion: "v1.2.0", AvailableVersion: "v1.3.0"}
		out = append(out, r)
	}
	for _, reason := range []string{reasonSelfCheck, reasonStartFailed} {
		r := healthyResult()
		r.Status.Self = &SelfStatus{State: protocol.UpdateStateRolledBack, LastError: codeSelfVersionFailed, CurrentVersion: "v1.2.0", RolledBackFrom: "v1.3.0"}
		r.SelfRollback = &Rollback{From: "v1.3.0", To: "v1.2.0", Reason: reason, At: testNow}
		out = append(out, r)
	}
	return out
}

// TestReportSelfObservations: the updater's own update has issues of its
// own, apart from the service's; reported-only states are none.
func TestReportSelfObservations(t *testing.T) {
	self := func(state protocol.UpdateState, code string) Result {
		r := healthyResult()
		r.Status.Self = &SelfStatus{State: state, LastError: code, CurrentVersion: "v1.2.0", AvailableVersion: "v1.3.0"}
		return r
	}
	guardFailed := self(protocol.UpdateStateUpToDate, "")
	guardFailed.Status.Self.GuardError = codeSelfGuardFailed
	rolledBack := self(protocol.UpdateStateRolledBack, codeSelfVersionFailed)
	rolledBack.SelfRollback = &Rollback{From: "v1.3.0", To: "v1.2.0", Reason: reasonStartFailed, At: testNow}
	for name, tc := range map[string]struct {
		res  Result
		keys []protocol.StableKey
	}{
		"no self step":  {healthyResult(), nil},
		"verifying":     {self(protocol.UpdateStateVerifying, ""), nil},
		"notify":        {self(protocol.UpdateStateAvailable, ""), nil},
		"sidecar":       {self(protocol.UpdateStateAvailable, codeSelfInContainer), nil},
		"busy":          {self(protocol.UpdateStateDeferred, codeSelfBusy), nil},
		"service first": {self(protocol.UpdateStateDeferred, codeSelfWaitsForService), nil},
		"feed":          {self(protocol.UpdateStateError, "feed_unreachable"), nil},
		"unguarded":     {self(protocol.UpdateStateAvailable, codeSelfUnguarded), []protocol.StableKey{keySelfRefused}},
		"not installed": {self(protocol.UpdateStateAvailable, codeSelfNotInstalled), []protocol.StableKey{keySelfRefused}},
		"insecure":      {self(protocol.UpdateStateError, codeSelfBinaryInsecure), []protocol.StableKey{keySelfRefused}},
		"hash":          {self(protocol.UpdateStateError, codeSelfHashMismatch), []protocol.StableKey{keySelfFailed}},
		"corrupt":       {self(protocol.UpdateStateError, codeSelfStateCorrupt), []protocol.StableKey{keySelfFailed}},
		"unversioned":   {self(protocol.UpdateStateIdle, codeSelfUnversioned), []protocol.StableKey{keySelfRefused}},
		"config":        {self(protocol.UpdateStateError, codeSelfConfigInvalid), []protocol.StableKey{keySelfFailed}},
		"guard failed":  {guardFailed, []protocol.StableKey{keySelfGuard}},
		"rolled back":   {rolledBack, []protocol.StableKey{keySelfRollback}},
		"service failed": {func() Result {
			r := rolledBack
			r.LastRollback = &Rollback{From: "v1.3.0", To: "v1.2.0", Reason: "unhealthy"}
			return r
		}(), []protocol.StableKey{keyRollback, keySelfRollback}},
	} {
		t.Run(name, func(t *testing.T) {
			b, err := ReportBatch(reportConfig(t), tc.res, "v1.2.0", testNow)
			if err != nil {
				t.Fatal(err)
			}
			var keys []protocol.StableKey
			for _, o := range b.Snapshots[0].Issues {
				keys = append(keys, o.StableKey)
				if o.Severity != protocol.SeverityWarn || !strings.HasPrefix(o.Title, "Cloud ") {
					t.Errorf("observation %+v", o)
				}
			}
			if !slices.Equal(keys, tc.keys) {
				t.Fatalf("keys %v, want %v", keys, tc.keys)
			}
			// The heartbeat's update status stays the service's.
			if u := b.Heartbeat.Update; u.Component != update.ComponentCloud || u.State != tc.res.Status.State {
				t.Fatalf("heartbeat update %+v", u)
			}
		})
	}
}

// The report sends each component's operator to its own docs and units:
// the relay's texts name docs/relay-operations.md and
// zeroaggro-updater@relay, never the cloud's runbook or unit, and the
// cloud's never the relay's.
func TestReportComponentDocs(t *testing.T) {
	all, standby := faultResults()
	cloudUnit := regexp.MustCompile(`(journalctl -u|systemctl start) zeroaggro-updater([^@]|$)`)
	for _, tc := range []struct {
		component string
		results   []Result
		want      []string
		never     []*regexp.Regexp
	}{
		{update.ComponentCloud, append(all, standby...), []string{"docs/ops.md", "journalctl -u zeroaggro-updater"},
			[]*regexp.Regexp{regexp.MustCompile(`relay-operations|@relay|docker compose (logs|restart) updater`)}},
		{update.ComponentRelay, all, []string{"docs/relay-operations.md", "journalctl -u zeroaggro-updater@relay", "docker compose logs updater"},
			[]*regexp.Regexp{regexp.MustCompile(`docs/ops\.md`), cloudUnit, regexp.MustCompile(`/var/lib/zeroaggro-updater([^-]|$)`)}},
	} {
		t.Run(tc.component, func(t *testing.T) {
			var text strings.Builder
			for _, r := range tc.results {
				for _, o := range observations(tc.component, r) {
					for _, re := range tc.never {
						if re.MatchString(o.Detail) {
							t.Errorf("%s: %q matches %s", o.Title, o.Detail, re)
						}
					}
					text.WriteString(o.Detail + "\n")
				}
			}
			for _, w := range tc.want {
				if !strings.Contains(text.String(), w) {
					t.Errorf("no text names %q", w)
				}
			}
		})
	}
}

// Every runbook section a report text names, `docs/<file>.md, "<name>"`, is
// a heading of that file, for both components.
func TestReportSectionsExist(t *testing.T) {
	root := monorepotest.Root(t)
	all, standby := faultResults()
	cite := regexp.MustCompile(`docs/([a-z0-9-]+\.md), "([^"]+)"`)
	headings := map[string]map[string]bool{}
	heading := func(file, name string) bool {
		if headings[file] == nil {
			data, err := os.ReadFile(filepath.Join(root, "docs", file))
			if err != nil {
				t.Fatal(err)
			}
			headings[file] = map[string]bool{}
			for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r", ""), "\n") {
				if h, ok := strings.CutPrefix(strings.TrimLeft(line, "#"), " "); ok && strings.HasPrefix(line, "#") {
					headings[file][strings.Trim(h, "`")] = true
				}
			}
		}
		return headings[file][name]
	}
	n := 0
	for component, results := range map[string][]Result{update.ComponentCloud: append(all, standby...), update.ComponentRelay: all} {
		for _, r := range results {
			for _, o := range observations(component, r) {
				for _, m := range cite.FindAllStringSubmatch(o.Detail, -1) {
					n++
					if !heading(m[1], m[2]) {
						t.Errorf("%s: docs/%s has no heading %q", component, m[1], m[2])
					}
				}
			}
		}
	}
	if n < 20 {
		t.Fatalf("only %d citations", n)
	}
}

// A standby's replicated blame reads as the primary's rollback, not as an
// update of its own that failed.
func TestReportStandbySkipsRelease(t *testing.T) {
	r := healthyResult()
	r.LastRollback = &Rollback{From: "v1.3.0", To: "v1.2.0", Reason: reasonPrimaryRolledBack, At: testNow}
	b, err := ReportBatch(reportConfig(t), r, "v0.9.1", testNow)
	if err != nil {
		t.Fatal(err)
	}
	obs := b.Snapshots[0].Issues
	if len(obs) != 1 || obs[0].Title != "Cloud standby skips v1.3.0, which the primary rolled back" ||
		!strings.Contains(obs[0].Detail, "runs v1.2.0") {
		t.Fatalf("observations %+v", obs)
	}
}
