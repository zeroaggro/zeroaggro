package hostupdate

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"

	"go.yaml.in/yaml/v3"

	agentconfig "github.com/zeroaggro/zeroaggro/internal/agent/config"
	"github.com/zeroaggro/zeroaggro/internal/agent/localnet"
	"github.com/zeroaggro/zeroaggro/internal/updatepolicy"
	"github.com/zeroaggro/zeroaggro/internal/updatestate"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// Defaults and bounds of the config.
const (
	DefaultConfigPath = "/etc/zeroaggro/updater.yaml"
	DefaultStateDir   = "/var/lib/zeroaggro-updater"
	DefaultDocker     = "/usr/bin/docker"

	DefaultRollbackTimeout = 5 * time.Minute
	MinRollbackTimeout     = time.Minute
	MaxRollbackTimeout     = 30 * time.Minute

	// The template copy of a rollback-unsafe install (database.snapshot_timeout).
	// At about 100 MB/s, 15 minutes copy some 90 GB.
	DefaultSnapshotTimeout = 15 * time.Minute
	MinSnapshotTimeout     = time.Minute
	MaxSnapshotTimeout     = 2 * time.Hour

	DefaultBackupTimeout = time.Hour
	MinBackupTimeout     = time.Minute
	MaxBackupTimeout     = 24 * time.Hour

	// DefaultReportInterval is the heartbeat interval the updater reports.
	// The shipped timer runs it hourly (up to 15 min late), and a run that
	// installs takes at most the unit's TimeoutStartSec (4 h), so reports
	// are at most 5 h 15 min apart; the Dead-Man's-Switch opens after 3
	// intervals (6 h) and never on a slow run (docs/host-updater.md).
	// MinReportInterval keeps that so: 3 intervals must outlast the longest
	// gap between two reports (5 h 15 min), or the switch opens falsely.
	DefaultReportInterval = 2 * time.Hour
	MinReportInterval     = 2 * time.Hour
	MaxReportInterval     = time.Duration(protocol.MaxIntervalSec) * time.Second

	// maxTokenLen bounds an ingest token.
	maxTokenLen = 4096

	// maxConfigSize bounds the config file.
	maxConfigSize = 64 << 10
)

var serviceRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,62}$`)

// Config is a validated updater config. Build it with ParseConfig or
// LoadConfig.
type Config struct {
	// Component is update.ComponentCloud or update.ComponentRelay: the
	// manifest image the updater installs.
	Component string
	// Repository is the image repository the host runs; a manifest image
	// that names another repository is refused.
	Repository string
	// Mode is auto, notify or off; Channel stable or edge; Window limits
	// automatic installs (security releases ignore it).
	Mode    protocol.UpdateMode
	Channel update.Channel
	Window  updatepolicy.Window
	// FeedURL is the feed base URL (update.ValidateFeedBaseURL).
	FeedURL string
	// Compose is the Compose project and service to update.
	Compose Compose
	// ReadinessURL is the service's readiness endpoint (GET /readyz of the
	// cloud and of the relay, ADR 0010) on its container address.
	ReadinessURL string
	// ReadinessStatus is the status a healthy service of this host answers
	// ({"status":"ok"}, or "standby" on the cloud's standby host). The
	// running version must answer it before an install, and the new one
	// after it. The cloud's has no default, so a host's role is always
	// explicit; the relay has no standby, so it is "ok" there.
	ReadinessStatus string
	// RollbackTimeout is how long a new version has to become healthy.
	RollbackTimeout time.Duration
	// BackupTimeout bounds the backup hook.
	BackupTimeout time.Duration
	// StateDir is the private state directory.
	StateDir string
	// BackupCommand is the backup hook's argv (argv[0] an absolute path),
	// run before every install. Never a shell string.
	BackupCommand []string
	// Docker is the absolute path of the docker CLI.
	Docker string
	// Report is how the run reports to the cloud like an agent.
	Report Report
	// Database is the database the service migrates, which the
	// rollback-unsafe path snapshots (ADR 0010); nil when the config has no
	// database section. Then a release whose rollback floor is above the
	// running version is only reported (rollback_unsafe_unconfigured).
	Database *Database
	// SelfUpdate is how the updater treats a newer release of its own
	// binary (ADR 0010, "The updater updates itself"): auto installs it
	// (within Window, a security release at once), notify only reports it,
	// off does neither. Independent of Mode, which is the service's.
	SelfUpdate protocol.UpdateMode
}

// Database names the database the service migrates and how the updater
// reaches it. The cloud's is Postgres: "docker compose exec -T <Service>
// psql -U <User>" over the container's local socket, which only root on
// the host can use. The relay's is its SQLite file, which the relay binary
// of the service's image works on in a one-off container with the
// service's volumes (NewSQLite).
type Database struct {
	// Service is the Compose service of Postgres (deploy/compose.yaml:
	// postgres); for the relay, compose.service itself.
	Service string
	// Name is the live database the service uses (zeroaggro); for the
	// relay always RelayDBName, the name its kept files are recorded under.
	Name DBName
	// User is the role psql connects as: a superuser (postgres), which
	// may create, rename and drop databases. Not for the relay.
	User string
	// RelayConfig is the relay config's path inside the relay's container
	// (database.relay_config, default DefaultRelayConfig), from which the
	// relay's database commands read db_path. Only for the relay.
	RelayConfig string
	// SnapshotTimeout bounds the template copy, which runs while the
	// service is stopped (database.snapshot_timeout, default
	// DefaultSnapshotTimeout). The unit's TimeoutStopSec counts it.
	SnapshotTimeout time.Duration
}

// Report configures the updater's reporting (ADR 0010, "Reporting"): after
// every run, one ingest batch with a heartbeat that carries the update
// status and a snapshot of the updater's standing issues on SourceID.
type Report struct {
	// Disabled turns reporting off (report: {disabled: true}). A config
	// must say so: a missing report section is an error.
	Disabled bool
	// Hostname is the heartbeat's hostname (default: the OS hostname).
	Hostname string
	// SourceID is "<host slug>/updater-<component>": never the agent's
	// "<host>/update", so an agent on the same host cannot collide with it.
	SourceID protocol.SourceID
	// Primary is the cloud's ingest endpoint; Fallback (URL "" when unset)
	// the home relay, which gets the report when the cloud is down.
	Primary  Endpoint
	Fallback Endpoint
	// Interval is the heartbeat interval the report states, which sizes
	// the Dead-Man's-Switch: it opens after 3 intervals without a report.
	Interval time.Duration
}

// Endpoint is one receiver: a base URL (https, or http to a loopback host)
// and the updater's own ingest token there.
type Endpoint struct {
	URL   string
	Token Token
}

// Token is an ingest token. It never prints: fmt, slog, JSON and YAML see
// "[redacted]". Reveal returns the value for the Authorization header.
type Token string

const redacted = "[redacted]"

func (Token) String() string               { return redacted }
func (Token) GoString() string             { return redacted }
func (Token) LogValue() slog.Value         { return slog.StringValue(redacted) }
func (Token) MarshalText() ([]byte, error) { return []byte(redacted), nil }
func (t Token) Reveal() string             { return string(t) }

// Compose names the Compose project and the override compose file the
// updater owns.
type Compose struct {
	// ProjectDir is the project directory (--project-directory).
	ProjectDir string
	// Files are the project's compose files, in order (--file each). With
	// --file, Compose ignores COMPOSE_FILE and does not look for
	// compose.override.yaml, so these and OverrideFile are all the compose
	// files it reads.
	Files []string
	// Service is the service to update.
	Service string
	// EnvFile is the project's env file, always <ProjectDir>/.env: the one
	// a plain "docker compose" in the project directory reads.
	EnvFile string
	// OverrideFile is the compose file the updater writes: it sets only
	// services.<Service>.image to <repository>@<digest>. It comes after
	// Files, so its image wins. The project's .env names it last in
	// COMPOSE_FILE, so a plain "docker compose" in the project directory
	// runs the same image (checkPlainCompose).
	OverrideFile string
}

// configFile mirrors the YAML layout.
type configFile struct {
	Component       string        `yaml:"component"`
	Repository      string        `yaml:"repository"`
	Mode            string        `yaml:"mode"`
	Channel         string        `yaml:"channel"`
	Window          string        `yaml:"window"`
	FeedURL         string        `yaml:"feed_url"`
	Compose         composeFile   `yaml:"compose"`
	ReadinessURL    string        `yaml:"readiness_url"`
	ReadinessStatus string        `yaml:"readiness_status"`
	RollbackTimeout string        `yaml:"rollback_timeout"`
	BackupTimeout   string        `yaml:"backup_timeout"`
	StateDir        string        `yaml:"state_dir"`
	BackupCommand   []string      `yaml:"backup_command"`
	Docker          string        `yaml:"docker"`
	Report          *reportFile   `yaml:"report"`
	Database        *databaseFile `yaml:"database"`
	SelfUpdate      string        `yaml:"self_update"`
}

type databaseFile struct {
	Service         string `yaml:"service"`
	Name            string `yaml:"name"`
	User            string `yaml:"user"`
	RelayConfig     string `yaml:"relay_config"`
	SnapshotTimeout string `yaml:"snapshot_timeout"`
}

type reportFile struct {
	Disabled      bool   `yaml:"disabled"`
	Hostname      string `yaml:"hostname"`
	PrimaryURL    string `yaml:"primary_url"`
	PrimaryToken  string `yaml:"primary_token"`
	FallbackURL   string `yaml:"fallback_url"`
	FallbackToken string `yaml:"fallback_token"`
	Interval      string `yaml:"interval"`
}

type composeFile struct {
	ProjectDir   string   `yaml:"project_dir"`
	Files        []string `yaml:"files"`
	Service      string   `yaml:"service"`
	EnvFile      string   `yaml:"env_file"`
	OverrideFile string   `yaml:"override_file"`
}

// LoadConfig reads and parses the config file at path. The file steers
// what root runs, so it must be private to this process's user, and no
// directory above it may be changed by other users
// (updatestate.CheckFileTree). It holds ingest tokens, so it must not be
// readable by group or others either (mode 0600).
func LoadConfig(path string) (Config, error) {
	if err := updatestate.CheckFileTree(path); err != nil {
		return Config{}, fmt.Errorf("config: %w", err)
	}
	if err := checkUnreadable(path); err != nil {
		return Config{}, fmt.Errorf("config: %w", err)
	}
	data, _, err := updatestate.ReadFile(path, maxConfigSize)
	if err != nil {
		return Config{}, fmt.Errorf("config: %w", err)
	}
	cfg, err := ParseConfig(data)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// checkUnreadable refuses a file that group or others can read. Windows
// has no such mode bits; the updater does not run there.
func checkUnreadable(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("%s has mode %04o; it holds ingest tokens, so group and others must have no access (chmod 0600)", path, perm)
	}
	return nil
}

// ParseConfig decodes one strict YAML document (unknown fields are errors)
// and validates it.
func ParseConfig(data []byte) (Config, error) {
	var f configFile
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		if errors.Is(err, io.EOF) {
			return Config{}, errors.New("config: empty")
		}
		return Config{}, fmt.Errorf("config: %w", err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return Config{}, errors.New("config: the file must contain exactly one YAML document")
	}
	return f.resolve()
}

func (f configFile) resolve() (Config, error) {
	var errs []error
	fail := func(field, format string, args ...any) {
		errs = append(errs, fmt.Errorf("config: %s: %s", field, fmt.Sprintf(format, args...)))
	}
	cfg := Config{
		Component:    f.Component,
		Repository:   f.Repository,
		Mode:         protocol.UpdateModeAuto,
		Channel:      update.ChannelStable,
		FeedURL:      update.DefaultFeedBaseURL,
		ReadinessURL: f.ReadinessURL,
		StateDir:     DefaultStateDir,
		Docker:       DefaultDocker,
		SelfUpdate:   protocol.UpdateModeAuto,
	}
	if f.Component != update.ComponentCloud && f.Component != update.ComponentRelay {
		fail("component", `must be "cloud" or "relay", got %q`, f.Component)
	}
	if err := ValidateRepository(f.Repository); err != nil {
		fail("repository", "%v", err)
	}
	if f.Mode != "" {
		cfg.Mode = protocol.UpdateMode(f.Mode)
		if !cfg.Mode.Valid() {
			fail("mode", `must be "auto", "notify" or "off", got %q`, f.Mode)
		}
	}
	if f.SelfUpdate != "" {
		cfg.SelfUpdate = protocol.UpdateMode(f.SelfUpdate)
		if !cfg.SelfUpdate.Valid() {
			fail("self_update", `must be "auto", "notify" or "off", got %q`, f.SelfUpdate)
		}
	}
	if f.Channel != "" {
		cfg.Channel = update.Channel(f.Channel)
		if !cfg.Channel.Valid() {
			fail("channel", `must be "stable" or "edge", got %q`, f.Channel)
		}
	}
	w, err := updatepolicy.ParseWindow(f.Window)
	if err != nil {
		fail("window", "%v", err)
	}
	cfg.Window = w
	if f.FeedURL != "" {
		if err := update.ValidateFeedBaseURL(f.FeedURL); err != nil {
			fail("feed_url", "%v", err)
		}
		cfg.FeedURL = f.FeedURL
	}
	if err := validateReadinessURL(f.ReadinessURL); err != nil {
		fail("readiness_url", "%v", err)
	}
	cfg.ReadinessStatus = f.ReadinessStatus
	switch {
	case f.Component == update.ComponentRelay && f.ReadinessStatus == "":
		cfg.ReadinessStatus = readinessOK
	case f.Component == update.ComponentRelay && f.ReadinessStatus != readinessOK:
		fail("readiness_status", `must be "ok" for the relay, got %q: the relay has no standby (the standby gate and the "standby" status are the cloud's)`, f.ReadinessStatus)
	case f.ReadinessStatus == "":
		fail("readiness_status", `is required: the status this host's healthy service answers, "ok" (the cloud's active host) or "standby" (the cloud's standby host)`)
	case f.Component == update.ComponentCloud && f.ReadinessStatus != "ok" && f.ReadinessStatus != "standby":
		fail("readiness_status", `must be "ok" or "standby" for the cloud, got %q`, f.ReadinessStatus)
	case !statusRE.MatchString(f.ReadinessStatus):
		fail("readiness_status", "must be a status code ([a-z_]), got %q", f.ReadinessStatus)
	}
	cfg.RollbackTimeout = boundedDuration(fail, "rollback_timeout", f.RollbackTimeout, DefaultRollbackTimeout, MinRollbackTimeout, MaxRollbackTimeout)
	cfg.BackupTimeout = boundedDuration(fail, "backup_timeout", f.BackupTimeout, DefaultBackupTimeout, MinBackupTimeout, MaxBackupTimeout)
	if f.StateDir != "" {
		cfg.StateDir = absPath(fail, "state_dir", f.StateDir)
	}
	if f.Docker != "" {
		cfg.Docker = absPath(fail, "docker", f.Docker)
	}
	switch {
	case len(f.BackupCommand) == 0:
		fail("backup_command", "is required: the argv of the backup run before every install (an explicit no-op such as [\"/bin/true\"] skips it)")
	case !isAbs(f.BackupCommand[0]):
		fail("backup_command", "argv[0] must be an absolute path, got %q", f.BackupCommand[0])
	}
	for i, a := range f.BackupCommand {
		if a == "" || strings.ContainsFunc(a, isControl) {
			fail("backup_command", "argument %d must be non-empty without control characters", i)
		}
	}
	cfg.BackupCommand = append([]string(nil), f.BackupCommand...)

	c := f.Compose
	cfg.Compose = Compose{Service: c.Service}
	if c.ProjectDir == "" {
		fail("compose.project_dir", "is required")
	} else {
		cfg.Compose.ProjectDir = absPath(fail, "compose.project_dir", c.ProjectDir)
	}
	if len(c.Files) == 0 {
		fail("compose.files", "is required: every compose file of the project, as absolute paths (each is passed as --file)")
	}
	for _, p := range c.Files {
		f := absPath(fail, "compose.files", p)
		if slices.Contains(cfg.Compose.Files, f) {
			fail("compose.files", "lists %s twice", f)
		}
		cfg.Compose.Files = append(cfg.Compose.Files, f)
	}
	if !serviceRE.MatchString(c.Service) {
		fail("compose.service", "must be a Compose service name ([a-zA-Z0-9][a-zA-Z0-9_.-]*), got %q", c.Service)
	}
	if cfg.Compose.ProjectDir != "" {
		cfg.Compose.EnvFile = filepath.Join(cfg.Compose.ProjectDir, ".env")
		// A plain "docker compose" reads only <project_dir>/.env, so the
		// updater uses no other env file.
		if c.EnvFile != "" && absPath(fail, "compose.env_file", c.EnvFile) != cfg.Compose.EnvFile {
			fail("compose.env_file", "must be %s (a plain docker compose in the project directory reads only that file), got %q", cfg.Compose.EnvFile, c.EnvFile)
		}
	}
	if c.OverrideFile == "" {
		fail("compose.override_file", "is required")
	} else {
		o := absPath(fail, "compose.override_file", c.OverrideFile)
		cfg.Compose.OverrideFile = o
		switch {
		case o == cfg.Compose.EnvFile:
			fail("compose.override_file", "must not be the project's env file")
		case slices.Contains(cfg.Compose.Files, o):
			fail("compose.override_file", "must not be one of compose.files: the updater owns it")
		case within(cfg.StateDir, o):
			// The updater rewrites its state files there; the override must
			// never collide with one of them or their temporary files.
			fail("compose.override_file", "must not be inside state_dir %s", cfg.StateDir)
		case strings.ContainsRune(o, filepath.ListSeparator):
			// It is listed in COMPOSE_FILE, whose separator this is.
			fail("compose.override_file", "must not contain %q (COMPOSE_FILE's separator)", filepath.ListSeparator)
		}
	}
	for _, p := range cfg.Compose.Files {
		if strings.ContainsRune(p, filepath.ListSeparator) {
			fail("compose.files", "%s must not contain %q (COMPOSE_FILE's separator)", p, filepath.ListSeparator)
		}
	}
	if slices.Contains(cfg.Compose.Files, cfg.Compose.EnvFile) {
		fail("compose.files", "must not list the env file")
	}
	cfg.Report = f.Report.resolve(fail, f.Component)
	cfg.Database = f.Database.resolve(fail, f.Component, c.Service)
	if len(errs) > 0 {
		return Config{}, errors.Join(errs...)
	}
	return cfg, nil
}

