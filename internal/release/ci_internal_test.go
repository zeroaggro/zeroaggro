package release

import (
	"reflect"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// SetCIFeedRetryDelay lets the external tests skip the pause before a 404
// of the live feed is believed.
func SetCIFeedRetryDelay(t *testing.T, d time.Duration) {
	old := ciFeedRetryDelay
	ciFeedRetryDelay = d
	t.Cleanup(func() { ciFeedRetryDelay = old })
}

// SetCITrustedKeys stands in for the keys that keys.go compiles in.
func SetCITrustedKeys(t *testing.T, keys ...update.PublicKey) {
	old := ciTrustedKeys
	ciTrustedKeys = func() []update.PublicKey { return keys }
	t.Cleanup(func() { ciTrustedKeys = old })
}

// TestCIReleaseSetMatchesExampleConfig: both signing modes must describe the
// same release files, or switching modes drops platforms from the feed.
func TestCIReleaseSetMatchesExampleConfig(t *testing.T) {
	cfg, err := LoadConfig("../../cmd/zeroaggro-sign/config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.Components, ciComponents) || !reflect.DeepEqual(cfg.Platforms, ciPlatforms) || !reflect.DeepEqual(cfg.Tools, ciTools) {
		t.Errorf("dedicated: %v %v %v\nCI: %v %v %v", cfg.Components, cfg.Platforms, cfg.Tools, ciComponents, ciPlatforms, ciTools)
	}
	var dbs []string
	for _, im := range cfg.Images {
		dbs = append(dbs, im.Component)
	}
	if !reflect.DeepEqual(dbs, ciDatabases) {
		t.Errorf("image components %v, CI checks the migrations of %v", dbs, ciDatabases)
	}
	if cfg.StableArtifactURL != DefaultCIArtifactURL {
		t.Errorf("stable artifacts at %s and %s", cfg.StableArtifactURL, DefaultCIArtifactURL)
	}
}
