package imapcoll

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

const stateVersion = 1

// state is the collector's memory between polls (collector.State, JSON).
// Maps encode with sorted keys, so equal states encode to equal bytes.
type state struct {
	V       int                     `json:"v"`
	Folders map[string]*folderState `json:"folders"`
	Active  map[string]*activeIssue `json:"active"`
}

// folderState is how far a folder was read.
type folderState struct {
	UIDValidity uint32 `json:"uidvalidity"`
	LastUID     uint32 `json:"last_uid"`
	// Lookback is set while the folder is still catching up on its
	// lookback window (first run or after a UIDVALIDITY change, more than
	// MaxMessagesPerPoll matching mails): only mails in the window count.
	Lookback bool `json:"lookback,omitempty"`
}

// activeIssue is one open issue, keyed by its stable key.
type activeIssue struct {
	Rule      string            `json:"rule"`
	Severity  protocol.Severity `json:"severity"`
	Title     string            `json:"title"`
	Detail    string            `json:"detail,omitempty"`
	RouteTags []string          `json:"route_tags,omitempty"`
	LastMatch time.Time         `json:"last_match"`
	ExpiresAt *time.Time        `json:"expires_at,omitempty"`
}

// decodeState parses prev. ok is false when prev is set but unusable (bad
// JSON or another version); the caller then starts from scratch.
func decodeState(prev collector.State) (st *state, ok bool) {
	st = &state{V: stateVersion, Folders: map[string]*folderState{}, Active: map[string]*activeIssue{}}
	if len(prev) == 0 {
		return st, true
	}
	var in state
	if err := json.Unmarshal(prev, &in); err != nil || in.V != stateVersion {
		return st, false
	}
	for k, v := range in.Folders {
		if v != nil {
			st.Folders[k] = v
		}
	}
	for k, v := range in.Active {
		if v != nil && protocol.StableKey(k).Validate() == nil && v.Severity.Valid() {
			st.Active[k] = v
		}
	}
	return st, true
}

func (st *state) encode() (collector.State, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(st); err != nil {
		return nil, err
	}
	return collector.State(bytes.TrimSuffix(buf.Bytes(), []byte("\n"))), nil
}

// expire drops issues whose TTL passed at now.
func (st *state) expire(now time.Time) {
	for k, a := range st.Active {
		if a.ExpiresAt != nil && !now.Before(*a.ExpiresAt) {
			delete(st.Active, k)
		}
	}
}

// evict keeps at most max issues, dropping the oldest last match first
// (ties: smaller key first). It returns how many it dropped.
func (st *state) evict(max int) int {
	n := len(st.Active) - max
	if n <= 0 {
		return 0
	}
	keys := make([]string, 0, len(st.Active))
	for k := range st.Active {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int {
		if c := st.Active[a].LastMatch.Compare(st.Active[b].LastMatch); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	for _, k := range keys[:n] {
		delete(st.Active, k)
	}
	return n
}

// issues returns the snapshot: every active issue, sorted by stable key.
// nil when there is none (all clear).
func (st *state) issues() []protocol.Observation {
	if len(st.Active) == 0 {
		return nil
	}
	keys := make([]string, 0, len(st.Active))
	for k := range st.Active {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := make([]protocol.Observation, 0, len(keys))
	for _, k := range keys {
		a := st.Active[k]
		out = append(out, protocol.Observation{
			StableKey: protocol.StableKey(k),
			Severity:  a.Severity,
			Title:     a.Title,
			Detail:    a.Detail,
			RouteTags: slices.Clone(a.RouteTags),
		})
	}
	return out
}