// roleRE is a Postgres role name the updater accepts (no quoting needed).
var roleRE = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// reservedDBNames are databases that are never the service's own.
var reservedDBNames = []DBName{"postgres", "template0", "template1"}

func (d *databaseFile) resolve(fail func(string, string, ...any), component, service string) *Database {
	if d == nil {
		return nil
	}
	if component == update.ComponentRelay {
		return d.resolveRelay(fail, service)
	}
	if d.RelayConfig != "" {
		fail("database.relay_config", "is only for the relay component")
	}
	db := &Database{Service: d.Service, Name: DBName(d.Name), User: d.User}
	switch {
	case !serviceRE.MatchString(d.Service):
		fail("database.service", "must be the Compose service of Postgres ([a-zA-Z0-9][a-zA-Z0-9_.-]*), got %q", d.Service)
	case d.Service == service:
		fail("database.service", "must not be compose.service %q: that is the service the updater stops and switches", service)
	}
	switch {
	case d.Name == "":
		fail("database.name", "is required, e.g. zeroaggro")
	case len(d.Name) > maxLiveDBName || !db.Name.Valid():
		fail("database.name", "must be a database name of [a-z0-9_] starting with a letter or underscore, at most %d bytes, got %q", maxLiveDBName, d.Name)
	case slices.Contains(reservedDBNames, db.Name):
		fail("database.name", "must be the service's own database, not %q", d.Name)
	}
	if !roleRE.MatchString(d.User) {
		fail("database.user", "must be the superuser role psql connects as over the container's local socket ([a-z0-9_]), e.g. postgres; got %q", d.User)
	}
	db.SnapshotTimeout = boundedDuration(fail, "database.snapshot_timeout", d.SnapshotTimeout, DefaultSnapshotTimeout, MinSnapshotTimeout, MaxSnapshotTimeout)
	return db
}

