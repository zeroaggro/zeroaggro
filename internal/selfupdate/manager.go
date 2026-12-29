package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/atomicfile"
	"github.com/zeroaggro/zeroaggro/internal/binswap"
	"github.com/zeroaggro/zeroaggro/internal/updatepolicy"
	"github.com/zeroaggro/zeroaggro/internal/updatestate"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// ExitRestart is the exit code with which the program asks its service
// manager to start it again: after a swap (to run the new version) and
// after a rollback (to run the restored one). systemd restarts on it via
// RestartForceExitStatus=42, the Windows service via its recovery actions
// (decisions D2).
const ExitRestart = 42

// ErrRestart is returned by Preflight when it rolled a failed update back:
// the caller exits with ExitRestart before starting anything else.
var ErrRestart = errors.New("selfupdate: restart required")

// maxStartAttempts is how many starts a new version gets before it is
// rolled back (by its own Preflight, or on Linux by the -update-guard of
// the previous binary).
const maxStartAttempts = 3

// Scheduling.
const (
	minStartupDelay = time.Minute
	maxStartupDelay = 5 * time.Minute
	// windowJitter spreads installs over the first minutes of a window.
	windowJitter = 5 * time.Minute
	// minRecheck is the shortest wait between two feed checks, whatever a
	// cycle asks for.
	minRecheck = time.Minute
	// defaultHealthInterval is Options.HealthInterval's default (the
	// agent's default heartbeat interval).
	defaultHealthInterval = time.Minute
	// logRepeat is how often the same failure code is logged at warn level.
	logRepeat = 24 * time.Hour
)

