package release

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/atomicfile"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// channelState is the signer's record of the last manifest it signed (or
// adopted from the live feed) on one channel.
type channelState struct {
	// Manifest is the last signed manifest; Refresh re-signs it.
	Manifest update.Manifest `json:"manifest"`
	// Verify is the update.State a client holds after accepting it; every
	// new envelope is self-verified against it.
	Verify update.State `json:"verify"`
}

func (s *Signer) statePath(c update.Channel) string {
	return filepath.Join(s.cfg.StateDir, string(c)+".json")
}

// loadState returns the channel's state, or (nil, nil) when there is none
// yet. A state file that does not parse or names another channel is an
// error: the operator has to look at it.
func (s *Signer) loadState(c update.Channel) (*channelState, error) {
	raw, err := os.ReadFile(s.statePath(c))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("release: state: %w", err)
	}
	var st channelState
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&st); err != nil {
		return nil, fmt.Errorf("release: state %s: %w", s.statePath(c), err)
	}
	if st.Manifest.Channel != c || st.Manifest.Serial == 0 || st.Verify.LastSerial != st.Manifest.Serial {
		return nil, fmt.Errorf("release: state %s is inconsistent; move it away to re-adopt the live feed", s.statePath(c))
	}
	if _, err := update.ParseVersion(st.Manifest.Version); err != nil {
		return nil, fmt.Errorf("release: state %s: %w", s.statePath(c), err)
	}
	return &st, nil
}

// saveState writes the channel's state atomically (temp file, fsync,
// rename) with mode 0600.
func (s *Signer) saveState(c update.Channel, st channelState) error {
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := atomicfile.Write(s.statePath(c), append(raw, '\n'), 0o600); err != nil {
		return fmt.Errorf("release: state: %w", err)
	}
	return nil
}

// loadOrAdopt returns the channel's state; without one it adopts the live
// feed as the floor (nil when the feed does not exist yet). A state that
// is behind a live feed signed with the signer's own keys (restored from
// a backup) is refused: re-signing it would publish an older release
// above the live serial.
func (s *Signer) loadOrAdopt(ctx context.Context, c update.Channel, pubs []update.PublicKey) (*channelState, error) {
	st, err := s.loadState(c)
	if err != nil {
		return nil, err
	}
	if st == nil {
		live, err := s.liveFeed(ctx, c, pubs)
		if err != nil {
			return nil, fmt.Errorf("release: no state, and %w", err)
		}
		if live == nil {
			s.log.Info("no state and no live feed: starting fresh", "channel", c)
			return nil, nil
		}
		s.log.Info("no state: adopted the live feed as the floor", "channel", c, "serial", live.Manifest.Serial, "version", live.Manifest.Version)
		return live, nil
	}
	// The state is the authority; the live feed only catches a stale one.
	// A feed that cannot be read or verified (e.g. a forged one) is the
	// publisher's to replace, so it does not stop the run.
	live, err := s.liveFeed(ctx, c, pubs)
	switch {
	case err != nil:
		s.log.Warn("could not compare the state with the live feed", "channel", c, "err", err)
	case live != nil && live.Manifest.Serial > st.Manifest.Serial:
		return nil, fmt.Errorf("release: the %s state (serial %d, %s) is behind the live feed (serial %d, %s), which verifies with the signer's keys; "+
			"was the state restored from a backup? Move %s away so the next run adopts the live feed",
			c, st.Manifest.Serial, st.Manifest.Version, live.Manifest.Serial, live.Manifest.Version, s.statePath(c))
	}
	return st, nil
}

// liveFeed fetches <feed_base_url>/<channel>.json and verifies it with the
// signer's own keys; nil, nil when there is no feed yet (404). It is
// checked as of its own issued_at: a floor needs authenticity, not
// freshness, so an expired live feed (the runner was down for a month)
// still counts.
func (s *Signer) liveFeed(ctx context.Context, c update.Channel, pubs []update.PublicKey) (*channelState, error) {
	return s.feedAt(ctx, strings.TrimRight(s.cfg.FeedBaseURL, "/")+"/"+string(c)+".json", c, pubs)
}

// feedAt is liveFeed for the envelope at url.
func (s *Signer) feedAt(ctx context.Context, url string, c update.Channel, pubs []update.PublicKey) (*channelState, error) {
	body, _, err := s.getBody(ctx, url, maxFeedBody, nil)
	if isNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("the live feed cannot be read: %w", err)
	}
	asOf := s.now()
	if t, ok := peekIssuedAt(body); ok {
		asOf = t
	}
	m, vs, err := update.Verify(body, c, pubs, update.State{}, asOf)
	if err != nil {
		return nil, fmt.Errorf("the live feed %s does not verify with the signer's keys: %w", url, err)
	}
	return &channelState{Manifest: m, Verify: vs}, nil
}

// peekIssuedAt reads issued_at from an envelope without verifying it; it
// only chooses the clock update.Verify checks the envelope against.
func peekIssuedAt(env []byte) (time.Time, bool) {
	var e struct {
		Payload string `json:"payload"`
	}
	if json.Unmarshal(env, &e) != nil {
		return time.Time{}, false
	}
	payload, err := base64.StdEncoding.DecodeString(e.Payload)
	if err != nil {
		return time.Time{}, false
	}
	var m struct {
		IssuedAt time.Time `json:"issued_at"`
	}
	if json.Unmarshal(payload, &m) != nil || m.IssuedAt.IsZero() {
		return time.Time{}, false
	}
	return m.IssuedAt, true
}