// RelayDBName is the relay's live database in the updater's records: its
// snapshot of version v is recorded as relay_pre_<v> and is the file
// <db_path>.pre_<v> (sqlite.go).
const RelayDBName DBName = "relay"

// DefaultRelayConfig is the relay config's path in the relay image
// (public/Dockerfile's CMD).
const DefaultRelayConfig = "/etc/zeroaggro/relay.json"

// resolveRelay resolves the relay's database section: the SQLite file of
// compose.service itself, so it names no service, database or user.
func (d *databaseFile) resolveRelay(fail func(string, string, ...any), service string) *Database {
	for field, v := range map[string]string{"service": d.Service, "name": d.Name, "user": d.User} {
		if v != "" {
			fail("database."+field, "is only for the cloud's Postgres: the relay's database is the SQLite file of compose.service (db_path in its config)")
		}
	}
	db := &Database{Service: service, Name: RelayDBName, RelayConfig: DefaultRelayConfig}
	if d.RelayConfig != "" {
		// A path inside the container, so always a slash path.
		if !path.IsAbs(d.RelayConfig) || path.Clean(d.RelayConfig) != d.RelayConfig || strings.ContainsFunc(d.RelayConfig, isControl) {
			fail("database.relay_config", "must be the clean absolute path of the relay config inside its container, got %q", d.RelayConfig)
		}
		db.RelayConfig = d.RelayConfig
	}
	db.SnapshotTimeout = boundedDuration(fail, "database.snapshot_timeout", d.SnapshotTimeout, DefaultSnapshotTimeout, MinSnapshotTimeout, MaxSnapshotTimeout)
	return db
}

