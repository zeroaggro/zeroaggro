package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// dbFixture is a relay config whose db_path is a small live database,
// and nothing else the relay needs: the commands read only db_path.
func dbFixture(t *testing.T) (config, dbPath string) {
	t.Helper()
	dir := t.TempDir()
	dbPath = filepath.Join(dir, "relay.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE t (v INTEGER); INSERT INTO t VALUES (1), (2)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"db_path": dbPath, "sinks": []any{map[string]any{"id": "x", "type": "ntfy", "token": map[string]string{"env": "UNSET_ZEROAGGRO_TOKEN"}}}})
	config = filepath.Join(dir, "relay.json")
	if err := os.WriteFile(config, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return config, dbPath
}

func runCmd(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code, ok := dbCommand(args, &out, &errOut)
	if !ok {
		t.Fatalf("%q is not a database command", args)
	}
	return code, out.String(), errOut.String()
}

func TestDBCommandIsOnlyBackupAndDB(t *testing.T) {
	for _, args := range [][]string{nil, {"-config", "x"}, {"serve"}, {"-print-webhook-secret"}} {
		if _, ok := dbCommand(args, &bytes.Buffer{}, &bytes.Buffer{}); ok {
			t.Errorf("%q taken as a database command", args)
		}
	}
}

// The updater's sequence through the commands: space, exists, snapshot,
// list, swap, exists after the swap, drop.
func TestDBCommands(t *testing.T) {
	cfg, dbPath := dbFixture(t)
	code, out, errOut := runCmd(t, "db", "space", "-config", cfg)
	var sp struct{ Database, Free *int64 }
	if code != 0 || json.Unmarshal([]byte(out), &sp) != nil || sp.Database == nil || *sp.Database <= 0 || sp.Free == nil {
		t.Fatalf("space: %d %q %q", code, out, errOut)
	}
	if code, out, _ := runCmd(t, "db", "exists", "-config", cfg, "live", "pre_v1_2_0"); code != 0 || strings.TrimSpace(out) != `{"live":true,"pre_v1_2_0":false}` {
		t.Fatalf("exists: %d %q", code, out)
	}
	if code, _, errOut := runCmd(t, "db", "snapshot", "-config", cfg, "pre_v1_2_0"); code != 0 {
		t.Fatalf("snapshot: %d %q", code, errOut)
	}
	if code, _, _ := runCmd(t, "db", "snapshot", "-config", cfg, "pre_v1_2_0"); code != 1 {
		t.Fatalf("a second snapshot: exit %d, want 1", code)
	}
	if code, out, _ := runCmd(t, "db", "list", "-config", cfg); code != 0 || strings.TrimSpace(out) != `["pre_v1_2_0"]` {
		t.Fatalf("list: %d %q", code, out)
	}
	if code, _, errOut := runCmd(t, "db", "swap", "-config", cfg, "failed_v1_2_0", "pre_v1_2_0"); code != 0 {
		t.Fatalf("swap: %d %q", code, errOut)
	}
	if code, out, _ := runCmd(t, "db", "exists", "-config", cfg, "-recover", "live", "pre_v1_2_0", "failed_v1_2_0"); code != 0 ||
		strings.TrimSpace(out) != `{"failed_v1_2_0":true,"live":true,"pre_v1_2_0":false}` {
		t.Fatalf("exists after the swap: %d %q", code, out)
	}
	if _, err := os.Stat(dbPath + ".failed_v1_2_0"); err != nil {
		t.Fatal(err)
	}
	// Only snapshots are dropped.
	if code, _, _ := runCmd(t, "db", "drop-snapshot", "-config", cfg, "failed_v1_2_0"); code != 2 {
		t.Fatalf("drop of a failed database: exit %d, want 2", code)
	}
	if code, out, _ := runCmd(t, "db", "recover", "-config", cfg); code != 0 || strings.TrimSpace(out) != `{"recovered":false}` {
		t.Fatalf("recover: %d %q", code, out)
	}
}

func TestDBCommandSwapPending(t *testing.T) {
	cfg, dbPath := dbFixture(t)
	if err := os.WriteFile(dbPath+".swap", []byte(`{"failed":"failed_v1_2_0","snapshot":"pre_v1_2_0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Without -recover every operation refuses with exit 3.
	for _, op := range []string{"space", "list"} {
		if code, _, errOut := runCmd(t, "db", op, "-config", cfg); code != 3 {
			t.Errorf("%s with a pending swap: exit %d %q, want 3", op, code, errOut)
		}
	}
	if code, _, _ := runCmd(t, "db", "exists", "-config", cfg, "live"); code != 3 {
		t.Errorf("exists with a pending swap: exit %d, want 3", code)
	}
}

func TestDBCommandUsage(t *testing.T) {
	cfg, _ := dbFixture(t)
	for _, args := range [][]string{
		{"db"},
		{"db", "nope", "-config", cfg},
		{"db", "snapshot", "-config", cfg},
		{"db", "snapshot", "-config", cfg, "failed_v1"},
		{"db", "snapshot", "-config", cfg, "../x"},
		{"db", "swap", "-config", cfg, "failed_v1"},
		{"db", "exists", "-config", cfg},
		{"db", "space", "-config", cfg, "live"},
		{"db", "space", "-recover", "-config", cfg},
		{"db", "space", "-config", filepath.Join(t.TempDir(), "missing.json")},
		{"backup", "-config", cfg},
		{"backup", "-config", cfg, "-to", "x", "-dir", "y"},
		{"backup", "-config", cfg, "extra"},
	} {
		if code, _, _ := runCmd(t, args...); code != 2 {
			t.Errorf("%q: exit %d, want 2", args, code)
		}
	}
}

func TestBackupCommand(t *testing.T) {
	cfg, dbPath := dbFixture(t)
	to := filepath.Join(filepath.Dir(dbPath), "backup.db")
	code, out, errOut := runCmd(t, "backup", "-config", cfg, "-to", to)
	if code != 0 || !strings.HasPrefix(out, "backup ok: "+to+" (") || !strings.Contains(out, "integrity ok") {
		t.Fatalf("backup: %d %q %q", code, out, errOut)
	}
	if code, _, errOut := runCmd(t, "backup", "-config", cfg, "-to", to); code != 1 || !strings.Contains(errOut, "backup failed") {
		t.Fatalf("a backup over an existing file: %d %q", code, errOut)
	}
	dir := filepath.Join(filepath.Dir(dbPath), "backups")
	if code, out, errOut := runCmd(t, "backup", "-config", cfg, "-dir", dir, "-keep", "3"); code != 0 || !strings.Contains(out, filepath.Join(dir, "relay-")) {
		t.Fatalf("backup -dir: %d %q %q", code, out, errOut)
	}
}

// A relay binary from before the commands would start the relay on "db
// ..."; this one refuses stray arguments instead.
func TestRelayRefusesStrayArguments(t *testing.T) {
	if os.Getenv("ZEROAGGRO_RELAY_STRAY") == "1" {
		os.Args = []string{"zeroaggro-relay", "-config", "nonexistent.json", "dbx", "snapshot"}
		main()
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestRelayRefusesStrayArguments$")
	cmd.Env = append(os.Environ(), "ZEROAGGRO_RELAY_STRAY=1")
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 2 || !strings.Contains(string(out), "unexpected arguments") {
		t.Fatalf("relay with stray arguments: %v %q", err, out)
	}
}
