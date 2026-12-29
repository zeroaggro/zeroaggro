package selfupdate

import (
	"errors"

	"github.com/zeroaggro/zeroaggro/internal/updatepolicy"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// Codes reported in protocol.UpdateStatus.LastError. They are short open
// codes ([a-z0-9_]), never free text, so no path or secret reaches a
// receiver; the log carries the detail.
const (
	codeNoTrustedKeys     = "no_trusted_keys"
	codeFeedUnreachable   = "feed_unreachable"
	codeInvalidSignature  = "invalid_signature"
	codeInvalidManifest   = "invalid_manifest"
	codeChannelMismatch   = "channel_mismatch"
	codeExpired           = "expired"
	codeReplay            = "replay"
	codeDowngrade         = "downgrade"
	codeStateCorrupt      = "state_corrupt"
	codeStateDir          = "state_dir_unwritable"
	codeStateDirInsecure  = "state_dir_insecure"
	codeBinaryDir         = "binary_dir_unwritable"
	codeInsecureURL       = "insecure_url"
	codeTooLarge          = "too_large"
	codeNoArtifact        = "no_artifact"
	codeHashMismatch      = "hash_mismatch"
	codeSizeMismatch      = "size_mismatch"
	codeDownloadTimeout   = "download_timeout"
	codeDownloadFailed    = "download_failed"
	codeSmokeTest         = "smoke_test_failed"
	codeSmokeTimeout      = "smoke_test_timeout"
	codeSwapFailed        = "swap_failed"
	codeRollbackFailed    = "rollback_failed"
	codeVersionFailed     = "version_failed"
	codeNotSupervised     = "not_supervised"
	codeContainer         = "container"
	codeOffline           = "offline"
	codeNotReady          = "not_ready"
	codeRollbackUnsafe    = "rollback_unsafe"
	codeBackupFailed      = "backup_failed"
	codeLockFailed        = "lock_failed"
	codeInvalidVersion    = "invalid_current_version"
	codeUnsupportedBinary = "unsupported_binary"
)

// feedErrCode maps an update.Client.Check error to a status code
// (shared with the host updater).
func feedErrCode(err error) string { return updatepolicy.FeedErrorCode(err) }

// downloadErrCode maps an update.Client.Download error to a status code.
func downloadErrCode(err error) string {
	switch {
	case errors.Is(err, update.ErrHashMismatch):
		return codeHashMismatch
	case errors.Is(err, update.ErrSizeMismatch), errors.Is(err, update.ErrTooLarge):
		return codeSizeMismatch
	case errors.Is(err, update.ErrDownloadTimeout):
		return codeDownloadTimeout
	case errors.Is(err, update.ErrInsecureURL):
		return codeInsecureURL
	}
	return codeDownloadFailed
}