// osHostname is the OS hostname; a test seam.
var osHostname = os.Hostname

func (r *reportFile) resolve(fail func(string, string, ...any), component string) Report {
	if r == nil {
		fail("report", "is required: the cloud ingest endpoint and the updater's own token (or report: {disabled: true})")
		return Report{}
	}
	if r.Disabled {
		if *r != (reportFile{Disabled: true}) {
			fail("report", "disabled is true, so it must not set anything else")
		}
		return Report{Disabled: true}
	}
	rep := Report{
		Primary:  endpoint(fail, "report.primary_url", r.PrimaryURL, "report.primary_token", r.PrimaryToken, true),
		Interval: boundedDuration(fail, "report.interval", r.Interval, DefaultReportInterval, MinReportInterval, MaxReportInterval),
	}
	if rep.Interval%time.Second != 0 {
		fail("report.interval", "must be a whole number of seconds, got %s", rep.Interval)
	}
	switch {
	case r.FallbackURL != "":
		rep.Fallback = endpoint(fail, "report.fallback_url", r.FallbackURL, "report.fallback_token", r.FallbackToken, false)
		if strings.EqualFold(rep.Fallback.URL, rep.Primary.URL) {
			fail("report.fallback_url", "must differ from primary_url")
		}
	case r.FallbackToken != "":
		fail("report.fallback_token", "is set but fallback_url is not")
	}
	rep.Hostname = r.Hostname
	if rep.Hostname == "" {
		h, err := osHostname()
		if err != nil {
			fail("report.hostname", "is not set and the OS hostname is unavailable (%v)", err)
			return rep
		}
		rep.Hostname = h
	}
	switch {
	case strings.TrimSpace(rep.Hostname) == "":
		fail("report.hostname", "must not be blank")
	case len(rep.Hostname) > protocol.MaxHeartbeatFieldLen:
		fail("report.hostname", "must be at most %d bytes", protocol.MaxHeartbeatFieldLen)
	case strings.ContainsFunc(rep.Hostname, isControl):
		fail("report.hostname", "must not contain control characters")
	}
	rep.SourceID = protocol.SourceID(agentconfig.SanitizeHost(rep.Hostname) + "/updater-" + component)
	if err := rep.SourceID.Validate(); err != nil {
		fail("report.hostname", "gives the invalid source ID %q: %v", rep.SourceID, err)
	}
	return rep
}

