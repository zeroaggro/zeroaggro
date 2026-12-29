package hostupdate

import (
	"context"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/agent/ingest"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// Reporting limits.
const (
	// ReportTimeout bounds a whole report: both endpoints with their
	// retries (4 attempts each, 1+2+4 s apart) and the heartbeat mirror.
	ReportTimeout = 2 * time.Minute
	// reportRequestTimeout bounds one HTTP request of a report.
	reportRequestTimeout = 10 * time.Second
	// reportProduct is the User-Agent product of the report requests.
	reportProduct = "zeroaggro-updater"
)

// Stable keys of the updater's standing issues on Report.SourceID. Like
// the agent's self-update collector, only faults on this host are issues;
// "a newer release exists" is the receivers' business (#115), and a feed
// that is merely unreachable or expired shows only in the update status.
const (
	keyRollback       protocol.StableKey = "updater:rollback"
	keyRollbackFailed protocol.StableKey = "updater:rollback_failed"
	keyRollbackUnsafe protocol.StableKey = "updater:rollback_unsafe"
	keySwapFailed     protocol.StableKey = "updater:swap_failed"
	keyFailedDatabase protocol.StableKey = "updater:failed_database"
	keyRefused        protocol.StableKey = "updater:refused"
	keyState          protocol.StableKey = "updater:state"
	keyFeedRejected   protocol.StableKey = "updater:feed_rejected"
	keyFailed         protocol.StableKey = "updater:failed"

	// The updater's own binary (self.go): separate from the service's.
	keySelfRollback protocol.StableKey = "updater:self_rollback"
	keySelfRefused  protocol.StableKey = "updater:self_refused"
	keySelfFailed   protocol.StableKey = "updater:self_failed"
	keySelfGuard    protocol.StableKey = "updater:self_guard"
)

// selfDocs is the runbook section on the updater's own update.
const selfDocs = `docs/host-updater.md, "Updating the updater"`

// faultKind is how a status code shows as a standing issue.
type faultKind int

const (
	faultFailed  faultKind = iota // the run failed: keyFailed
	faultNone                     // no issue: transient or not this host's fault
	faultRefused                  // the host or config is not safe or fit to update
	faultState                    // the state directory or files are unusable
	faultFeed                     // the feed or manifest was rejected
)

// faultKinds classifies the codes of a run that ended in the error state.
// A code not listed is faultFailed; rollback_failed has its own issue.
var faultKinds = map[string]faultKind{
	// Transient or global: every host sees the same.
	"feed_unreachable": faultNone,
	"expired":          faultNone,
	"too_large":        faultNone,

	codeComposeInsecure:      faultRefused,
	codeComposeInvalid:       faultRefused,
	codeComposeUnsupported:   faultRefused,
	codeComposePlainMismatch: faultRefused,
	codeDockerInsecure:       faultRefused,
	codeBinaryInsecure:       faultRefused,
	codePreflightFailed:      faultRefused,
	codeStateDirInsecure:     faultRefused,
	codeReadinessMismatch:    faultRefused,
	codeReadinessNotFound:    faultRefused,
	codeNoTrustedKeys:        faultRefused,
	codeNoContainer:          faultRefused,
	codeUnknownImage:         faultRefused,
	codeUnknownVersion:       faultRefused,
	codeRepositoryMismatch:   faultRefused,
	codeNoDiskSpace:          faultRefused,
	codeSnapshotExists:       faultRefused,

	// A stop cut the rollback-unsafe install short; the previous version
	// runs again.
	codeInterrupted: faultNone,

	codeStateCorrupt: faultState,
	codeStateDir:     faultState,
	codeLockFailed:   faultState,

	"invalid_signature": faultFeed,
	"replay":            faultFeed,
	"downgrade":         faultFeed,
	"channel_mismatch":  faultFeed,
	"insecure_url":      faultFeed,
	codeInvalidManifest: faultFeed,
	codeInvalidDigest:   faultFeed,
	codeNoImage:         faultFeed,
}

// ReportOptions configures SendReport.
type ReportOptions struct {
	// Config is the run's config; Config.Report says where to report.
	Config Config
	// Result is the run's result, already persisted in status.json.
	Result Result
	// Version is the updater's own version (buildinfo.Version), reported
	// as the heartbeat's agent_version.
	Version string
	// Transport sends the requests; nil means HTTPS with a 10 s timeout
	// per request.
	Transport ingest.Transport
	// Logger receives the ingest client's log; nil discards it.
	Logger *slog.Logger
	// Now is the clock and Sleep the retry wait; nil means time.Now and
	// a context-aware timer.
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error
}

// SendReport sends a run's result to the cloud like an agent (ADR 0010,
// "Reporting"): one ingest batch with a heartbeat that carries the update
// status and a snapshot of the updater's standing issues, through the
// agent's ingest client, so a cloud that is down hands it to the fallback
// (the home relay). After the primary took it, the heartbeat is sent once
// more so the client mirrors it to the fallback, which keeps the relay's
// Dead-Man's-Switch fed and tells it the cloud holds the current issues.
//
// It runs after Run returned: the outcome is decided, status.json written
// and the state lock released. It is bounded by ReportTimeout and by ctx
// (a stopped unit does not wait for it). Its error is only for the log: a
// report never changes the run's result or exit code, and the next run
// reports the persisted state again. A disabled report and a busy run (the
// run holding the lock reports) send nothing.
func SendReport(ctx context.Context, o ReportOptions) error {
	rep := o.Config.Report
	if rep.Disabled || o.Result.Outcome == OutcomeBusy {
		return nil
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Transport == nil {
		o.Transport = ingest.NewProductTransport(reportProduct, o.Version, reportRequestTimeout)
	}
	b, err := ReportBatch(o.Config, o.Result, o.Version, o.Now())
	if err != nil {
		return err
	}
	client, err := ingest.NewClient(ingest.Options{
		Primary:   ingest.Endpoint{URL: rep.Primary.URL, Token: rep.Primary.Token.Reveal()},
		Fallback:  ingest.Endpoint{URL: rep.Fallback.URL, Token: rep.Fallback.Token.Reveal()},
		Transport: o.Transport,
		Logger:    o.Logger,
		Now:       o.Now,
		Sleep:     o.Sleep,
	})
	if err != nil {
		return fmt.Errorf("report: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, ReportTimeout)
	defer cancel()
	if err := client.SendIngest(ctx, b); err != nil {
		return fmt.Errorf("report: %w", err)
	}
	if rep.Fallback.URL != "" && !client.InFallback() {
		if err := client.SendHeartbeat(ctx, b.Heartbeat); err != nil {
			return fmt.Errorf("report: heartbeat mirror: %w", err)
		}
	}
	return nil
}

// ReportBatch is the batch that reports res: the heartbeat (the updater's
// version, the configured hostname, the report interval, and the update
// status of the managed component) and the complete snapshot of the
// updater's standing issues on Report.SourceID ([] when all is well, which
// resolves the issues of earlier runs).
func ReportBatch(cfg Config, res Result, updaterVersion string, now time.Time) (protocol.Batch, error) {
	rep := cfg.Report
	s := res.Status
	st := &protocol.UpdateStatus{
		Component:        cfg.Component,
		CurrentVersion:   s.CurrentVersion,
		Mode:             s.Mode,
		Channel:          protocol.UpdateChannel(s.Channel),
		State:            s.State,
		AvailableVersion: s.AvailableVersion,
		SecurityForced:   s.SecurityForced,
		LastError:        s.LastError,
		RolledBackFrom:   s.RolledBackFrom,
	}
	if st.Mode == "" {
		st.Mode = cfg.Mode
	}
	if st.Channel == "" {
		st.Channel = protocol.UpdateChannel(cfg.Channel)
	}
	if !s.CheckedAt.IsZero() {
		t := s.CheckedAt.UTC()
		st.LastCheckAt = &t
	}
	now = now.UTC()
	b := protocol.Batch{
		Version: protocol.Version,
		SentAt:  now,
		Heartbeat: protocol.Heartbeat{
			AgentVersion: updaterVersion,
			Hostname:     rep.Hostname,
			OS:           runtime.GOOS,
			Arch:         runtime.GOARCH,
			IntervalSec:  int(rep.Interval / time.Second),
			Update:       st,
		},
		Snapshots: []protocol.Snapshot{{
			SourceID:   rep.SourceID,
			ObservedAt: now,
			Issues:     observations(cfg.Component, res),
		}},
	}
	if err := b.Validate(); err != nil {
		return protocol.Batch{}, fmt.Errorf("report: invalid batch (bug): %w", err)
	}
	return b, nil
}

// observations lists the standing issues a run's result implies. Titles
// and details depend only on the fault (codes and versions, never error
// text), so an issue that stands across runs does not notify again, and
// no path, host detail or secret reaches the receivers.
func observations(component string, res Result) []protocol.Observation {
	name := componentName(component)
	d := docsFor(component)
	s := res.Status
	obs := []protocol.Observation{}
	add := func(key protocol.StableKey, sev protocol.Severity, title, detail string) {
		obs = append(obs, protocol.Observation{StableKey: key, Severity: sev, Title: title, Detail: detail})
	}
	if r := res.LastRollback; r != nil && r.Reason == reasonPrimaryRolledBack {
		add(keyRollback, protocol.SeverityWarn,
			fmt.Sprintf("%s standby skips %s, which the primary rolled back", name, r.From),
			fmt.Sprintf("The primary's updater found %s unhealthy and swapped its database snapshot back; its failed database is replicated here. "+
				"The standby never installs %s and runs %s; the next release is installed when the primary has. "+
				"The journal has the details: journalctl -u zeroaggro-updater (docs/host-updater.md, \"Two cloud VPS\").", r.From, r.From, r.To))
	} else if r != nil {
		add(keyRollback, protocol.SeverityWarn,
			fmt.Sprintf("%s update to %s failed and was rolled back", name, r.From),
			fmt.Sprintf("The updater switched back to %s (reason: %s). It never installs %s again; the next release is installed when it appears. "+
				"The logs have the details: %s.", r.To, r.Reason, r.From, d.logs))
	}
	if len(res.FailedDatabases) > 0 {
		add(keyFailedDatabase, protocol.SeverityCritical,
			name+" database of a failed update is kept",
			"Kept: "+joinNames(res.FailedDatabases)+". A rollback-unsafe update failed (_failed_), or ended without a result (_unverified_), after its migrations may have run, "+
				"so the updater put the snapshot taken before it back as the live database and kept the other one under this name. "+
				"What was written while the new version ran is only there. "+
				"Check it, then drop it by hand ("+d.section(codeRolledBackRestored)+"); the issue resolves once it is gone.")
	}
	switch {
	case s.LastError == codeRollbackUnsafeUnconfigured:
		add(keyRollbackUnsafe, protocol.SeverityWarn,
			fmt.Sprintf("%s release %s needs the database section or a manual update", name, s.AvailableVersion),
			fmt.Sprintf("Its database migrations cannot be rolled back to the running %s, and the updater's config has no database section, "+
				"so it has no snapshot to roll back to and does not install the release. Add the section (docs/host-updater.md, \"Rollback-unsafe releases\") "+
				"or install it by hand after a backup (%s); the updater keeps the running version meanwhile.", s.CurrentVersion, d.section("Manual update")))
	case s.LastError == codeRollbackPointUnsupported:
		add(keyRollbackUnsafe, protocol.SeverityWarn,
			fmt.Sprintf("%s release %s needs a manual update", name, s.AvailableVersion),
			fmt.Sprintf("Its database migrations cannot be rolled back to the running %s, and the running image has no database commands "+
				"to snapshot the database with, so the updater does not install the release. Install it by hand after a backup "+
				"(%s); the updater keeps the running version meanwhile.", s.CurrentVersion, d.section("Manual update")))
	case s.LastError == codeStandbyWaits:
		add(keyRollbackUnsafe, protocol.SeverityWarn,
			fmt.Sprintf("%s standby waits for the primary to install %s", name, s.AvailableVersion),
			fmt.Sprintf("Its database migrations cannot be rolled back to the running %s. The standby installs such a release only once the primary has "+
				"(its snapshot of a release at or above the rollback floor is replicated here), so a failover never starts a version on a schema it does "+
				"not fit. For one run during a rollout this is normal. If it stays, the primary installed it another way, swapped back from it without "+
				"a result (its kept <name>_unverified_<version> database is replicated here), or the databases cannot be listed: see docs/ops.md, "+
				"\"standby_waits_for_primary\".", s.CurrentVersion))
	case s.LastError == codeUnsafeBackoff:
		add(keyFailed, protocol.SeverityWarn,
			fmt.Sprintf("%s update to %s waits after a failed attempt", name, s.AvailableVersion),
			"The last attempt at this rollback-unsafe release failed after it stopped the service (a failed backup, snapshot or switch); "+
				"the previous version runs again and the release is not blamed. To spare the service an outage on every run, the updater tries "+
				"it at most once a day. Fix the cause ("+d.logs+"), then run zeroaggro-updater -clear-backoff to try at the "+
				"next run ("+d.section(codeUnsafeBackoff)+").")
	case s.State != protocol.UpdateStateError || s.LastError == "":
	case s.LastError == codeRollbackFailed:
		add(keyRollbackFailed, protocol.SeverityCritical,
			name+" rollback failed: the service may be down",
			"A failed update could not be rolled back: the previous version did not become healthy. Every run tries the restore again. "+
				"Fix the service by hand ("+d.section(codeRollbackFailed)+").")
	case s.LastError == codeSwapFailed:
		add(keySwapFailed, protocol.SeverityCritical,
			name+" rollback failed: the service is stopped and its database was not restored",
			"A rollback-unsafe update failed, and the updater could not swap the snapshot back in for the migrated database. "+
				"The service stays stopped, so nothing runs on the wrong schema; every run tries the swap again. "+
				"Do not start it by hand meanwhile; fix it as the runbook says ("+d.section(codeSwapFailed)+").")
	case s.LastError == codeStandbyRunsFailed:
		add(keyFailed, protocol.SeverityCritical,
			fmt.Sprintf("%s standby runs %s, which the primary rolled back", name, s.RolledBackFrom),
			"The primary's updater found this release unhealthy, or lost the run's result, and put the database snapshot taken before it back; "+
				"the standby already ran it, and a failover would start it on the older schema. The updater could not switch the standby back itself "+
				"(notify mode, it does not know the previous release, or that one failed too). Switch it to the release the primary runs by hand "+
				"(docs/ops.md, \"standby_runs_failed_version\").")
	case s.LastError == codeRestoredUnverified:
		add(keyFailed, protocol.SeverityWarn,
			fmt.Sprintf("%s update to %s ended without a result; its database snapshot was put back", name, s.RolledBackFrom),
			"An earlier run of a rollback-unsafe update stopped while the new version may have been running, and the service's container was gone "+
				"(or recreated with the previous image), so the updater could not tell whether the new version migrated the database. "+
				"It put the snapshot back as the live database, kept the other one as <name>_unverified_<version>, and runs the previous version. The release is not blamed; "+
				"the next attempt refuses with snapshot_exists until the kept database is checked and dropped ("+d.section(codeRestoredUnverified)+").")
	case s.LastError == codeSwitchCutOff:
		add(keyFailed, protocol.SeverityCritical,
			fmt.Sprintf("%s update to %s was cut off with the service stopped", name, s.AvailableVersion),
			"A rollback-unsafe update stopped the service, and its switch to the new version was cut off (the run was stopped, or Docker timed out). "+
				"The service may stay down until the next run (within the hour) settles the pending update: it checks the new version, or starts "+
				"the previous one again. To settle it at once: "+d.runNow+" ("+d.section(d.cutOff)+").")
	default:
		switch faultKinds[s.LastError] {
		case faultNone:
		case faultRefused:
			add(keyRefused, protocol.SeverityWarn,
				fmt.Sprintf("%s updater refuses to update this host: %s", name, s.LastError),
				refusedDetail(d, s.LastError)+" Nothing was changed. The logs have the details: "+d.logs+" (docs/host-updater.md).")
		case faultState:
			add(keyState, protocol.SeverityWarn,
				fmt.Sprintf("%s updater state is not usable: %s", name, s.LastError),
				"The updater does not update until its state directory ("+d.stateDir+" by default) is usable again. "+
					"It never resets a corrupt state file itself (docs/host-updater.md, \"State directory\").")
		case faultFeed:
			add(keyFeedRejected, protocol.SeverityWarn,
				fmt.Sprintf("%s updater rejected the release feed: %s", name, s.LastError),
				"The signed release feed or its manifest failed a check, so nothing was installed. "+
					"The logs have the details: "+d.logs+".")
		default:
			add(keyFailed, protocol.SeverityWarn,
				fmt.Sprintf("%s update failed: %s", name, s.LastError),
				"The update did not happen and the running version was kept or started again; a failed backup, pull, stop or snapshot blames no release, "+
					"so the next run tries again. "+
					"The logs have the details: "+d.logs+".")
		}
	}
	obs = append(obs, selfObservations(name, d, res)...)
	slices.SortFunc(obs, func(a, b protocol.Observation) int { return strings.Compare(string(a.StableKey), string(b.StableKey)) })
	return obs
}

// selfObservations are the standing issues of the updater's own update.
// A newer release that is only reported (notify, a major, the sidecar)
// is no issue, like the service's; neither is a transient wait (another
// instance runs, the service changed this run) or a feed problem, which
// the service's status shows already.
func selfObservations(name string, d opsDocs, res Result) []protocol.Observation {
	var obs []protocol.Observation
	add := func(key protocol.StableKey, title, detail string) {
		obs = append(obs, protocol.Observation{StableKey: key, Severity: protocol.SeverityWarn, Title: title, Detail: detail})
	}
	if r := res.SelfRollback; r != nil {
		why := "it failed its self-check before it was installed"
		if r.Reason == reasonStartFailed {
			why = fmt.Sprintf("it did not complete a run in %d starts, so the start guard put %s back", maxSelfStarts, r.To)
		}
		add(keySelfRollback, fmt.Sprintf("%s updater's own update to %s failed", name, r.From),
			fmt.Sprintf("The updater did not keep its new release %s: %s. It runs %s and never installs %s again; the next updater release is installed when it appears. "+
				"The logs have the details: %s (%s).", r.From, why, r.To, r.From, d.logs, selfDocs))
	}
	s := res.Status.Self
	if s == nil {
		return obs
	}
	if s.GuardError != "" {
		add(keySelfGuard, fmt.Sprintf("%s updater's start guard failed: %s", name, s.GuardError),
			"The start guard ("+DefaultSelfBinary+".prev -self-guard) failed at the last unit start, so nothing would put a broken new updater binary back. "+
				"The unit started anyway. Its journal lines (\"self-guard failed\") say why: "+d.logs+" ("+selfDocs+").")
	}
	switch s.LastError {
	case codeSelfUnversioned:
		add(keySelfRefused, name+" updater cannot update itself: it is not a release build",
			"The running updater has no release version (a hand build, \"dev\"), so it cannot tell whether a release is newer and never updates itself. "+
				"Install a release binary at "+DefaultSelfBinary+" ("+selfDocs+").")
	case codeSelfConfigInvalid:
		add(keySelfFailed, name+" updater cannot update itself: an updater config of this host does not load",
			"Every updater instance runs the one binary, so a new one must work with every config in "+DefaultConfigDir+" (updater.yaml, updater-*.yaml) and its state file. "+
				"One of them does not load, so the updater does not update itself; nothing is blamed. Fix or remove it. The logs have the details: "+d.logs+" ("+selfDocs+").")
	case codeSelfNotInstalled:
		add(keySelfRefused, name+" updater cannot update itself: it does not run from "+DefaultSelfBinary,
			"The running updater is not the binary the units start, so it does not replace that one. Install the updater at "+DefaultSelfBinary+
				" (root:root 0755) and start it through the shipped units ("+selfDocs+").")
	case codeSelfUnguarded:
		add(keySelfRefused, name+" updater cannot update itself: its unit has no start guard",
			"The unit that started the updater does not run the start guard ("+SelfGuardEnv+", ExecStartPre=-"+DefaultSelfBinary+".prev -self-guard) "+
				"or may not write "+DefaultSelfBinary+", so nothing would roll a broken new binary back. Install the current units ("+selfDocs+").")
	case codeSelfBinaryInsecure:
		add(keySelfRefused, name+" updater cannot update itself: its binary is not root's own",
			"The installed updater must be a regular file (not a symlink) owned by root:root with mode 0755, in directories only root can change. "+
				"Fix it by hand ("+selfDocs+"); the updater does not replace it meanwhile.")
	case codeSelfStateDirInsecure:
		add(keySelfRefused, name+" updater cannot update itself: its self state directory is not root's own",
			"Someone other than root could change "+DefaultSelfStateDir+", which records the updater's own updates ("+selfDocs+").")
	case codeSelfStateDir, codeSelfStateCorrupt, codeSelfLockFailed:
		add(keySelfFailed, fmt.Sprintf("%s updater's own update state is not usable: %s", name, s.LastError),
			"The updater does not update itself until "+DefaultSelfStateDir+" is usable again. It never resets a corrupt file itself ("+selfDocs+").")
	case codeSelfDownloadFailed, codeSelfHashMismatch, codeSelfSizeMismatch, codeSelfSwapFailed:
		add(keySelfFailed, fmt.Sprintf("%s updater could not update itself: %s", name, s.LastError),
			"The updater keeps its binary; nothing was replaced and no release is blamed, so the next run tries again. "+
				"A hash or size mismatch means the downloaded bytes are not the signed release's. The logs have the details: "+d.logs+" ("+selfDocs+").")
	}
	return obs
}

// refusedDetail says what a faultRefused code means and what fixes it, in
// the docs d.
func refusedDetail(d opsDocs, code string) string {
	switch code {
	case codeComposePlainMismatch:
		return "A plain \"docker compose\" in the project directory would not run the image the updater installs: " +
			".env must name compose.files and then the override file in COMPOSE_FILE, and the override file must exist."
	case codeComposeInvalid:
		return "A Compose project file is missing or unreadable, or the compose files do not define the service."
	case codeComposeUnsupported:
		return "Docker Compose is missing or older than v2.24."
	case codeReadinessMismatch:
		return "The running service answers another readiness status than readiness_status in the updater's config " +
			"(ok on the active cloud, standby on the standby). Set it when the host's role changes (failover, failback)."
	case codeReadinessNotFound:
		return "The running service has no readiness endpoint at readiness_url (HTTP 404, or a page that is not the readiness answer): " +
			"a wrong URL, or a release older than its /readyz. Check the URL, or update the service once by hand (" + d.section("Manual update") + ")."
	case codeNoTrustedKeys:
		return "This build of the updater trusts no release signing key, so it cannot verify any release. Install a release build that ships the keys."
	case codeNoContainer:
		return "The service has no container. Start it once by hand (docker compose up -d); the updater only updates a running deployment."
	case codeUnknownImage, codeUnknownVersion:
		return "The running container's image is not a release the updater can identify: no digest of the configured repository, " +
			"or no version label. Deploy a release image by digest once by hand."
	case codeRepositoryMismatch:
		return "The signed release names another image repository than the updater's repository setting. Check the setting; the release is not installed."
	case codeStateDirInsecure:
		return "Someone other than root could change the updater's state directory."
	case codePreflightFailed:
		return "A check of the host before the install could not run."
	case codeNoDiskSpace:
		return "A rollback-unsafe release needs a snapshot of the database first, and the disk has not got room for it: " +
			d.space + ". Free disk space (" + d.section(codeNoDiskSpace) + "); the next run tries again."
	case codeSnapshotExists:
		return "A rollback-unsafe release needs a snapshot of the database first, and a database with the snapshot's " +
			"or the failed database's name exists already. Check what it holds and drop or rename it by hand (" + d.section(codeSnapshotExists) + ")."
	}
	// compose_insecure, docker_insecure, binary_insecure.
	return "Someone other than root could change what the updater or Compose reads or runs (a compose file, .env, the override file, " +
		"the docker CLI, its plugins or config, the backup command), or a compose file uses include or extends with a file."
}

// joinNames lists database names for a title.
func joinNames(names []DBName) string {
	s := make([]string, len(names))
	for i, n := range names {
		s[i] = string(n)
	}
	return strings.Join(s, ", ")
}

// componentName is the component as a title word.
func componentName(c string) string {
	switch c {
	case update.ComponentCloud:
		return "Cloud"
	case update.ComponentRelay:
		return "Relay"
	}
	return c
}
