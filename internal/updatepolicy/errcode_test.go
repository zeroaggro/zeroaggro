package updatepolicy

import (
	"errors"
	"fmt"
	"testing"

	"github.com/zeroaggro/zeroaggro/pkg/update"
)

func TestFeedErrorCode(t *testing.T) {
	for err, want := range map[error]string{
		update.ErrInvalidSignature: "invalid_signature",
		update.ErrInvalidEnvelope:  "invalid_manifest",
		update.ErrInvalidManifest:  "invalid_manifest",
		update.ErrChannelMismatch:  "channel_mismatch",
		update.ErrManifestExpired:  "expired",
		update.ErrReplay:           "replay",
		update.ErrDowngrade:        "downgrade",
		update.ErrInvalidState:     "state_corrupt",
		update.ErrInsecureURL:      "insecure_url",
		update.ErrTooLarge:         "too_large",
		errors.New("dial tcp"):     "feed_unreachable",
	} {
		if got := FeedErrorCode(fmt.Errorf("wrapped: %w", err)); got != want {
			t.Errorf("%v: %q, want %q", err, got, want)
		}
	}
}
