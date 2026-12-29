package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

func TestUpdateDefaults(t *testing.T) {
	dir := t.TempDir()
	m := base()
	m["db_path"] = filepath.Join(dir, "relay.db")
	for _, block := range []any{nil, map[string]any{}} {
		if block != nil {
			m["update"] = block
		}
		u := mustParse(t, m).Update
		if u.Mode != protocol.UpdateModeAuto || u.Channel != update.ChannelStable || !u.Window.IsZero() ||
			u.CheckInterval != 6*time.Hour || u.RollbackTimeout != 5*time.Minute ||
			u.FeedURL != update.DefaultFeedBaseURL || u.StateDir != filepath.Join(dir, "update") {
			t.Errorf("update = %+v", u)
		}
	}
	m["db_path"] = "relay.db" // relative to the working directory
	if u := mustParse(t, m).Update; !filepath.IsAbs(u.StateDir) || filepath.Base(u.StateDir) != "update" {
		t.Errorf("state dir of a relative db_path = %q", u.StateDir)
	}
}

func TestUpdateOverrides(t *testing.T) {
	dir := t.TempDir()
	m := base()
	m["update"] = map[string]any{
		"mode": "notify", "channel": "edge", "window": "Mon-Fri 02:00-04:00 UTC",
		"check_interval_sec": 300, "rollback_timeout_sec": 1800,
		"feed_url": "https://mirror.example.com/feed", "state_dir": dir,
	}
	u := mustParse(t, m).Update
	if u.Mode != protocol.UpdateModeNotify || u.Channel != update.ChannelEdge || u.Window.String() != "Mon-Fri 02:00-04:00 UTC" ||
		u.CheckInterval != 5*time.Minute || u.RollbackTimeout != 30*time.Minute ||
		u.FeedURL != "https://mirror.example.com/feed" || u.StateDir != dir {
		t.Errorf("update = %+v", u)
	}
}

// update_feed is the relay's feed setting: its mirror also serves the
// self-update, and turning it off turns that off unless update says
// otherwise.
func TestUpdateFollowsUpdateFeed(t *testing.T) {
	m := base()
	m["update_feed"] = map[string]any{"url": "https://mirror.example.com/feed", "disabled": true}
	if u := mustParse(t, m).Update; u.Mode != protocol.UpdateModeOff || u.FeedURL != "https://mirror.example.com/feed" {
		t.Errorf("update = %+v", u)
	}
	m["update"] = map[string]any{"mode": "auto", "feed_url": "https://other.example.com/feed"}
	if u := mustParse(t, m).Update; u.Mode != protocol.UpdateModeAuto || u.FeedURL != "https://other.example.com/feed" {
		t.Errorf("explicit update = %+v", u)
	}
}

func TestUpdateRejects(t *testing.T) {
	for field, v := range map[string]any{
		"mode": "manual", "channel": "beta", "window": "nightly",
		"check_interval_sec": 299, "rollback_timeout_sec": 59,
		"feed_url": "http://mirror.example.com", "state_dir": "relative/dir",
	} {
		m := base()
		m["update"] = map[string]any{field: v}
		wantErr(t, m, "update."+field+":")
	}
	for _, v := range []any{0, -1, 604801, 1 << 62} {
		m := base()
		m["update"] = map[string]any{"check_interval_sec": v}
		wantErr(t, m, "update.check_interval_sec:")
	}
	m := base()
	m["update"] = map[string]any{"check_interval": "6h"}
	wantErr(t, m, "check_interval")
	m = base()
	m["collectors"] = []any{map[string]any{"id": UpdateCollectorID, "imap": map[string]any{
		"host": "imap.example.org", "tls": "implicit", "username": "u", "password_env": "PATH",
		"rules": []any{map[string]any{"name": "r", "subject_regex": "x", "severity": "warn", "title": "t", "stable_key": "k"}},
	}}}
	wantErr(t, m, "reserved")
}

// The guard runs the previous relay: a config written for the new one must
// not hide the state directory from it.
func TestLoadUpdateStateDir(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "relay.json")
	db := filepath.Join(dir, "data", "relay.db")
	for name, tc := range map[string]struct {
		cfg  map[string]any
		want string
	}{
		"default":  {map[string]any{"db_path": db}, filepath.Join(dir, "data", "update")},
		"explicit": {map[string]any{"db_path": db, "update": map[string]any{"state_dir": filepath.Join(dir, "s")}}, filepath.Join(dir, "s")},
		"a newer config": {map[string]any{"db_path": db, "brand_new": true, "sinks": "changed",
			"update": map[string]any{"mode": "brand-new", "extra": 1}}, filepath.Join(dir, "data", "update")},
		"no db_path": {map[string]any{}, ""},
		"relative":   {map[string]any{"db_path": db, "update": map[string]any{"state_dir": "s"}}, ""},
	} {
		raw, _ := json.Marshal(tc.cfg)
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := LoadUpdateStateDir(path); got != tc.want || (err == nil) != (tc.want != "") {
			t.Errorf("%s: %q, %v; want %q", name, got, err, tc.want)
		}
	}
	if err := os.WriteFile(path, []byte(`{"db_path": 5, "admin_token": "`+strings.Repeat("s", 20)+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadUpdateStateDir(path); err == nil {
		t.Error("a db_path of the wrong type passed")
	}
}
