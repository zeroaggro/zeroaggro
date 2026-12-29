package config

import (
	"path/filepath"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/updatepolicy"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// UpdateCollectorID is the ID of the built-in collector that reports the
// self-updater's issues; collectors[] cannot use it.
const UpdateCollectorID = "zeroaggro-relay-update"

// rawUpdate is the update block. Durations are whole seconds, like every
// other duration of the relay config.
type rawUpdate struct {
	Mode               string `json:"mode"`
	Channel            string `json:"channel"`
	Window             string `json:"window"`
	CheckIntervalSec   *int   `json:"check_interval_sec"`
	RollbackTimeoutSec *int   `json:"rollback_timeout_sec"`
	FeedURL            string `json:"feed_url"`
	StateDir           string `json:"state_dir"`
}

// resolve applies the shared rules (updatepolicy.Values) and the relay's
// own defaults: the feed of the fleet version check, off when that feed is
// disabled ("never fetches"), and a state directory next to the database,
// which the relay can write wherever it is installed.
func (r rawUpdate) resolve(dbPath string, feed UpdateFeed) (updatepolicy.Settings, error) {
	s, ferr := updatepolicy.Values{
		Mode: r.Mode, Channel: r.Channel, Window: r.Window,
		CheckInterval: seconds(r.CheckIntervalSec), RollbackTimeout: seconds(r.RollbackTimeoutSec),
		FeedURL: r.FeedURL, StateDir: r.StateDir,
	}.Resolve()
	if ferr != nil {
		field := ferr.Field
		if field == "check_interval" || field == "rollback_timeout" {
			field += "_sec"
		}
		return updatepolicy.Settings{}, fieldErr("update."+field, "%s", ferr.Reason)
	}
	if r.Mode == "" && feed.Disabled {
		s.Mode = protocol.UpdateModeOff
	}
	if r.FeedURL == "" && feed.URL != "" {
		s.FeedURL = feed.URL
	}
	if s.StateDir == "" {
		if dbPath == "" {
			return updatepolicy.Settings{}, fieldErr("db_path", "is required")
		}
		db, err := filepath.Abs(dbPath)
		if err != nil {
			return updatepolicy.Settings{}, fieldErr("db_path", "%v", err)
		}
		s.StateDir = filepath.Join(filepath.Dir(db), "update")
	}
	return s, nil
}

// seconds is v seconds, or nil when v is unset. Values outside the range
// of any bound are cut first, so the product cannot overflow.
func seconds(v *int) *time.Duration {
	if v == nil {
		return nil
	}
	d := time.Duration(min(max(*v, -1), 1<<30)) * time.Second
	return &d
}