// Options configures a Manager.
type Options struct {
	// Component is the program that updates itself: update.ComponentAgent
	// or update.ComponentRelay. It selects the feed's artifacts and what
	// proves that a new version works; for the relay, which keeps a
	// database, also the rollback_floor rule (package doc). Required.
	Component string
	// Config is the program's resolved update block. StateDir is required
	// here: the caller fills in its program's default.
	Config updatepolicy.Settings
	// ConfigPath is the program's config file, passed to the staged binary's
	// -update-selftest; "" omits -config.
	ConfigPath string
	// Version is the running version (buildinfo.Version). Required.
	Version string
	// GOOS and GOARCH select the artifact; "" means the running platform.
	GOOS, GOARCH string
	// Executable is the absolute path of the live binary with symlinks
	// resolved (Executable()). Required.
	Executable string
	// Supervised and InContainer gate auto installs (decisions D4): only a
	// supervised program outside a container swaps its binary; otherwise auto
	// behaves like notify and the status says why. See Supervised() and
	// InContainer().
	Supervised  bool
	InContainer bool
	// HealthInterval is how often the running program calls ReportHealthy
	// while it works (default 60s). An update installs only within about
	// two intervals of such a call, so the new version can prove itself.
	HealthInterval time.Duration
	// BeforeSwap, if set, runs right before every swap, after the new
	// binary passed its smoke test and while the old version still runs:
	// the relay backs its database up there. An error stops the install
	// (code backup_failed, a standing issue) without blaming the version;
	// the next check tries again.
	BeforeSwap func(ctx context.Context) error
	// Keys are the trusted feed keys; nil means update.TrustedKeys() (the
	// compiled-in keys). With none, the feed is never contacted.
	Keys []update.PublicKey
	// HTTPClient is used for the feed and downloads; nil means the update
	// package's default.
	HTTPClient *http.Client
	// Logger receives the updater's log; nil discards it.
	Logger *slog.Logger
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// Manager is a program's self-updater (decisions D1-D8). Use it as:
//
//	m, err := selfupdate.New(opts)
//	if errors.Is(m.Preflight(ctx), selfupdate.ErrRestart) { exit(ExitRestart) }
//	// whenever the program proved that it works: m.ReportHealthy()
//	// report m.Status() and the standing issues m.Issues()
//	go m.Run(ctx, func() { exit(ExitRestart) })
//
// All methods are safe for concurrent use.
type Manager struct {
	opts     Options
	prod     product
	cfg      updatepolicy.Settings
	stateDir string
	paths    binswap.Paths
	client   *update.Client // nil when no key is trusted or mode is off
	log      *slog.Logger

	// Seams for tests.
	now   func() time.Time
	after func(time.Duration) <-chan time.Time
	randN func(n int64) int64
	exec  execFunc

	mu           sync.Mutex
	ready        bool // Preflight ran
	swapped      bool // this process installed a new binary and is exiting
	st           stateFile
	stateCorrupt bool // state.json is unusable: never write it (D8)
	pending      *pendingFile
	lastHealthy  time.Time
	// blocked is the code of a local fault that stops all checks.
	blocked string
	// binDirErr is set when the binary directory is not writable.
	binDirErr error
	// smokeTimeouts counts timed-out smoke tests per version in this
	// process; after maxSmokeTimeouts the version is blamed.
	smokeTimeouts map[string]int
	faults        map[protocol.StableKey]observation
	// notice is the standing issue about a release that this updater will
	// not install by itself (product.announces); nil when there is none.
	notice *protocol.Observation

	state     protocol.UpdateState
	lastErr   string
	available string
	security  bool
	lastCheck time.Time // also of a failed check
	judged    bool      // see Judged

	lastLogCode string
	lastLogAt   time.Time
}

// New validates opts and returns a Manager. It does no I/O; call
// Preflight next.
func New(opts Options) (*Manager, error) {
	cfg := opts.Config
	prod, known := products[opts.Component]
	switch {
	case !known:
		return nil, fmt.Errorf("selfupdate: unknown component %q", opts.Component)
	case !filepath.IsAbs(cfg.StateDir):
		return nil, fmt.Errorf("selfupdate: Config.StateDir must be an absolute path, got %q", cfg.StateDir)
	case opts.Version == "":
		return nil, errors.New("selfupdate: Version is required")
	case !filepath.IsAbs(opts.Executable):
		return nil, fmt.Errorf("selfupdate: Executable must be an absolute path, got %q", opts.Executable)
	case !cfg.Mode.Valid():
		return nil, fmt.Errorf("selfupdate: unknown mode %q", cfg.Mode)
	case cfg.Channel != update.ChannelStable && cfg.Channel != update.ChannelEdge:
		return nil, fmt.Errorf("selfupdate: unknown channel %q", cfg.Channel)
	}
	if cfg.CheckInterval <= 0 {
		cfg.CheckInterval = updatepolicy.DefaultCheckInterval
	}
	if cfg.RollbackTimeout <= 0 {
		cfg.RollbackTimeout = updatepolicy.DefaultRollbackTimeout
	}
	if opts.GOOS == "" {
		opts.GOOS = runtime.GOOS
	}
	if opts.GOARCH == "" {
		opts.GOARCH = runtime.GOARCH
	}
	if opts.HealthInterval <= 0 {
		opts.HealthInterval = defaultHealthInterval
	}
	m := &Manager{
		opts:          opts,
		prod:          prod,
		cfg:           cfg,
		stateDir:      cfg.StateDir,
		paths:         binswap.For(opts.Executable),
		log:           opts.Logger,
		now:           opts.Now,
		after:         time.After,
		randN:         rand.Int64N,
		exec:          runProcess,
		st:            stateFile{SchemaVersion: schemaVersion, Channels: map[update.Channel]update.State{}},
		faults:        map[protocol.StableKey]observation{},
		smokeTimeouts: map[string]int{},
		state:         protocol.UpdateStateIdle,
	}
	if m.log == nil {
		m.log = slog.New(slog.DiscardHandler)
	}
	m.log = m.log.With("component", "selfupdate")
	if m.now == nil {
		m.now = time.Now
	}
	if cfg.Mode == protocol.UpdateModeOff {
		return m, nil
	}
	keys := opts.Keys
	if keys == nil {
		keys = update.TrustedKeys()
	}
	if len(keys) == 0 {
		// D7: no feed traffic at all, reported once.
		m.state, m.lastErr = protocol.UpdateStateError, codeNoTrustedKeys
		m.log.Warn("self-update is idle: this build trusts no release signing key")
		return m, nil
	}
	c, err := update.NewClient(update.Options{
		FeedBaseURL: cfg.FeedURL,
		Channel:     cfg.Channel,
		Keys:        keys,
		HTTPClient:  opts.HTTPClient,
		Now:         m.now,
	})
	if err != nil {
		return nil, fmt.Errorf("selfupdate: %w", err)
	}
	m.client = c
	return m, nil
}

// Preflight runs once at program start, before it does anything that a
// rollback should not follow (the agent: the first heartbeat; the relay:
// opening, and so migrating, its database). It creates the state directory (0700), sweeps temp files a crash left
// behind, loads state.json and pending.json, and settles a pending update:
//
//   - pending names the running version (it was just installed): the start
//     is counted; after maxStartAttempts starts or past the deadline the
//     previous binary is restored, the version is remembered as failed and
//     Preflight returns ErrRestart (exit with ExitRestart). Otherwise the
//     update is verifying until ReportHealthy commits it or Run's
//     deadline rolls it back.
//   - pending names the running version as the old one (power loss before
//     the swap finished): it is dropped; the version is not blamed.
//
// Local faults (state directory not writable, a corrupt state file, a
// binary directory the program cannot write) never stop the program:
// updates stay off and Issues reports them. Preflight returns an error
// other than ErrRestart only for a failed rollback; the program keeps
// running.
func (m *Manager) Preflight(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ready {
		return errors.New("selfupdate: Preflight called twice")
	}
	m.ready = true
	if err := ensureStateDir(m.stateDir); err != nil {
		var insecure *insecureDirError
		if errors.As(err, &insecure) {
			m.blocked = codeStateDirInsecure
			m.faults[keyStateDir] = observation{
				title: "Self-update state directory is writable by other users",
				detail: fmt.Sprintf("%v. Self-updates stay off, because anyone who can write it could force a rollback or stop updates. "+
					"Restrict %s to the %[3]s's service user, or remove it and restart the %[3]s to have it recreated privately.",
					err, m.stateDir, m.opts.Component),
			}
		} else {
			m.blocked = codeStateDir
			m.faults[keyStateDir] = observation{
				title: "Self-update state directory is not usable",
				detail: fmt.Sprintf("%v. The %s keeps running without self-updates until its service user can write %s (mode 0700).",
					err, m.opts.Component, m.stateDir),
			}
		}
		m.log.Error("self-update disabled: state directory not usable", "dir", m.stateDir, "error", err)
		return nil
	}
	var restart bool
	var rollbackErr error
	err := withLock(m.stateDir, func() error {
		m.sweep()
		if st, err := loadState(m.stateDir); err != nil {
			m.markCorrupt(err)
		} else {
			m.st = st
		}
		p, err := loadPending(m.stateDir)
		if err != nil {
			m.markCorrupt(err)
			return nil
		}
		if p == nil {
			return nil
		}
		switch {
		case p.To == m.opts.Version:
			p.Attempts++
			now := m.now()
			if p.Attempts > maxStartAttempts || now.After(p.Deadline) {
				reason := reasonAttempts
				if now.After(p.Deadline) {
					reason = reasonDeadline
				}
				m.log.Warn("the new version did not prove itself; rolling back", "version", p.To, "previous", p.From,
					"attempts", p.Attempts, "deadline", p.Deadline)
				if rollbackErr = m.rollbackLocked(p, reason); rollbackErr == nil {
					restart = true
				}
				return nil
			}
			if err := savePending(m.stateDir, *p); err != nil {
				// The deadline still bounds the verification.
				m.log.Error("could not record the start attempt", "error", err)
			}
			m.pending = p
			m.log.Info("verifying the new version", "version", p.To, "previous", p.From, "attempt", p.Attempts, "deadline", p.Deadline)
		case p.From == m.opts.Version:
			m.log.Warn("an update to "+p.To+" was interrupted before the swap; dropping it", "version", p.To)
			return removePending(m.stateDir)
		default:
			m.log.Warn("dropping a pending update that names neither this version nor its predecessor",
				"running", m.opts.Version, "from", p.From, "to", p.To)
			return removePending(m.stateDir)
		}
		return nil
	})
	switch {
	case err != nil:
		m.blocked = codeLockFailed
		m.log.Error("self-update disabled: could not settle the update state", "error", err)
	case restart:
		return ErrRestart
	case rollbackErr != nil:
		return rollbackErr
	}
	if m.policy() == update.PolicyAuto {
		if err := updatestate.CheckWritable(m.paths.Dir); err != nil {
			m.binDirErr = err
			m.faults[keyBinaryDir] = observation{
				title: m.prod.title + " binary directory is not writable",
				detail: fmt.Sprintf("Auto updates cannot install: %v. Give the %s's service user write access to %s, "+
					"or set update.mode to notify.", err, m.opts.Component, m.paths.Dir),
			}
			m.log.Error("auto updates cannot install: binary directory not writable", "dir", m.paths.Dir, "error", err)
		}
	}
	return nil
}

// markCorrupt records an unusable state file (D8): no updates, a standing
// issue naming the file, and the file is never overwritten.
func (m *Manager) markCorrupt(err error) {
	var ce *corruptError
	path := filepath.Join(m.stateDir, stateName)
	if errors.As(err, &ce) {
		path = ce.Path
	}
	if filepath.Base(path) == stateName {
		m.stateCorrupt = true
	}
	m.blocked = codeStateCorrupt
	m.faults[keyStateCorrupt] = observation{
		title: "Self-update state file is corrupt",
		detail: fmt.Sprintf("%v. The %s keeps running without self-updates. Remove %s to reset it "+
			"(this forgets the feed replay protection state and the failed versions).", err, m.opts.Component, path),
	}
	m.log.Error("self-update disabled: corrupt state file", "file", path, "error", err)
}

// sweep removes what an interrupted download, swap or state write left
// behind. Callers hold the state lock.
func (m *Manager) sweep() {
	for _, f := range []string{m.paths.Staged, m.paths.Tmp} {
		_ = binswap.RemoveIfExists(f)
	}
	sweepDir(m.paths.Dir, func(name string) bool {
		return strings.HasPrefix(name, ".zeroaggro-update-") || strings.HasPrefix(name, ".zeroaggro-probe-")
	})
	sweepDir(m.stateDir, func(name string) bool {
		return atomicfile.IsTemp(name, stateName) || atomicfile.IsTemp(name, pendingName) ||
			strings.HasPrefix(name, ".zeroaggro-probe-")
	})
}

func sweepDir(dir string, match func(string) bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Type().IsRegular() && match(e.Name()) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// rollbackLocked remembers p.To as failed, restores the previous binary
// and removes pending. The failure is recorded first, so a crash during
// the restore cannot leave the restored version reinstalling it. Callers
// hold m.mu and the state lock.
func (m *Manager) rollbackLocked(p *pendingFile, reason string) error {
	m.blameLocked(p.To)
	if err := binswap.Restore(m.paths); err != nil {
		m.faults[keyRollbackFailed] = observation{
			title: "Self-update rollback failed",
			detail: fmt.Sprintf("Version %s did not prove itself, and restoring %s failed: %v. "+
				"Restore the previous binary by hand.", p.To, p.From, err),
		}
		m.state, m.lastErr = protocol.UpdateStateError, codeRollbackFailed
		// No further installs: a new swap would replace <bin>.prev, which
		// may be the last known-good binary. An operator restores it.
		m.blocked = codeRollbackFailed
		// Not verifying any more: a later proof of health must not
		// commit over the operator's manual restore. pending.json stays
		// for the next start, which tries the rollback again.
		m.pending = nil
		m.log.Error("rollback failed", "version", p.To, "previous", p.From, "error", err)
		return fmt.Errorf("selfupdate: rollback: %w", err)
	}
	m.noteRollbackLocked(p.To, p.From, reason)
	if err := removePending(m.stateDir); err != nil {
		m.log.Error("could not remove pending.json after the rollback", "error", err)
	}
	m.pending = nil
	m.state, m.lastErr = protocol.UpdateStateRolledBack, ""
	m.log.Warn("rolled back to the previous version", "failed", p.To, "restored", p.From, "reason", reason)
	return nil
}

// blameLocked remembers version as failed so it is never tried again.
// Callers hold m.mu and the state lock.
func (m *Manager) blameLocked(version string) {
	if m.stateCorrupt {
		m.log.Error("not recording the failed version: state.json is corrupt", "version", version)
		return
	}
	m.st.addFailed(version)
	if err := saveState(m.stateDir, m.st); err != nil {
		m.log.Error("could not record the failed version", "version", version, "error", err)
	}
}

// noteRollbackLocked records the last failed update (for the standing
// issue); version was blamed before. Callers hold m.mu and the state lock.
func (m *Manager) noteRollbackLocked(version, kept, reason string) {
	if m.stateCorrupt {
		return
	}
	m.st.LastRollback = &rollbackRecord{From: version, To: kept, At: m.now().UTC(), Reason: reason}
	if err := saveState(m.stateDir, m.st); err != nil {
		m.log.Error("could not record the rollback", "version", version, "error", err)
	}
}

// ReportHealthy records that the running version just proved it works. The
// agent calls it after every heartbeat or ingest request a receiver
// (primary or fallback) accepted with 2xx, the relay while its own
// readiness check keeps passing. Updates install only soon after such a
// call, and it commits a verifying update: pending.json is removed, the
// last rollback is cleared and failed versions at or below the running one
// are forgotten.
func (m *Manager) ReportHealthy() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastHealthy = m.now()
	if m.pending == nil {
		return
	}
	p := m.pending
	err := withLock(m.stateDir, func() error {
		if err := removePending(m.stateDir); err != nil {
			return err
		}
		m.pending = nil
		if m.stateCorrupt {
			return nil
		}
		m.st.LastRollback = nil
		m.st.pruneFailed(m.opts.Version)
		if err := saveState(m.stateDir, m.st); err != nil {
			m.log.Error("could not update state.json after the commit", "error", err)
		}
		return nil
	})
	if err != nil {
		m.log.Error("could not commit the update; retrying with the next proof of health", "error", err)
		return
	}
	m.state, m.lastErr, m.available, m.security = protocol.UpdateStateIdle, "", "", false
	m.log.Info("update committed", "version", p.To, "previous", p.From)
}

// rollbackDue rolls a still-pending update back when its deadline passed;
// it reports whether it did (the caller then restarts).
func (m *Manager) rollbackDue() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending == nil {
		return false
	}
	p := m.pending
	m.log.Warn(m.prod.unproven+" before the deadline; rolling back", "version", p.To, "deadline", p.Deadline)
	err := withLock(m.stateDir, func() error { return m.rollbackLocked(p, reasonDeadline) })
	if err != nil {
		m.log.Error("rollback failed; keeping the new version running", "error", err)
		return false
	}
	return true
}

