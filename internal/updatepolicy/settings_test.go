package updatepolicy

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

func TestValuesResolve(t *testing.T) {
	d := func(d time.Duration) *time.Duration { return &d }
	s, err := Values{}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if s.Mode != protocol.UpdateModeAuto || s.Channel != update.ChannelStable || !s.Window.IsZero() ||
		s.CheckInterval != 6*time.Hour || s.RollbackTimeout != 5*time.Minute ||
		s.FeedURL != update.DefaultFeedBaseURL || s.StateDir != "" {
		t.Errorf("defaults = %+v", s)
	}
	dir := t.TempDir()
	s, err = Values{
		Mode: "notify", Channel: "edge", Window: "02:00-04:00 UTC", CheckInterval: d(MinCheckInterval),
		RollbackTimeout: d(MaxRollbackTimeout), FeedURL: "https://mirror.example.com/feed", StateDir: dir + string(filepath.Separator),
	}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if s.Mode != protocol.UpdateModeNotify || s.Channel != update.ChannelEdge || s.Window.String() != "02:00-04:00 UTC" ||
		s.CheckInterval != MinCheckInterval || s.RollbackTimeout != MaxRollbackTimeout ||
		s.FeedURL != "https://mirror.example.com/feed" || s.StateDir != dir {
		t.Errorf("overrides = %+v", s)
	}
	for field, v := range map[string]Values{
		"mode":             {Mode: "on"},
		"channel":          {Channel: "beta"},
		"window":           {Window: "nightly"},
		"check_interval":   {CheckInterval: d(MinCheckInterval - 1)},
		"rollback_timeout": {RollbackTimeout: d(0)},
		"feed_url":         {FeedURL: "http://mirror.example.com"},
		"state_dir":        {StateDir: "relative"},
	} {
		if _, err := v.Resolve(); err == nil || err.Field != field || err.Reason == "" {
			t.Errorf("%s: err = %v", field, err)
		}
	}
}
