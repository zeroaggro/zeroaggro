package hostupdate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// stubHostname replaces the OS hostname for one test.
func stubHostname(t *testing.T, name string, err error) {
	t.Helper()
	old := osHostname
	osHostname = func() (string, error) { return name, err }
	t.Cleanup(func() { osHostname = old })
}

// withoutReport returns fullConfig with its report section replaced.
func withoutReport(t *testing.T, section string) string {
	t.Helper()
	i := strings.Index(fullConfig, "report:\n")
	if i < 0 {
		t.Fatal("fixture lacks a report section")
	}
	return fullConfig[:i] + section
}

func TestParseConfigReportRequired(t *testing.T) {
	_, err := ParseConfig([]byte(withoutReport(t, "")))
	if err == nil || !strings.Contains(err.Error(), "report: is required") {
		t.Fatalf("err = %v", err)
	}
	cfg, err := ParseConfig([]byte(withoutReport(t, "report: {disabled: true}\n")))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Report.Disabled || cfg.Report.Primary != (Endpoint{}) {
		t.Fatalf("report %+v", cfg.Report)
	}
}

func TestParseConfigReportHostname(t *testing.T) {
	stubHostname(t, "", errors.New("no uts"))
	cfg := strings.Replace(fullConfig, "  hostname: vps2.example.net\n", "", 1)
	if _, err := ParseConfig([]byte(cfg)); err == nil || !strings.Contains(err.Error(), "OS hostname is unavailable") {
		t.Fatalf("err = %v", err)
	}
	stubHostname(t, "VPS_1 (prod)", nil)
	got, err := ParseConfig([]byte(cfg))
	if err != nil {
		t.Fatal(err)
	}
	if got.Report.Hostname != "VPS_1 (prod)" || !strings.HasSuffix(string(got.Report.SourceID), "/updater-cloud") {
		t.Fatalf("report %+v", got.Report)
	}
	if err := got.Report.SourceID.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestTokenNeverPrints(t *testing.T) {
	cfg, err := ParseConfig([]byte(fullConfig))
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	log.Info("config", "cfg", cfg, "token", cfg.Report.Primary.Token, "report", cfg.Report)
	log.Info("text", "s", fmt.Sprint(cfg.Report.Primary.Token))
	js, err := json.Marshal(cfg.Report)
	if err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{
		fmt.Sprintf("%v %+v %#v %s", cfg, cfg, cfg, cfg.Report.Fallback.Token),
		logs.String(), string(js),
	} {
		if strings.Contains(out, "za_primary_secret") || strings.Contains(out, "za_fallback_secret") {
			t.Fatalf("a token leaked: %s", out)
		}
		if !strings.Contains(out, redacted) {
			t.Fatalf("no redaction marker in %s", out)
		}
	}
}

func TestLoadConfigRefusesReadableFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no mode bits on Windows")
	}
	p := filepath.Join(t.TempDir(), "updater.yaml")
	if err := os.WriteFile(p, []byte(fullConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	// Read access is refused for the tokens; write access is refused
	// earlier, by the trust check every root-read file gets.
	for _, c := range []struct {
		mode os.FileMode
		want string
	}{
		{0o640, "chmod 0600"},
		{0o604, "chmod 0600"},
		{0o620, "lets other users write it"},
	} {
		mode := c.mode
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		_, err := LoadConfig(p)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("mode %04o: err = %v, want it to contain %q", mode, err, c.want)
		}
		if err != nil && strings.Contains(err.Error(), "secret") {
			t.Errorf("mode %04o: the error carries config content: %v", mode, err)
		}
	}
}
