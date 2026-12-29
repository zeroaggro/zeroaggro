package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/binswap"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// cycle is one check: fetch and verify the feed, persist its State,
// decide, and install when allowed. It returns when to check next and
// whether a new binary was installed (the caller restarts).
func (m *Manager) cycle(ctx context.Context) (next time.Duration, restart bool) {
	next = m.checkInterval()
	m.mu.Lock()
	if !m.ready || m.swapped || m.client == nil || m.blocked != "" || m.pending != nil {
		m.mu.Unlock()
		return next, false
	}
	prev := m.st.Channels[m.cfg.Channel]
	m.mu.Unlock()

	man, st, err := m.client.Check(ctx, prev)
	if ctx.Err() != nil {
		return next, false
	}

	m.mu.Lock()
	now := m.now()
	m.lastCheck = now
	if err != nil {
		code := feedErrCode(err)
		if code == codeStateCorrupt {
			m.markCorrupt(&corruptError{Path: filepath.Join(m.stateDir, stateName),
				Err: fmt.Errorf("channels.%s: %w", m.cfg.Channel, err)})
		}
		m.fail(code, err, "feed check failed; keeping the running version")
		m.mu.Unlock()
		return next, false
	}
	// Persist the accepted manifest's State before acting on it, so a
	// replay is caught even across a crash right after this check.
	m.st.Channels[m.cfg.Channel] = st
	if err := withLock(m.stateDir, func() error { return saveState(m.stateDir, m.st) }); err != nil {
		m.st.Channels[m.cfg.Channel] = prev
		m.fail(codeStateDir, err, "could not save the update state")
		m.mu.Unlock()
		return next, false
	}
	m.lastLogCode = ""

	d, err := update.Evaluate(m.opts.Version, man, m.policy())
	if err != nil {
		code := codeInvalidVersion
		if errors.Is(err, update.ErrInvalidManifest) {
			code = codeInvalidManifest
		}
		m.fail(code, err, "cannot evaluate the release")
		m.mu.Unlock()
		return next, false
	}
	m.available, m.security, m.notice, m.judged = "", false, nil, true
	unsafe := false // a rollback from this release would strand the database
	if d.Action != update.ActionNone {
		m.available, m.security = d.Target, d.SecurityForced
		unsafe = m.rollbackUnsafe(man)
	}
	if d.Action != update.ActionUpdate || unsafe || m.st.failed(d.Target) {
		delete(m.faults, keyBackup) // no install, so no backup, is due any more
	}
	var art update.Artifact
	install := false
	switch d.Action {
	case update.ActionNone:
		m.state, m.lastErr = protocol.UpdateStateUpToDate, ""
	case update.ActionBlocked:
		m.state, m.lastErr = protocol.UpdateStateBlocked, ""
		m.noteManual(d, unsafe, "the running "+m.opts.Version+" is older than the release's min_update_from")
		m.log.Warn("a release is available but needs a manual update", "version", d.Target, "reason", d.Reason)
	case update.ActionNotify:
		reason := ""
		if !d.Major {
			reason = m.notifyReason()
		}
		m.state, m.lastErr = protocol.UpdateStateAvailable, reason
		m.noteManual(d, unsafe, m.whyNotAuto(d, reason))
		m.log.Info("a release is available", "version", d.Target, "reason", d.Reason, "why_not_auto", reason)
	case update.ActionUpdate:
		var ok bool
		art, ok = man.Artifact(m.opts.Component, m.opts.GOOS, m.opts.GOARCH)
		switch {
		case m.st.failed(d.Target):
			// Failed before; never retried. A newer release is tried.
			m.state, m.lastErr = protocol.UpdateStateRolledBack, codeVersionFailed
		case !ok:
			m.fail(codeNoArtifact, fmt.Errorf("no %s artifact for %s/%s", m.opts.Component, m.opts.GOOS, m.opts.GOARCH),
				"the release has no binary for this platform")
			m.noteManual(d, unsafe, "the release has no binary for "+m.opts.GOOS+"/"+m.opts.GOARCH)
		case unsafe:
			// Also for a security release: see rollbackUnsafe.
			m.state, m.lastErr = protocol.UpdateStateAvailable, codeRollbackUnsafe
			m.noteManual(d, unsafe, "it changes the database in a way the running "+m.opts.Version+" may not be able to use after a rollback")
			m.log.Warn("not installing the release by itself: "+m.opts.Version+" may not be able to use the database it migrates, so a rollback would not be safe",
				"version", d.Target)
		case m.binDirErr != nil:
			m.fail(codeBinaryDir, m.binDirErr, "cannot install: binary directory not writable")
		case !d.SecurityForced && !m.cfg.Window.Contains(now):
			m.state, m.lastErr = protocol.UpdateStateDeferred, ""
			// A zero NextStart means no opening is known: keep the regular
			// check interval rather than re-checking at once.
			if ns := m.cfg.Window.NextStart(now); !ns.IsZero() {
				next = min(next, ns.Sub(now)+time.Duration(m.randN(int64(windowJitter)+1)))
			}
			m.log.Info("update deferred to the maintenance window", "version", d.Target, "window", m.cfg.Window.String())
		case !m.healthy(now):
			m.state, m.lastErr = protocol.UpdateStateDeferred, m.prod.unhealthyCode
			next = min(next, max(2*m.opts.HealthInterval, time.Minute))
			m.log.Info("update deferred: "+m.prod.unproven+" recently", "version", d.Target)
		default:
			install = true
		}
	}
	m.mu.Unlock()
	if !install {
		return next, false
	}
	return next, m.install(ctx, d.Target, art)
}

