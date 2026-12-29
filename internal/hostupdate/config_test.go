package hostupdate

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

const fullConfig = `
component: cloud
repository: git.example.com/acme/zeroaggro-cloud
mode: auto
channel: edge
self_update: notify
window: "Mon-Fri 02:00-04:00 UTC"
feed_url: https://feed.example.com/v1
compose:
  project_dir: /opt/zeroaggro/deploy
  files: [/opt/zeroaggro/deploy/compose.yaml, /opt/zeroaggro/deploy/compose.prod.yaml]
  service: cloud
  override_file: /etc/zeroaggro/cloud-image.yaml
readiness_url: http://172.31.250.3:8080/readyz
readiness_status: standby
rollback_timeout: 10m
backup_timeout: 2h
state_dir: /var/lib/zeroaggro-updater
backup_command: ["/usr/bin/systemctl", "start", "zeroaggro-backup"]
docker: /usr/local/bin/docker
database:
  service: postgres
  name: zeroaggro
  user: postgres
report:
  hostname: vps2.example.net
  primary_url: https://in.example.com/
  primary_token: za_primary_secret
  fallback_url: https://relay.example.net:8443
  fallback_token: za_fallback_secret
  interval: 3h
`

func TestParseConfig(t *testing.T) {
	cfg, err := ParseConfig([]byte(fullConfig))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Component != update.ComponentCloud || cfg.Repository != testRepo || cfg.Mode != protocol.UpdateModeAuto ||
		cfg.Channel != update.ChannelEdge || cfg.Window.String() != "Mon-Fri 02:00-04:00 UTC" ||
		cfg.FeedURL != "https://feed.example.com/v1" || cfg.RollbackTimeout != 10*time.Minute || cfg.BackupTimeout != 2*time.Hour ||
		cfg.Docker != filepath.Clean("/usr/local/bin/docker") || !slices.Equal(cfg.BackupCommand, []string{"/usr/bin/systemctl", "start", "zeroaggro-backup"}) ||
		cfg.SelfUpdate != protocol.UpdateModeNotify {
		t.Fatalf("config %+v", cfg)
	}
	c := cfg.Compose
	if c.ProjectDir != filepath.Clean("/opt/zeroaggro/deploy") || c.Service != "cloud" ||
		c.EnvFile != filepath.Join(filepath.Clean("/opt/zeroaggro/deploy"), ".env") ||
		c.OverrideFile != filepath.Clean("/etc/zeroaggro/cloud-image.yaml") ||
		!slices.Equal(c.Files, []string{filepath.Clean("/opt/zeroaggro/deploy/compose.yaml"), filepath.Clean("/opt/zeroaggro/deploy/compose.prod.yaml")}) {
		t.Fatalf("compose %+v", c)
	}
	if db := cfg.Database; db == nil || *db != (Database{Service: "postgres", Name: "zeroaggro", User: "postgres", SnapshotTimeout: DefaultSnapshotTimeout}) {
		t.Fatalf("database %+v", db)
	}
	long, err := ParseConfig([]byte(strings.Replace(fullConfig, "  user: postgres\n", "  user: postgres\n  snapshot_timeout: 45m\n", 1)))
	if err != nil || long.Database.SnapshotTimeout != 45*time.Minute {
		t.Fatalf("snapshot_timeout 45m: %+v %v", long.Database, err)
	}
	if cfg.ReadinessStatus != "standby" {
		t.Fatalf("readiness_status %q", cfg.ReadinessStatus)
	}
	r := cfg.Report
	if r.Disabled || r.Hostname != "vps2.example.net" || r.SourceID != "vps2.example.net/updater-cloud" ||
		r.Primary.URL != "https://in.example.com" || r.Primary.Token.Reveal() != "za_primary_secret" ||
		r.Fallback.URL != "https://relay.example.net:8443" || r.Fallback.Token.Reveal() != "za_fallback_secret" ||
		r.Interval != 3*time.Hour {
		t.Fatalf("report %+v", r)
	}
}

