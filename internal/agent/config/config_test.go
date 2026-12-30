package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

const minimal = `
primary_url: https://cloud.example.com/
primary_token: tok-primary
`

func host(name string) func() (string, error) {
	return func() (string, error) { return name, nil }
}

func mustParse(t *testing.T, y string) *Config {
	t.Helper()
	cfg, err := parse([]byte(y), host("box"))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return cfg
}

func parseErr(t *testing.T, y string, osHost string, want ...string) {
	t.Helper()
	_, err := parse([]byte(y), host(osHost))
	if err == nil {
		t.Fatalf("parse succeeded, want error containing %q", want)
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Fatalf("error %q does not contain %q", err, w)
		}
	}
}

func TestDefaults(t *testing.T) {
	cfg := mustParse(t, minimal)
	if cfg.Primary.URL != "https://cloud.example.com" || cfg.Primary.Token != "tok-primary" {
		t.Errorf("primary = %+v", cfg.Primary)
	}
	if cfg.Fallback.Configured() {
		t.Errorf("fallback configured unexpectedly: %+v", cfg.Fallback)
	}
	if cfg.Hostname != "box" || cfg.HostSlug != "box" {
		t.Errorf("hostname = %q/%q", cfg.Hostname, cfg.HostSlug)
	}
	for name, d := range map[string]time.Duration{
		"heartbeat": cfg.HeartbeatInterval, "collect": cfg.CollectInterval, "probe": cfg.RecoveryProbeInterval,
	} {
		if d != 60*time.Second {
			t.Errorf("%s interval = %s, want 60s", name, d)
		}
	}
	if !cfg.CPU.Enabled || cfg.CPU.SourceID != "box/cpu" || cfg.CPU.Warn != 85 || cfg.CPU.Critical != 95 || !cfg.CPU.PerCore {
		t.Errorf("cpu = %+v", cfg.CPU)
	}
	if !cfg.Memory.Enabled || cfg.Memory.SourceID != "box/memory" || cfg.Memory.Warn != 85 || cfg.Memory.Critical != 95 {
		t.Errorf("memory = %+v", cfg.Memory)
	}
	if !cfg.Disk.Enabled || cfg.Disk.SourceID != "box/disk" || cfg.Disk.Warn != 80 || cfg.Disk.Critical != 95 {
		t.Errorf("disk = %+v", cfg.Disk)
	}
	got := cfg.SourceIDs()
	want := []protocol.SourceID{"box/cpu", "box/memory", "box/disk", "box/clock", "box/update", "box/protocol"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("SourceIDs = %v, want %v", got, want)
	}
}

// The heartbeat reports the recovery probe, rounded up to whole seconds,
// only when there is a fallback to fail over to.
func TestHeartbeat(t *testing.T) {
	const withFallback = minimal + "fallback_url: http://relay.lan:8080\n"
	for _, tc := range []struct {
		name, yaml string
		probe      int
	}{
		{"no fallback", minimal + "recovery_probe_interval: 300s\n", 0},
		{"fallback, default probe", withFallback, 60},
		{"fallback, whole seconds", withFallback + "recovery_probe_interval: 5m\n", 300},
		{"fallback, rounded up", withFallback + "recovery_probe_interval: 1500ms\n", 2},
		{"fallback, maximum", withFallback + "recovery_probe_interval: 24h\n", protocol.MaxIntervalSec},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := mustParse(t, tc.yaml+"heartbeat_interval: 10s\n")
			hb := cfg.Heartbeat("1.2.3")
			if hb.AgentVersion != "1.2.3" || hb.Hostname != "box" || hb.IntervalSec != 10 || hb.OS == "" || hb.Arch == "" {
				t.Errorf("heartbeat = %+v", hb)
			}
			if hb.RecoveryProbeSec != tc.probe {
				t.Errorf("RecoveryProbeSec = %d, want %d", hb.RecoveryProbeSec, tc.probe)
			}
			if err := hb.Validate(); err != nil {
				t.Errorf("heartbeat does not validate: %v", err)
			}
		})
	}
}

func TestEmptyFileNeedsPrimary(t *testing.T) {
	parseErr(t, "", "box", "primary_url", "required")
}

