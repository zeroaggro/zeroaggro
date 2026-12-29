package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The database commands read only db_path: secrets the one-off container
// lacks do not matter, a relative or unclean path does.
func TestLoadDBPath(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "relay.db")
	write := func(body string) string {
		p := filepath.Join(dir, "relay.json")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	q := strings.ReplaceAll(db, `\`, `\\`)
	if got, err := LoadDBPath(write(`{"db_path":"` + q + `","sinks":[{"token":{"env":"UNSET_TOKEN_X"}}]}`)); err != nil || got != db {
		t.Fatalf("LoadDBPath = %q, %v", got, err)
	}
	for name, body := range map[string]string{
		"missing":  `{}`,
		"relative": `{"db_path":"relay.db"}`,
		"unclean":  `{"db_path":"` + q + `/../relay.db"}`,
		"not json": `db_path: x`,
		"too big":  `{"db_path":"` + q + `","x":"` + strings.Repeat("x", maxConfigBytes) + `"}`,
	} {
		if got, err := LoadDBPath(write(body)); err == nil {
			t.Errorf("%s: LoadDBPath = %q, want an error", name, got)
		}
	}
	if _, err := LoadDBPath(filepath.Join(dir, "nope.json")); err == nil {
		t.Error("a missing config passed")
	}
}