func TestParseConfigDefaults(t *testing.T) {
	stubHostname(t, "Home-Box", nil)
	cfg, err := ParseConfig([]byte(`
component: relay
repository: git.example.com/acme/zeroaggro-relay
compose: {project_dir: /srv/relay, files: [/srv/relay/compose.yaml], service: relay, override_file: /srv/relay/image.yaml}
readiness_url: http://127.0.0.1:8090/healthz
readiness_status: ok
backup_command: [/bin/true]
report: {primary_url: http://127.0.0.1:8090, primary_token: tok}
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Mode != protocol.UpdateModeAuto || cfg.Channel != update.ChannelStable || !cfg.Window.IsZero() ||
		cfg.FeedURL != update.DefaultFeedBaseURL || cfg.RollbackTimeout != DefaultRollbackTimeout ||
		cfg.BackupTimeout != DefaultBackupTimeout || cfg.StateDir != DefaultStateDir || cfg.Docker != DefaultDocker ||
		cfg.SelfUpdate != protocol.UpdateModeAuto ||
		cfg.Compose.EnvFile != filepath.Join(filepath.Clean("/srv/relay"), ".env") {
		t.Fatalf("defaults %+v", cfg)
	}
	if cfg.Database != nil {
		t.Fatalf("database %+v without a section", cfg.Database)
	}
	r := cfg.Report
	if r.Hostname != "Home-Box" || r.SourceID != "Home-Box/updater-relay" || r.Interval != DefaultReportInterval ||
		r.Primary.URL != "http://127.0.0.1:8090" || r.Fallback != (Endpoint{}) {
		t.Fatalf("report defaults %+v", r)
	}
}

const relayConfig = `
component: relay
repository: git.example.com/acme/zeroaggro-relay
compose: {project_dir: /srv/relay, files: [/srv/relay/compose.yaml], service: relay, override_file: /srv/relay/image.yaml}
readiness_url: http://127.0.0.1:8090/readyz
backup_command: [/usr/bin/docker, compose, run, --rm, --no-deps, -T, relay, backup, -dir, /var/lib/zeroaggro/backups, -keep, "7"]
report: {primary_url: http://127.0.0.1:8090, primary_token: tok}
`

// The relay's database is the SQLite file of compose.service; it has no
// standby, so its readiness status is always "ok".
func TestParseConfigRelay(t *testing.T) {
	stubHostname(t, "Home-Box", nil)
	cfg, err := ParseConfig([]byte(relayConfig))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ReadinessStatus != "ok" || cfg.Database != nil {
		t.Fatalf("readiness_status %q, database %+v", cfg.ReadinessStatus, cfg.Database)
	}
	cfg, err = ParseConfig([]byte(relayConfig + "readiness_status: ok\ndatabase: {}\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := Database{Service: "relay", Name: RelayDBName, RelayConfig: DefaultRelayConfig, SnapshotTimeout: DefaultSnapshotTimeout}
	if cfg.Database == nil || *cfg.Database != want {
		t.Fatalf("database %+v, want %+v", cfg.Database, want)
	}
	cfg, err = ParseConfig([]byte(relayConfig + "database: {relay_config: /config/relay.json, snapshot_timeout: 20m}\n"))
	if err != nil || cfg.Database.RelayConfig != "/config/relay.json" || cfg.Database.SnapshotTimeout != 20*time.Minute {
		t.Fatalf("database %+v %v", cfg.Database, err)
	}
	for name, tc := range map[string]struct{ add, err string }{
		"standby":           {"readiness_status: standby\n", "the relay has no standby"},
		"other status":      {"readiness_status: degraded\n", "readiness_status"},
		"db service":        {"database: {service: postgres}\n", "database.service: is only for the cloud"},
		"db name":           {"database: {name: relay}\n", "database.name: is only for the cloud"},
		"db user":           {"database: {user: postgres}\n", "database.user: is only for the cloud"},
		"relative config":   {"database: {relay_config: relay.json}\n", "database.relay_config"},
		"unclean config":    {"database: {relay_config: /etc/../relay.json}\n", "database.relay_config"},
		"windows config":    {"database: {relay_config: 'C:\\relay.json'}\n", "database.relay_config"},
		"snapshot too long": {"database: {snapshot_timeout: 3h}\n", "database.snapshot_timeout"},
	} {
		if _, err := ParseConfig([]byte(relayConfig + tc.add)); err == nil || !strings.Contains(err.Error(), tc.err) {
			t.Errorf("%s: err = %v, want it to mention %q", name, err, tc.err)
		}
	}
}

func TestParseConfigRejects(t *testing.T) {
	for name, tc := range map[string]struct{ from, to, err string }{
		"unknown field":        {"mode: auto", "mode: auto\nimage: x", "field image not found"},
		"unknown component":    {"component: cloud", "component: agent", "component"},
		"tag in repository":    {"zeroaggro-cloud\n", "zeroaggro-cloud:latest\n", "repository"},
		"digest repository":    {"zeroaggro-cloud\n", "zeroaggro-cloud@sha256:" + strings.Repeat("a", 64) + "\n", "repository"},
		"no registry host":     {"git.example.com/acme/zeroaggro-cloud", "acme/zeroaggro-cloud", "repository"},
		"upper-case path":      {"acme/zeroaggro-cloud", "Acme/zeroaggro-cloud", "repository"},
		"mode":                 {"mode: auto", "mode: always", "mode"},
		"channel":              {"channel: edge", "channel: beta", "channel"},
		"self_update":          {"self_update: notify", "self_update: yes", "self_update"},
		"self_update case":     {"self_update: notify", "self_update: Auto", "self_update"},
		"window":               {`"Mon-Fri 02:00-04:00 UTC"`, `"whenever"`, "window"},
		"http feed":            {"https://feed.example.com/v1", "http://feed.example.com/v1", "feed_url"},
		"readiness user info":  {"http://172.31.250.3", "http://u:p@172.31.250.3", "readiness_url"},
		"readiness scheme":     {"http://172.31.250.3:8080/readyz", "file:///etc/passwd", "readiness_url"},
		"rollback too short":   {"rollback_timeout: 10m", "rollback_timeout: 10s", "rollback_timeout"},
		"rollback int":         {"rollback_timeout: 10m", "rollback_timeout: 600", "rollback_timeout"},
		"relative state":       {"state_dir: /var/lib/zeroaggro-updater", "state_dir: state", "state_dir"},
		"relative project":     {"project_dir: /opt/zeroaggro/deploy", "project_dir: deploy", "project_dir"},
		"service flag":         {"service: cloud", "service: --all", "service"},
		"shell backup":         {`["/usr/bin/systemctl", "start", "zeroaggro-backup"]`, `"systemctl start zeroaggro-backup"`, "cannot unmarshal"},
		"relative backup":      {`["/usr/bin/systemctl"`, `["systemctl"`, "backup_command"},
		"no backup":            {`backup_command: ["/usr/bin/systemctl", "start", "zeroaggro-backup"]`, "", "backup_command"},
		"relative docker":      {"docker: /usr/local/bin/docker", "docker: docker", "docker"},
		"no override":          {"  override_file: /etc/zeroaggro/cloud-image.yaml\n", "", "override_file"},
		"old override name":    {"  override_file:", "  override_env_file:", "override_env_file"},
		"override is .env":     {"/etc/zeroaggro/cloud-image.yaml", "/opt/zeroaggro/deploy/.env", "override_file"},
		"override is compose":  {"/etc/zeroaggro/cloud-image.yaml", "/opt/zeroaggro/deploy/compose.yaml", "override_file"},
		"override in state":    {"/etc/zeroaggro/cloud-image.yaml", "/var/lib/zeroaggro-updater/state.json", "inside state_dir"},
		"override temp state":  {"/etc/zeroaggro/cloud-image.yaml", "/var/lib/zeroaggro-updater/.state.json.tmp", "inside state_dir"},
		"override is state":    {"/etc/zeroaggro/cloud-image.yaml", "/var/lib/zeroaggro-updater", "inside state_dir"},
		"no compose files":     {"  files: [/opt/zeroaggro/deploy/compose.yaml, /opt/zeroaggro/deploy/compose.prod.yaml]\n", "", "compose.files"},
		"relative compose":     {"[/opt/zeroaggro/deploy/compose.yaml,", "[compose.yaml,", "compose.files"},
		"compose twice":        {"/opt/zeroaggro/deploy/compose.prod.yaml]", "/opt/zeroaggro/deploy/compose.yaml]", "twice"},
		"env is compose":       {"  service: cloud\n", "  service: cloud\n  env_file: /opt/zeroaggro/deploy/compose.yaml\n", "env_file"},
		"env not .env":         {"  service: cloud\n", "  service: cloud\n  env_file: /etc/zeroaggro/cloud.env\n", "env_file"},
		"image variable gone":  {"  service: cloud\n", "  service: cloud\n  image_variable: ZEROAGGRO_CLOUD_IMAGE\n", "image_variable"},
		"two documents":        {"docker: /usr/local/bin/docker\n", "docker: /usr/local/bin/docker\n---\nmode: off\n", "exactly one"},
		"no readiness status":  {"readiness_status: standby\n", "", "readiness_status: is required"},
		"cloud status":         {"readiness_status: standby", "readiness_status: degraded", "readiness_status"},
		"status not a code":    {"readiness_status: standby", "readiness_status: OK", "readiness_status"},
		"disabled and set":     {"report:\n", "report:\n  disabled: true\n", "disabled is true"},
		"no primary url":       {"  primary_url: https://in.example.com/\n", "", "report.primary_url: is required"},
		"no primary token":     {"  primary_token: za_primary_secret\n", "", "report.primary_token: is required"},
		"plain http remote":    {"https://in.example.com/", "http://in.example.com/", "report.primary_url"},
		"http private":         {"https://in.example.com/", "http://10.0.0.5:8080", "report.primary_url"},
		"report user info":     {"https://in.example.com/", "https://u:p@in.example.com/", "report.primary_url"},
		"report query":         {"https://in.example.com/", "https://in.example.com/?a=b", "report.primary_url"},
		"report scheme":        {"https://in.example.com/", "ftp://in.example.com/", "report.primary_url"},
		"token space":          {"za_primary_secret", `"za primary"`, "report.primary_token: must not contain whitespace"},
		"token too long":       {"za_primary_secret", strings.Repeat("t", maxTokenLen+1), "report.primary_token: must be at most"},
		"fallback is primary":  {"https://relay.example.net:8443", "https://in.example.com", "must differ"},
		"fallback token only":  {"  fallback_url: https://relay.example.net:8443\n", "", "fallback_url is not"},
		"fallback no token":    {"  fallback_token: za_fallback_secret\n", "", "report.fallback_token: is required"},
		"interval too short":   {"interval: 3h", "interval: 90m", "report.interval"},
		"interval fraction":    {"interval: 3h", "interval: 3h0m0.5s", "whole number of seconds"},
		"blank hostname":       {"hostname: vps2.example.net", `hostname: "  "`, "report.hostname: must not be blank"},
		"control hostname":     {"hostname: vps2.example.net", `hostname: "a\tb"`, "report.hostname"},
		"db unknown field":     {"  user: postgres\n", "  user: postgres\n  password: x\n", "field password not found"},
		"db service flag":      {"  service: postgres\n", "  service: --all\n", "database.service"},
		"db is the service":    {"  service: postgres\n", "  service: cloud\n", "must not be compose.service"},
		"db no name":           {"  name: zeroaggro\n", "", "database.name: is required"},
		"db upper case":        {"  name: zeroaggro\n", "  name: ZeroAggro\n", "database.name"},
		"db quote":             {"  name: zeroaggro\n", "  name: 'zero\"aggro'\n", "database.name"},
		"db too long":          {"  name: zeroaggro\n", "  name: " + strings.Repeat("z", maxLiveDBName+1) + "\n", "database.name"},
		"db postgres":          {"  name: zeroaggro\n", "  name: postgres\n", "database.name"},
		"db template":          {"  name: zeroaggro\n", "  name: template1\n", "database.name"},
		"db user":              {"  user: postgres\n", "  user: \"postgres; DROP\"\n", "database.user"},
		"db no user":           {"  user: postgres\n", "", "database.user"},
		"db snapshot timeout":  {"  user: postgres\n", "  user: postgres\n  snapshot_timeout: 30s\n", "database.snapshot_timeout"},
		"db snapshot too long": {"  user: postgres\n", "  user: postgres\n  snapshot_timeout: 3h\n", "database.snapshot_timeout"},
		"db snapshot garbage":  {"  user: postgres\n", "  user: postgres\n  snapshot_timeout: soon\n", "database.snapshot_timeout"},
		"db relay_config":      {"  user: postgres\n", "  user: postgres\n  relay_config: /etc/zeroaggro/relay.json\n", "database.relay_config: is only for the relay"},
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(fullConfig, tc.from) {
				t.Fatalf("fixture lacks %q", tc.from)
			}
			_, err := ParseConfig([]byte(strings.Replace(fullConfig, tc.from, tc.to, 1)))
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.err)
			}
		})
	}
	if _, err := ParseConfig(nil); err == nil {
		t.Error("an empty config passed")
	}
}

func TestImageRef(t *testing.T) {
	ref, err := NewImageRef(testRepo, digest('a'))
	if err != nil || ref.String() != testRepo+"@"+digest('a') {
		t.Fatalf("%v %v", ref, err)
	}
	for _, d := range []string{"", "sha256:abc", "sha512:" + strings.Repeat("a", 64), "sha256:" + strings.Repeat("A", 64),
		"latest", "sha256:" + strings.Repeat("a", 64) + "\n"} {
		if _, err := NewImageRef(testRepo, d); err == nil {
			t.Errorf("digest %q accepted", d)
		}
	}
	for _, r := range []string{"localhost/x", "localhost:5000/a/b", "registry.example.com:443/a_b/c-d", "10.0.0.1:5000/x"} {
		if err := ValidateRepository(r); err != nil {
			t.Errorf("repository %q: %v", r, err)
		}
	}
	for _, r := range []string{"x", "-x.com/a", "a.com/", "a.com//b", "a.com/b:tag", "a.com/b c", "a.com/b\n", "a.com/b$x"} {
		if err := ValidateRepository(r); err == nil {
			t.Errorf("repository %q accepted", r)
		}
	}
	if got := digestOf(testRepo, []string{"other.example.com/x@" + digest('a'), testRepo + "@" + digest('c'), testRepo + "@" + digest('b'), testRepo + "@bad"}); got != digest('b') {
		t.Errorf("digestOf = %q", got)
	}
}

func TestWithin(t *testing.T) {
	dir := filepath.Clean("/var/lib/zeroaggro-updater")
	for p, want := range map[string]bool{
		"/var/lib/zeroaggro-updater":            true,
		"/var/lib/zeroaggro-updater/state.json": true,
		"/var/lib/zeroaggro-updater/a/b":        true,
		"/var/lib/zeroaggro-updater-x/image":    false,
		"/var/lib/image.env":                    false,
		"/etc/zeroaggro/cloud-image.yaml":       false,
	} {
		if got := within(dir, filepath.Clean(p)); got != want {
			t.Errorf("within(%s, %s) = %v", dir, p, got)
		}
	}
}
