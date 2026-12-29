package updatepolicy

import (
	"errors"

	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// CodeFeedUnreachable is FeedErrorCode's code for an error that is no
// verdict on the feed: it could not be fetched (a network error, a timeout,
// an HTTP status other than 200). Every other code rejected what it got.
const CodeFeedUnreachable = "feed_unreachable"

// FeedErrorCode maps an update.Client.Check error to the short status code
// an updater reports (protocol.UpdateStatus.LastError): an open code of
// [a-z0-9_], never free text, so no path or secret reaches a receiver.
// The log carries the detail. Errors matching no update sentinel are
// "feed_unreachable".
func FeedErrorCode(err error) string {
	switch {
	case errors.Is(err, update.ErrInvalidSignature):
		return "invalid_signature"
	case errors.Is(err, update.ErrInvalidEnvelope), errors.Is(err, update.ErrInvalidManifest):
		return "invalid_manifest"
	case errors.Is(err, update.ErrChannelMismatch):
		return "channel_mismatch"
	case errors.Is(err, update.ErrManifestExpired):
		return "expired"
	case errors.Is(err, update.ErrReplay):
		return "replay"
	case errors.Is(err, update.ErrDowngrade):
		return "downgrade"
	case errors.Is(err, update.ErrInvalidState):
		return "state_corrupt"
	case errors.Is(err, update.ErrInsecureURL):
		return "insecure_url"
	case errors.Is(err, update.ErrTooLarge):
		return "too_large"
	}
	return CodeFeedUnreachable
}