// endpoint validates one receiver. The token is never part of a message.
// Plain http is accepted only to a loopback host: the updater runs as root
// on a server, and its token must not cross a network in the clear (a home
// relay is reached over https, see docs/host-updater.md).
func endpoint(fail func(string, string, ...any), urlField, raw, tokenField, token string, required bool) Endpoint {
	if raw == "" {
		if required {
			fail(urlField, "is required")
		}
		return Endpoint{}
	}
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		fail(urlField, "is not a valid URL")
	case u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "":
		fail(urlField, "must be an absolute URL with a host, without user info, query or fragment")
	case u.Scheme == "https":
	case u.Scheme == "http" && localnet.IsLoopbackHost(u.Hostname()):
	default:
		fail(urlField, "must be https (plain http only to a loopback host), got %q", raw)
	}
	switch {
	case token == "":
		fail(tokenField, "is required")
	case len(token) > maxTokenLen:
		fail(tokenField, "must be at most %d bytes", maxTokenLen)
	case strings.ContainsFunc(token, func(c rune) bool { return unicode.IsSpace(c) || unicode.IsControl(c) }):
		fail(tokenField, "must not contain whitespace or control characters")
	}
	return Endpoint{URL: strings.TrimRight(raw, "/"), Token: Token(token)}
}