// install downloads, smoke-tests and swaps in version. Nothing but temp
// files next to the binary is touched before the download verified.
func (m *Manager) install(ctx context.Context, version string, art update.Artifact) bool {
	m.log.Info("installing update", "version", version, "from", m.opts.Version)
	dl, err := m.client.Download(ctx, art, m.paths.Dir)
	if err != nil {
		if ctx.Err() == nil {
			m.mu.Lock()
			m.fail(downloadErrCode(err), err, "download failed; keeping the running version")
			m.mu.Unlock()
		}
		return false
	}
	defer os.Remove(dl) // gone after the rename below
	staged := m.paths.Staged
	defer binswap.RemoveIfExists(staged) // gone after a successful swap
	if err := binswap.RemoveIfExists(staged); err == nil {
		err = os.Rename(dl, staged)
	}
	if err == nil {
		err = binswap.PrepareStaged(m.paths)
	}
	if err != nil {
		m.mu.Lock()
		m.fail(codeUnsupportedBinary, err, "cannot stage the download")
		m.mu.Unlock()
		return false
	}

	if err := smokeTest(ctx, m.exec, m.opts.Component, staged, version, m.opts.ConfigPath); err != nil {
		if ctx.Err() != nil {
			return false
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if errors.Is(err, errSmokeTimeout) {
			// A slow machine, or a release that always hangs: retried a
			// few times, then blamed like any other failure.
			if m.smokeTimeouts[version]++; m.smokeTimeouts[version] < maxSmokeTimeouts {
				m.fail(codeSmokeTimeout, err, "the new binary's smoke test timed out; trying again at the next check")
				return false
			}
		}
		if lerr := withLock(m.stateDir, func() error {
			m.blameLocked(version)
			m.noteRollbackLocked(version, m.opts.Version, reasonSmokeTest)
			return nil
		}); lerr != nil {
			m.log.Error("could not record the failed version", "error", lerr)
		}
		m.fail(codeSmokeTest, err, "the new binary failed its smoke test; not installing it")
		return false
	}
	if !m.beforeSwap(ctx, version) {
		return false
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending != nil || m.swapped {
		return false
	}
	now := m.now().UTC()
	p := pendingFile{
		SchemaVersion: schemaVersion,
		From:          m.opts.Version,
		To:            version,
		StartedAt:     now,
		Deadline:      now.Add(m.cfg.RollbackTimeout),
	}
	err = withLock(m.stateDir, func() error {
		wrote := false
		err := binswap.Swap(m.paths, func() error {
			wrote = true
			return savePending(m.stateDir, p)
		})
		if err != nil && wrote {
			if rerr := removePending(m.stateDir); rerr != nil {
				m.log.Error("could not remove pending.json after a failed swap", "error", rerr)
			}
		}
		return err
	})
	if err != nil {
		m.fail(codeSwapFailed, err, "could not install the new binary; keeping the running version")
		return false
	}
	m.swapped = true
	m.log.Info("update installed; restarting into it", "version", version, "deadline", p.Deadline)
	return true
}

// beforeSwap runs Options.BeforeSwap; false means the install must stop.
func (m *Manager) beforeSwap(ctx context.Context, version string) bool {
	if m.opts.BeforeSwap == nil {
		return true
	}
	err := m.opts.BeforeSwap(ctx)
	if err != nil && ctx.Err() != nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err == nil {
		delete(m.faults, keyBackup)
		return true
	}
	m.faults[keyBackup] = observation{
		title: "Self-update stopped: the backup before it failed",
		detail: fmt.Sprintf("%v. The %s keeps running %s and tries to install %s again at the next check.",
			err, m.opts.Component, m.opts.Version, version),
	}
	m.fail(codeBackupFailed, err, "the backup before the update failed; keeping the running version")
	return false
}

// rollbackUnsafe reports whether a rollback from man's release to the
// running version could leave it with a database it cannot use, going by
// the rollback_floor of the component's image: the feed states the floor
// there, and the image and the binary of one release run the same
// migrations. A release without that image has an unknown floor and counts
// as unsafe. Such a release is only reported, never installed: see
// "Database" in the package doc.
func (m *Manager) rollbackUnsafe(man update.Manifest) bool {
	if !m.prod.database {
		return false
	}
	im, ok := man.Image(m.opts.Component)
	if !ok {
		return true
	}
	cur, err := update.ParseVersion(m.opts.Version)
	return err != nil || !im.RollbackSafeTo(cur)
}

// whyNotAuto explains an ActionNotify decision; code is notifyReason's.
func (m *Manager) whyNotAuto(d update.Decision, code string) string {
	switch {
	case d.Major:
		return "it is a new major version"
	case code == codeContainer:
		return "the " + m.opts.Component + " runs in a container, which is updated by its image"
	case code == codeNotSupervised:
		return "no service manager is known to restart the " + m.opts.Component + " (" + supervisionSetting + ")"
	}
	return "update.mode is " + string(m.cfg.Mode)
}

// noteManual sets the standing issue about release d that this updater
// does not install by itself because of why. Callers hold m.mu.
func (m *Manager) noteManual(d update.Decision, unsafe bool, why string) {
	if !m.prod.announces {
		return
	}
	o := protocol.Observation{
		StableKey: keyAvailable,
		Severity:  protocol.SeverityWarn,
		Title:     fmt.Sprintf("%s update %s is available", m.prod.title, d.Target),
		Detail: fmt.Sprintf("The %s runs %s. It does not install %s by itself: %s. Update it by hand.",
			m.opts.Component, m.opts.Version, d.Target, why),
	}
	if d.SecurityForced {
		o.Severity = protocol.SeverityCritical
		o.Title = fmt.Sprintf("%s security update %s is available", m.prod.title, d.Target)
	}
	if unsafe {
		o.Detail += " Back the database up first: going back to " + m.opts.Version + " may need that backup."
	}
	o.Title, o.Detail = wireText(o.Title, protocol.MaxTitleLen), wireText(o.Detail, protocol.MaxDetailLen)
	m.notice = &o
}
