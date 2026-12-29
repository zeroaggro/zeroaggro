package release

import (
	"errors"
	"fmt"
	"regexp"

	"github.com/zeroaggro/zeroaggro/pkg/update"
)

var (
	// ErrSuperseded: the requested release is older than the last one
	// signed on its channel (a late or re-run job); nothing was signed.
	ErrSuperseded = errors.New("release: superseded by a newer signed release")
	// ErrNothingToRefresh: the channel has no signed manifest yet, neither
	// in the signer's state nor on the live feed.
	ErrNothingToRefresh = errors.New("release: nothing to refresh")
)

var (
	commitRE = regexp.MustCompile(`^[0-9a-f]{40}$`)
	// stableTagRE is a stable release tag: no pre-release, no build.
	stableTagRE = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
)

// Request names what to sign: the edge channel takes Commit, the stable
// channel takes Tag; nothing else comes from the caller.
type Request struct {
	Channel update.Channel
	// Commit is the 40 lowercase hex digit commit (edge only).
	Commit string
	// Tag is v<major>.<minor>.<patch> without pre-release (stable only).
	Tag string
}

// Validate checks the request's shape strictly.
func (r Request) Validate() error {
	switch r.Channel {
	case update.ChannelEdge:
		if r.Tag != "" {
			return errors.New("release: edge takes a commit, not a tag")
		}
		if !commitRE.MatchString(r.Commit) {
			return fmt.Errorf("release: commit must be 40 lowercase hex digits, got %q", r.Commit)
		}
	case update.ChannelStable:
		if r.Commit != "" {
			return errors.New("release: stable takes a tag, not a commit")
		}
		if !stableTagRE.MatchString(r.Tag) {
			return fmt.Errorf("release: tag must be v<major>.<minor>.<patch> without pre-release, got %q", r.Tag)
		}
	default:
		return fmt.Errorf("release: channel must be edge or stable, got %q", r.Channel)
	}
	return nil
}

func validChannel(c update.Channel) error {
	if c != update.ChannelEdge && c != update.ChannelStable {
		return fmt.Errorf("release: channel must be edge or stable, got %q", c)
	}
	return nil
}