// validateReadinessURL accepts an absolute http(s) URL with a host and no
// user info or fragment.
func validateReadinessURL(s string) error {
	if s == "" {
		return errors.New("is required, e.g. http://172.31.250.3:8080/readyz")
	}
	u, err := url.Parse(s)
	if err != nil {
		return errors.New("is not a valid URL")
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return errors.New("must be an absolute http or https URL with a host, without user info or fragment")
	}
	return nil
}

func boundedDuration(fail func(string, string, ...any), field, s string, def, min, max time.Duration) time.Duration {
	if s == "" {
		return def
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		fail(field, "must be a duration such as \"5m\", got %q", s)
		return def
	}
	if d < min || d > max {
		fail(field, "must be between %s and %s, got %s", min, max, d)
	}
	return d
}

func absPath(fail func(string, string, ...any), field, p string) string {
	switch {
	case strings.ContainsFunc(p, isControl):
		fail(field, "must not contain control characters")
	case !isAbs(p):
		fail(field, "must be an absolute path, got %q", p)
	}
	return filepath.Clean(p)
}

func isControl(r rune) bool { return unicode.IsControl(r) }

// within reports whether p is dir or inside it (both clean).
func within(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// isAbs is filepath.IsAbs, except that a slash-rooted path also counts on
// Windows, where the updater only runs in tests.
func isAbs(p string) bool { return filepath.IsAbs(p) || path.IsAbs(filepath.ToSlash(p)) }