// Run checks the feed until ctx ends: first after a random 1 to 5 minute
// startup delay, then every update.check_interval ±20 %, waking at the
// maintenance window's start (+0..5 min) for a deferred install. While an
// update is verifying it rolls it back when the deadline passes. After a
// swap or rollback it calls requestRestart once and returns; the caller
// then exits with ExitRestart. Call Preflight first. With mode off, or no
// trusted key, Run only watches a verifying update.
func (m *Manager) Run(ctx context.Context, requestRestart func()) {
	m.mu.Lock()
	if !m.ready {
		m.mu.Unlock()
		m.log.Error("selfupdate: Run without Preflight; self-update is off")
		<-ctx.Done()
		return
	}
	var deadlineC <-chan time.Time
	if m.pending != nil {
		deadlineC = m.after(max(0, m.pending.Deadline.Sub(m.now())))
	}
	var checkC <-chan time.Time
	if m.client != nil && m.blocked == "" {
		checkC = m.after(minStartupDelay + time.Duration(m.randN(int64(maxStartupDelay-minStartupDelay)+1)))
	}
	m.mu.Unlock()
	for {
		select {
		case <-ctx.Done():
			return
		case <-deadlineC:
			deadlineC = nil
			if m.rollbackDue() {
				requestRestart()
				return
			}
		case <-checkC:
			next, restart := m.cycle(ctx)
			if restart {
				requestRestart()
				return
			}
			checkC = m.after(max(next, minRecheck))
		}
	}
}

