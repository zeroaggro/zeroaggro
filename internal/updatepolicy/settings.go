package updatepolicy

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// Defaults and bounds of Settings.
const (
	DefaultCheckInterval   = 6 * time.Hour
	MinCheckInterval       = 5 * time.Minute
	MaxCheckInterval       = 168 * time.Hour
	DefaultRollbackTimeout = 5 * time.Minute
	MinRollbackTimeout     = time.Minute
	MaxRollbackTimeout     = 30 * time.Minute
)

// Settings configures self-updates from the signed release feed (ADR 0009):
// the resolved "update" block of the agent's and the relay's config.
type Settings struct {
	// Mode is auto (default), notify or off. Whether auto may install is
	// decided at runtime (service manager, container).
	Mode protocol.UpdateMode
	// Channel is stable (default) or edge.
	Channel update.Channel
	// Window limits automatic installs to a maintenance window; the zero
	// Window (default) is always open. Security releases ignore it.
	Window Window
	// CheckInterval is the feed poll interval, in [5m, 168h] (default 6h).
	CheckInterval time.Duration
	// RollbackTimeout is how long a new version has to prove itself before
	// it is rolled back, in [1m, 30m] (default 5m).
	RollbackTimeout time.Duration
	// FeedURL is the feed base URL (default update.DefaultFeedBaseURL); it
	// passes update.ValidateFeedBaseURL.
	FeedURL string
	// StateDir overrides where the updater keeps its state; "" means the
	// updater's default. When set it is a clean absolute path.
	StateDir string
}

// Values is an "update" block as a config file states it. Zero fields
// (and nil durations) mean the default.
type Values struct {
	Mode, Channel, Window          string
	CheckInterval, RollbackTimeout *time.Duration
	FeedURL, StateDir              string
}

// FieldError says which of an update block's fields is invalid and why.
// Field is the block's key as the agent's YAML names it ("mode",
// "check_interval", ...).
type FieldError struct{ Field, Reason string }

func (e *FieldError) Error() string { return "update." + e.Field + ": " + e.Reason }

// Resolve applies the defaults and checks every field. The error is the
// first invalid field.
func (v Values) Resolve() (Settings, *FieldError) {
	out := Settings{
		Mode:            protocol.UpdateModeAuto,
		Channel:         update.ChannelStable,
		CheckInterval:   DefaultCheckInterval,
		RollbackTimeout: DefaultRollbackTimeout,
		FeedURL:         update.DefaultFeedBaseURL,
	}
	fail := func(field, format string, args ...any) (Settings, *FieldError) {
		return Settings{}, &FieldError{Field: field, Reason: fmt.Sprintf(format, args...)}
	}
	for _, d := range []struct {
		field    string
		in       *time.Duration
		min, max time.Duration
		out      *time.Duration
	}{
		{"check_interval", v.CheckInterval, MinCheckInterval, MaxCheckInterval, &out.CheckInterval},
		{"rollback_timeout", v.RollbackTimeout, MinRollbackTimeout, MaxRollbackTimeout, &out.RollbackTimeout},
	} {
		if d.in == nil {
			continue
		}
		if *d.in < d.min || *d.in > d.max {
			return fail(d.field, "must be between %s and %s, got %s", d.min, d.max, *d.in)
		}
		*d.out = *d.in
	}
	if v.Mode != "" {
		if out.Mode = protocol.UpdateMode(v.Mode); !out.Mode.Valid() {
			return fail("mode", `must be "auto", "notify" or "off", got %q`, v.Mode)
		}
	}
	if v.Channel != "" {
		if out.Channel = update.Channel(v.Channel); !out.Channel.Valid() {
			return fail("channel", `must be "stable" or "edge", got %q`, v.Channel)
		}
	}
	w, err := ParseWindow(v.Window)
	if err != nil {
		return fail("window", "%v", err)
	}
	out.Window = w
	if v.FeedURL != "" {
		if err := update.ValidateFeedBaseURL(v.FeedURL); err != nil {
			return fail("feed_url", "%v", err)
		}
		out.FeedURL = v.FeedURL
	}
	if v.StateDir != "" {
		switch {
		case strings.ContainsFunc(v.StateDir, unicode.IsControl):
			return fail("state_dir", "must not contain control characters")
		case !filepath.IsAbs(v.StateDir):
			return fail("state_dir", "must be an absolute path, got %q", v.StateDir)
		}
		out.StateDir = filepath.Clean(v.StateDir)
	}
	return out, nil
}
