package config

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

func TestUpdateDefaults(t *testing.T) {
	for _, y := range []string{minimal, minimal + "update:\n", minimal + "update: {}\n"} {
		u := mustParse(t, y).Update
		if u.Mode != protocol.UpdateModeAuto || u.Channel != update.ChannelStable || !u.Window.IsZero() ||
			u.CheckInterval != 6*time.Hour || u.RollbackTimeout != 5*time.Minute ||
			u.FeedURL != update.DefaultFeedBaseURL || u.StateDir != "" {
			t.Errorf("%q: update = %+v", y, u)
		}
	}
}

func absDir() string {
	if runtime.GOOS == "windows" {
		return `C:\ProgramData\zeroaggro\update`
	}
	return "/var/lib/zeroaggro/update"
}

func TestUpdateOverrides(t *testing.T) {
	cfg := mustParse(t, minimal+`update:
  mode: notify
  channel: edge
  window: "Mon-Fri 02:00-04:00 UTC"
  check_interval: 5m
  rollback_timeout: 30m
  feed_url: https://mirror.example.com/feed/v1/
  state_dir: '`+absDir()+string(filepath.Separator)+`'
`)
	u := cfg.Update
	if u.Mode != protocol.UpdateModeNotify || u.Channel != update.ChannelEdge || u.Window.String() != "Mon-Fri 02:00-04:00 UTC" ||
		u.CheckInterval != 5*time.Minute || u.RollbackTimeout != 30*time.Minute ||
		u.FeedURL != "https://mirror.example.com/feed/v1/" || u.StateDir != absDir() {
		t.Errorf("update = %+v", u)
	}
	if !u.Window.Contains(time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)) {
		t.Error("window does not contain Monday 03:00 UTC")
	}
	// YAML 1.1 would read a bare off as false; it must stay the mode.
	if got := mustParse(t, minimal+"update:\n  mode: off\n").Update.Mode; got != protocol.UpdateModeOff {
		t.Errorf("mode: off = %q", got)
	}
	if got := mustParse(t, minimal+"update:\n  check_interval: 168h\n  rollback_timeout: 1m\n").Update; got.CheckInterval != 168*time.Hour || got.RollbackTimeout != time.Minute {
		t.Errorf("upper/lower bounds = %+v", got)
	}
	// The protocol's channel enum and the feed's channels must stay the same strings.
	if string(update.ChannelStable) != string(protocol.UpdateChannelStable) || string(update.ChannelEdge) != string(protocol.UpdateChannelEdge) {
		t.Error("protocol.UpdateChannel and update.Channel disagree")
	}
}

func TestUpdateRejects(t *testing.T) {
	for _, tc := range []struct {
		name, yaml string
		want       []string
	}{
		{"unknown key", "update:\n  modus: auto\n", []string{"modus"}},
		{"mode", "update:\n  mode: manual\n", []string{"update.mode", `"manual"`}},
		{"mode bool", "update:\n  mode: false\n", []string{"update.mode"}},
		{"mode case", "update:\n  mode: Auto\n", []string{"update.mode"}},
		{"channel", "update:\n  channel: beta\n", []string{"update.channel", `"beta"`}},
		{"window format", "update:\n  window: nightly\n", []string{"update.window", "HH:MM"}},
		{"window zone", "update:\n  window: 02:00-04:00 Mars/Olympus\n", []string{"update.window", "unknown time zone"}},
		{"window empty span", "update:\n  window: 02:00-02:00\n", []string{"update.window", "must differ"}},
		{"window day", "update:\n  window: Mo-Fr 02:00-04:00\n", []string{"update.window", "unknown weekday"}},
		{"check_interval low", "update:\n  check_interval: 4m59s\n", []string{"update.check_interval", "between 5m0s and 168h0m0s"}},
		{"check_interval high", "update:\n  check_interval: 169h\n", []string{"update.check_interval"}},
		{"check_interval number", "update:\n  check_interval: 60\n", []string{"duration"}},
		{"rollback_timeout low", "update:\n  rollback_timeout: 59s\n", []string{"update.rollback_timeout", "between 1m0s and 30m0s"}},
		{"rollback_timeout high", "update:\n  rollback_timeout: 31m\n", []string{"update.rollback_timeout"}},
		{"feed_url http", "update:\n  feed_url: http://mirror.example.com/v1\n", []string{"update.feed_url", "https"}},
		{"feed_url relative", "update:\n  feed_url: mirror.example.com/v1\n", []string{"update.feed_url", "https"}},
		{"feed_url no host", "update:\n  feed_url: https:///v1\n", []string{"update.feed_url", "host"}},
		{"feed_url query", "update:\n  feed_url: https://mirror.example.com/v1?x=1\n", []string{"update.feed_url", "query"}},
		{"feed_url fragment", "update:\n  feed_url: https://mirror.example.com/v1#x\n", []string{"update.feed_url", "fragment"}},
		{"feed_url userinfo", "update:\n  feed_url: https://u:secret@mirror.example.com/v1\n", []string{"update.feed_url", "user info"}},
		{"state_dir relative", "update:\n  state_dir: state/update\n", []string{"update.state_dir", "absolute"}},
		{"state_dir control", "update:\n  state_dir: \"" + strings.ReplaceAll(absDir(), `\`, `\\`) + "\\u0007\"\n", []string{"update.state_dir", "control"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parseErr(t, minimal+tc.yaml, "box", tc.want...)
			_, err := parse([]byte(minimal+tc.yaml), host("box"))
			if strings.Contains(err.Error(), "secret") {
				t.Errorf("error echoes credentials: %v", err)
			}
		})
	}
}