func TestExampleFileParses(t *testing.T) {
	cfg, err := Load(filepath.Join("..", "..", "..", "cmd", "agent", "agent.example.yaml"))
	if err != nil {
		t.Fatalf("Load example: %v", err)
	}
	if !cfg.Fallback.Configured() || cfg.Fallback.Token != "replace-with-relay-agent-token" {
		t.Errorf("fallback = %+v", cfg.Fallback)
	}
	if len(cfg.Disk.Mounts) != 2 || cfg.Disk.Mounts[0].Slug != "root" || cfg.Disk.Mounts[1].Warn != 70 ||
		cfg.Disk.Mounts[0].Warn != 80 {
		t.Errorf("mounts = %+v", cfg.Disk.Mounts)
	}
	if len(cfg.Folders) != 1 || cfg.Folders[0].Timeout != 30*time.Second || cfg.Folders[0].Slug != "backups" {
		t.Errorf("folders = %+v", cfg.Folders)
	}
	if len(cfg.LocalJSON) != 1 || len(cfg.LocalJSON[0].Metrics) != 2 || cfg.LocalJSON[0].Timeout != 5*time.Second {
		t.Errorf("local_json = %+v", cfg.LocalJSON)
	}
	if !strings.HasSuffix(string(cfg.LocalJSON[0].SourceID), "/json/minecraft") {
		t.Errorf("json source = %q", cfg.LocalJSON[0].SourceID)
	}
	if !cfg.CPU.PerCore {
		t.Errorf("example cpu.per_core = false, want true")
	}
	// The example's update block spells out the defaults.
	if def := mustParse(t, minimal).Update; cfg.Update != def {
		t.Errorf("example update = %+v, want the defaults %+v", cfg.Update, def)
	}
}

func TestFallbackTokenDefaultsToPrimary(t *testing.T) {
	cfg := mustParse(t, minimal+"fallback_url: http://relay.lan:8080\n")
	if cfg.Fallback.URL != "http://relay.lan:8080" || cfg.Fallback.Token != "tok-primary" {
		t.Errorf("fallback = %+v", cfg.Fallback)
	}
	cfg = mustParse(t, minimal+"fallback_url: http://relay.lan:8080\nfallback_token: tok-relay\n")
	if cfg.Fallback.Token != "tok-relay" {
		t.Errorf("fallback token = %q", cfg.Fallback.Token)
	}
}

func TestOverridesAndCollectorBlocks(t *testing.T) {
	cfg := mustParse(t, minimal+`
hostname: "Game Server #1"
heartbeat_interval: 30s
collect_interval: 2m
cpu: {enabled: false}
memory: {source_id: mem-src, warn_percent: 50, critical_percent: 60}
disk:
  mounts:
    - path: 'C:\'
      critical_percent: 99
folders:
  - {name: logs, path: /var/log, warn_bytes: 10, critical_bytes: 20, max_depth: 3}
`)
	if cfg.Hostname != "Game Server #1" || cfg.HostSlug != "Game-Server--1" {
		t.Errorf("hostname = %q slug %q", cfg.Hostname, cfg.HostSlug)
	}
	if cfg.HeartbeatInterval != 30*time.Second || cfg.CollectInterval != 2*time.Minute {
		t.Errorf("intervals = %s %s", cfg.HeartbeatInterval, cfg.CollectInterval)
	}
	if cfg.CPU.Enabled {
		t.Error("cpu should be disabled")
	}
	if cfg.Memory.SourceID != "mem-src" || cfg.Memory.Warn != 50 {
		t.Errorf("memory = %+v", cfg.Memory)
	}
	if m := cfg.Disk.Mounts[0]; m.Slug != "c" || m.Warn != 80 || m.Critical != 99 {
		t.Errorf("mount = %+v", m)
	}
	if f := cfg.Folders[0]; f.SourceID != "Game-Server--1/folder/logs" || f.MaxDepth != 3 {
		t.Errorf("folder = %+v", f)
	}
	want := "[mem-src Game-Server--1/disk Game-Server--1/clock Game-Server--1/folder/logs Game-Server--1/update Game-Server--1/protocol]"
	if got := fmt.Sprint(cfg.SourceIDs()); got != want {
		t.Errorf("SourceIDs = %s, want %s", got, want)
	}
}

// The clock collector is always on; its source ID is derived like the
// others and can be overridden.
func TestClockSourceID(t *testing.T) {
	if cfg := mustParse(t, minimal); cfg.Clock.SourceID != "box/clock" {
		t.Errorf("default clock source = %q", cfg.Clock.SourceID)
	}
	if cfg := mustParse(t, minimal+"clock: {source_id: box/time}\n"); cfg.Clock.SourceID != "box/time" {
		t.Errorf("clock source = %q", cfg.Clock.SourceID)
	}
	parseErr(t, minimal+"clock: {source_id: box/cpu}\n", "box", `"box/cpu" is used by more than one collector`)
	parseErr(t, minimal+"clock: {source_id: 'a//b'}\n", "box", "clock.source_id")
}