// Status is the self-update status for the heartbeat (Heartbeat.Update).
func (m *Manager) Status() protocol.UpdateStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := protocol.UpdateStatus{
		Mode:             m.cfg.Mode,
		Channel:          protocol.UpdateChannel(m.cfg.Channel),
		State:            m.state,
		LastError:        m.lastErr,
		AvailableVersion: m.available,
		SecurityForced:   m.security,
	}
	if !m.lastCheck.IsZero() {
		t := m.lastCheck.UTC().Truncate(time.Second)
		s.LastCheckAt = &t
	}
	switch {
	case m.blocked != "":
		s.State, s.LastError = protocol.UpdateStateError, m.blocked
	case m.pending != nil:
		s.State, s.LastError = protocol.UpdateStateVerifying, ""
	case m.cfg.Mode == protocol.UpdateModeOff && s.State != protocol.UpdateStateError:
		s.State, s.LastError = protocol.UpdateStateOff, ""
	}
	if r := m.st.LastRollback; r != nil && r.Reason != reasonSmokeTest {
		s.RolledBackFrom = r.From
	}
	return s
}

// Judged reports whether a feed check has succeeded since the start. Until
// then a missing "available" issue in Issues says nothing about releases.
func (m *Manager) Judged() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.judged
}

// policy is the update.Policy for Evaluate: auto only when the program may
// swap its binary (D4).
func (m *Manager) policy() update.Policy {
	if m.cfg.Mode == protocol.UpdateModeAuto && m.opts.Supervised && !m.opts.InContainer {
		return update.PolicyAuto
	}
	return update.PolicyNotify
}