func TestSanitizeHost(t *testing.T) {
	cases := map[string]string{
		"home-server":            "home-server",
		"Game Server #1":         "Game-Server--1",
		"host.lan":               "host.lan",
		"münchen":                "m--nchen",
		"a/b":                    "a-b",
		"/lead/":                 "-lead-",
		".":                      "-",
		"..":                     "--",
		strings.Repeat("a", 200): strings.Repeat("a", MaxHostSlugLen),
	}
	for in, want := range cases {
		if got := SanitizeHost(in); got != want {
			t.Errorf("SanitizeHost(%q) = %q, want %q", in, got, want)
		}
		if err := protocol.SourceID(SanitizeHost(in)).Validate(); err != nil {
			t.Errorf("SanitizeHost(%q) is not a valid source ID: %v", in, err)
		}
	}
}

func TestSlug(t *testing.T) {
	cases := map[string]string{"/": "root", `C:\`: "c", "/var/lib/": "var_lib", "/mnt/2tb": "mnt_2tb", "9x": "n9x"}
	for in, want := range cases {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRejects(t *testing.T) {
	cases := []struct {
		name   string
		yaml   string
		osHost string
		want   []string
	}{
		{"unknown field", minimal + "primary_tokn: x\n", "box", []string{"primary_tokn", "not found"}},
		{"unknown nested field", minimal + "cpu: {warn: 1}\n", "box", []string{"warn"}},
		{"per_core under memory", minimal + "memory: {per_core: true}\n", "box", []string{"per_core", "not found"}},
		{"per_core under disk", minimal + "disk: {per_core: false}\n", "box", []string{"per_core", "not found"}},
		{"per_core non-bool", minimal + "cpu: {per_core: 3}\n", "box", []string{"cannot unmarshal"}},
		{"missing token", "primary_url: https://a.example\n", "box", []string{"primary_token", "required"}},
		{"bad url scheme", "primary_url: ftp://a.example\nprimary_token: t\n", "box", []string{"primary_url", "http or https"}},
		{"relative url", "primary_url: /api\nprimary_token: t\n", "box", []string{"primary_url"}},
		{"url with query", "primary_url: https://a.example/?x=1\nprimary_token: t\n", "box", []string{"primary_url", "query"}},
		{"bad fallback url", minimal + "fallback_url: relay.lan\n", "box", []string{"fallback_url"}},
		{"folder name only dots", minimal + "folders: [{name: '..', path: /a}]\n", "box", []string{"folders[0].name", "only of dots"}},
		{"json name only dots", minimal + "local_json: [{name: '.', url: 'http://127.0.0.1:1/', metrics: [{name: a_count, path: p}]}]\n", "box", []string{"local_json[0].name", "only of dots"}},
		{"mount slug collision", minimal + "disk: {mounts: [{path: 'C:\\'}, {path: 'c:\\'}]}\n", "box", []string{"disk.mounts[1].path", "metric slug \"c\""}},
		{"fallback same as primary", minimal + "fallback_url: https://CLOUD.example.com\n", "box", []string{"fallback_url", "differ"}},
		{"second yaml document", minimal + "---\nprimary_token: other\n", "box", []string{"exactly one YAML document"}},
		{"fallback token without url", minimal + "fallback_token: x\n", "box", []string{"fallback_token"}},
		{"interval too small", minimal + "collect_interval: 500ms\n", "box", []string{"collect_interval", "between"}},
		{"interval too large", minimal + "recovery_probe_interval: 25h\n", "box", []string{"recovery_probe_interval"}},
		{"interval not a duration", minimal + "heartbeat_interval: 60\n", "box", []string{"duration"}},
		{"heartbeat fractional", minimal + "heartbeat_interval: 1500ms\n", "box", []string{"heartbeat_interval", "whole"}},
		{"warn above critical", minimal + "cpu: {warn_percent: 96}\n", "box", []string{"cpu", "warn_percent", "critical_percent"}},
		{"percent out of range", minimal + "memory: {critical_percent: 101}\n", "box", []string{"memory.critical_percent"}},
		{"mount warn above critical", minimal + "disk: {mounts: [{path: /, warn_percent: 99}]}\n", "box", []string{"disk.mounts[0]"}},
		{"folder warn above critical", minimal + "folders: [{name: a, path: /a, warn_bytes: 5, critical_bytes: 4}]\n", "box", []string{"folders[0]", "warn_bytes"}},
		{"folder duplicate name", minimal + "folders: [{name: a, path: /a}, {name: a, path: /b}]\n", "box", []string{"duplicate name"}},
		{"folder missing path", minimal + "folders: [{name: a}]\n", "box", []string{"folders[0].path"}},
		{"duplicate source ids", minimal + "cpu: {source_id: same}\nmemory: {source_id: same}\n", "box", []string{`"same"`, "more than one"}},
		{"invalid explicit source id", minimal + "cpu: {source_id: 'a:b'}\n", "box", []string{"cpu.source_id"}},
		{"dot-dot segment in override", minimal + "memory: {source_id: 'x/../prod'}\n", "box", []string{"memory.source_id", `"x/../prod"`}},
		{"dot segment in folder override", minimal + "folders: [{name: a, path: /a, source_id: 'x/./a'}]\n", "box", []string{"folders[0].source_id"}},
		{"trailing slash in json override", minimal + "local_json: [{name: g, url: 'http://127.0.0.1:1/', source_id: 'game/', metrics: [{name: a_count, path: p}]}]\n", "box", []string{"local_json[0].source_id"}},
		{"leading slash in disk override", minimal + "disk: {source_id: '/disk'}\n", "box", []string{"disk.source_id"}},
		{"bad metric name", minimal + "local_json: [{name: g, url: 'http://127.0.0.1:1/', metrics: [{name: Players, path: p}]}]\n", "box", []string{"metrics[0].name", "Players"}},
		{"metric without unit", minimal + "local_json: [{name: g, url: 'http://127.0.0.1:1/', metrics: [{name: players, path: p}]}]\n", "box", []string{"unit suffix"}},
		{"duplicate metric", minimal + "local_json: [{name: g, url: 'http://127.0.0.1:1/', metrics: [{name: a_count, path: p}, {name: a_count, path: q}]}]\n", "box", []string{"duplicate metric"}},
		{"metric warn above critical", minimal + "local_json: [{name: g, url: 'http://127.0.0.1:1/', metrics: [{name: a_count, path: p, warn: 2, critical: 1}]}]\n", "box", []string{"warn (2)"}},
		{"json bad scheme", minimal + "local_json: [{name: g, url: 'file:///etc/passwd', metrics: [{name: a_count, path: p}]}]\n", "box", []string{"local_json[0].url", "http or https"}},
		{"json timeout above max", minimal + "local_json: [{name: g, url: 'http://127.0.0.1:1/', timeout: 31s, metrics: [{name: a_count, path: p}]}]\n", "box", []string{"timeout"}},
		{"json empty path segment", minimal + "local_json: [{name: g, url: 'http://127.0.0.1:1/', metrics: [{name: a_count, path: 'a..b'}]}]\n", "box", []string{"path"}},
		{"blank hostname", minimal + "hostname: '   '\n", "box", []string{"hostname", "blank"}},
		{"blank os hostname", minimal, "", []string{"hostname (from the OS)"}},
		{"reserved prefix via hostname", minimal, "zeroaggro", []string{`"zeroaggro/cpu"`, "reserved", "set hostname or"}},
		{"reserved prefix via configured hostname", minimal + "hostname: zeroaggro\n", "box", []string{"reserved"}},
		{"reserved prefix via explicit source", minimal + "disk: {source_id: zeroaggro/dms}\n", "box", []string{`"zeroaggro/dms"`, "reserved"}},
		{"reserved prefix mixed-case OS hostname", minimal, "ZeroAggro", []string{`"ZeroAggro/cpu"`, "reserved", "set hostname or"}},
		{"reserved prefix mixed-case folder override", minimal + "folders: [{name: a, path: /a, source_id: ZEROAGGRO/a}]\n", "box", []string{`"ZEROAGGRO/a"`, "reserved"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { parseErr(t, tc.yaml, tc.osHost, tc.want...) })
	}
}

func TestCPUPerCore(t *testing.T) {
	for _, tc := range []struct {
		name string
		yaml string
		want bool
	}{
		{"default", minimal, true},
		{"cpu block without per_core", minimal + "cpu: {warn_percent: 80}\n", true},
		{"explicit true", minimal + "cpu: {per_core: true}\n", true},
		{"explicit false", minimal + "cpu: {per_core: false}\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := mustParse(t, tc.yaml)
			if cfg.CPU.PerCore != tc.want {
				t.Errorf("CPU.PerCore = %v, want %v", cfg.CPU.PerCore, tc.want)
			}
		})
	}
}

func TestOSHostnameError(t *testing.T) {
	_, err := parse([]byte(minimal), func() (string, error) { return "", errors.New("boom") })
	if err == nil || !strings.Contains(err.Error(), "set hostname") {
		t.Fatalf("err = %v", err)
	}
}

func TestDisabledCollectorSkipsReservedCheck(t *testing.T) {
	// A disabled collector emits nothing, so its default ID is not checked.
	cfg := mustParse(t, minimal+"hostname: ok\ncpu: {enabled: false, source_id: zeroaggro/x}\n")
	if cfg.CPU.Enabled {
		t.Fatal("cpu enabled")
	}
}

func TestSourceCap(t *testing.T) {
	folders := func(n int) string {
		var b strings.Builder
		b.WriteString("folders:\n")
		for i := range n {
			fmt.Fprintf(&b, "  - {name: f%d, path: /f%d}\n", i, i)
		}
		return b.String()
	}
	// cpu + memory + disk + clock + update + protocol = 6 sources, so 250
	// folders hit the cap exactly.
	cfg := mustParse(t, minimal+folders(protocol.MaxAutoSourcesPerAgent-6))
	if n := len(cfg.SourceIDs()); n != protocol.MaxAutoSourcesPerAgent {
		t.Fatalf("sources = %d", n)
	}
	parseErr(t, minimal+folders(protocol.MaxAutoSourcesPerAgent-5), "box", "257 source IDs", "at most 256")
	// The agent's own sources are taken: no collector may reuse them.
	for _, id := range []string{"box/update", "box/protocol"} {
		parseErr(t, minimal+"folders: [{name: f, path: /f, source_id: "+id+"}]\n", "box", id, "more than one collector")
	}
}

func TestEndpointCleartext(t *testing.T) {
	for url, want := range map[string]bool{
		"":                          false,
		"https://cloud.example.com": false,
		"http://127.0.0.1:8080":     false,
		"http://127.9.9.9":          false,
		"http://[::1]:8080":         false,
		"http://LOCALHOST:8080":     false,
		"http://relay.lan:8080":     true,
		"http://192.168.1.10:8080":  true,
		"HTTP://10.0.0.1":           true,
	} {
		if got := (Endpoint{URL: url}).Cleartext(); got != want {
			t.Errorf("Cleartext(%q) = %v, want %v", url, got, want)
		}
	}
}

func TestLongHostnameStillYieldsValidDefaultIDs(t *testing.T) {
	name := strings.Repeat("n", MaxNameLen)
	cfg := mustParse(t, minimal+"hostname: "+strings.Repeat("h", protocol.MaxHeartbeatFieldLen)+"\n"+
		"folders: [{name: "+name+", path: /a}]\n"+
		"local_json: [{name: "+name+", url: 'http://127.0.0.1:1/', metrics: [{name: a_count, path: p}]}]\n")
	for _, id := range cfg.SourceIDs() {
		if err := id.Validate(); err != nil {
			t.Errorf("default source ID %q: %v", id, err)
		}
	}
	if want := protocol.SourceID(strings.Repeat("h", MaxHostSlugLen) + "/folder/" + name); cfg.Folders[0].SourceID != want || len(want) != protocol.MaxIDLen {
		t.Errorf("folder source ID = %q (len %d)", cfg.Folders[0].SourceID, len(cfg.Folders[0].SourceID))
	}
}

func TestSameEndpoint(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"https://h", "https://H", true},
		{"https://h", "https://h:443", true},
		{"http://h", "http://h:80", true},
		{"https://h/a", "https://h/A", false},
		{"https://h", "http://h", false},
		{"http://h:8080", "http://h:8081", false},
	} {
		if got := sameEndpoint(tc.a, tc.b); got != tc.want {
			t.Errorf("sameEndpoint(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestTrailingDocumentMarkerAccepted(t *testing.T) {
	mustParse(t, minimal+"---\n")
	mustParse(t, "---\n"+minimal)
}

// jsonTarget is a minimal config with one local_json target at rawURL.
func jsonTarget(rawURL, extra string) string {
	return minimal + "local_json: [{name: g, url: '" + rawURL + "'" + extra + ", metrics: [{name: a_count, path: p}]}]\n"
}

func TestLocalJSONAllowlist(t *testing.T) {
	for _, u := range []string{
		"http://127.0.0.1:8123/stats",
		"http://127.2.3.4/",
		"http://[::1]:9000/x",
		"http://localhost:8123/stats",
		"https://LOCALHOST/stats",
		"http://[::ffff:127.0.0.1]:80/",
		"http://127.0.0.1/stats?format=json",
	} {
		t.Run("accept "+u, func(t *testing.T) {
			cfg := mustParse(t, jsonTarget(u, ""))
			if cfg.LocalJSON[0].URL != u || cfg.LocalJSON[0].AllowNonLoopback {
				t.Errorf("local_json = %+v", cfg.LocalJSON[0])
			}
		})
	}
	for _, u := range []string{
		"http://10.0.0.1/",
		"http://192.168.1.1:8080/",
		"http://0.0.0.0:8123/",
		"http://[::]:8123/",
		"http://example.com/",
		"http://localhost.example.com/",
		"http://localhost./", // trailing dot: an absolute DNS name, not the hosts entry
		"http://169.254.169.254/latest/meta-data/",
		"http://[fe80::1%25eth0]/",
		"http://2130706433/", // 127.0.0.1 as a decimal integer is not a literal IP here
	} {
		t.Run("reject "+u, func(t *testing.T) {
			parseErr(t, jsonTarget(u, ""), "box", "local_json[0].url", "not loopback", "allow_non_loopback")
		})
	}
	for _, tc := range []struct{ url, want string }{
		{"file:///etc/passwd", "http or https"},
		{"ftp://127.0.0.1/", "http or https"},
		{"http://user:pw@127.0.0.1/", "credentials"},
		{"http://user@localhost/", "credentials"},
		{"http://:8080/", "host"},
	} {
		t.Run("reject "+tc.url, func(t *testing.T) {
			parseErr(t, jsonTarget(tc.url, ""), "box", "local_json[0].url", tc.want)
		})
	}
	for _, u := range []string{"http://10.0.0.1:8123/", "https://example.com/stats"} {
		t.Run("opt-in "+u, func(t *testing.T) {
			cfg := mustParse(t, jsonTarget(u, ", allow_non_loopback: true"))
			if !cfg.LocalJSON[0].AllowNonLoopback {
				t.Error("AllowNonLoopback not set")
			}
		})
	}
	// The opt-in does not lift the credential ban.
	parseErr(t, jsonTarget("http://user:pw@10.0.0.1/", ", allow_non_loopback: true"), "box", "credentials")
}

func TestInvalidURLErrorsDoNotEchoCredentials(t *testing.T) {
	const pw = "hunter2"
	for name, y := range map[string]string{
		"local_json":  jsonTarget("http://user:"+pw+"@127.0.0.1:bad/", ""),
		"primary_url": "primary_url: 'http://user:" + pw + "@cloud.example.com:bad/'\nprimary_token: tok\n",
	} {
		_, err := parse([]byte(y), host("box"))
		if err == nil || !strings.Contains(err.Error(), "not a valid URL") || !strings.Contains(err.Error(), "invalid port") {
			t.Errorf("%s: err = %v, want an invalid-port error", name, err)
			continue
		}
		if strings.Contains(err.Error(), pw) {
			t.Errorf("%s: error leaks the password: %v", name, err)
		}
	}
}

func TestLocalJSONMetricCap(t *testing.T) {
	var b strings.Builder
	b.WriteString(minimal + "local_json: [{name: g, url: 'http://127.0.0.1/', metrics: [")
	for i := 0; i <= protocol.MaxObservationsPerSnapshot; i++ {
		fmt.Fprintf(&b, "{name: m%d_count, path: p},", i)
	}
	b.WriteString("]}]\n")
	parseErr(t, b.String(), "box", "local_json[0].metrics", "at most 500")
}

func TestRedactURL(t *testing.T) {
	for in, want := range map[string]string{
		"http://u:pw@127.0.0.1:8123/stats?key=s#f": "http://127.0.0.1:8123/stats",
		"https://localhost/a%2Fb":                  "https://localhost/a%2Fb",
		"http://[::1]:9000":                        "http://[::1]:9000",
		"http://127.0.0.1:bad/":                    "<invalid URL>",
	} {
		if got := RedactURL(in); got != want {
			t.Errorf("RedactURL(%q) = %q, want %q", in, got, want)
		}
	}
}