// notifyReason explains why mode auto only notifies.
func (m *Manager) notifyReason() string {
	switch {
	case m.cfg.Mode != protocol.UpdateModeAuto:
		return ""
	case m.opts.InContainer:
		return codeContainer
	case !m.opts.Supervised:
		return codeNotSupervised
	}
	return ""
}

// checkInterval is the next regular check: check_interval ±20 %.
func (m *Manager) checkInterval() time.Duration {
	ci := m.cfg.CheckInterval
	return ci*8/10 + time.Duration(m.randN(int64(ci*4/10)+1))
}

// healthy reports whether the running version proved itself recently
// enough for the new version to be able to after a swap.
func (m *Manager) healthy(now time.Time) bool {
	return !m.lastHealthy.IsZero() && now.Sub(m.lastHealthy) <= 2*m.opts.HealthInterval+30*time.Second
}

// fail sets the error state and logs err, at warn level when the code
// changed or a day passed, at debug level otherwise. Callers hold m.mu.
func (m *Manager) fail(code string, err error, msg string) {
	m.state, m.lastErr = protocol.UpdateStateError, code
	now := m.now()
	if code != m.lastLogCode || now.Sub(m.lastLogAt) >= logRepeat {
		m.lastLogCode, m.lastLogAt = code, now
		m.log.Warn(msg, "code", code, "error", err)
		return
	}
	m.log.Debug(msg, "code", code, "error", err)
}
