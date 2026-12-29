package hacoll

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
)

const stateVersion = 1

// MaxStateEntries bounds the timers kept in the state.
const MaxStateEntries = 4096

// state is the collector's memory between polls (collector.State, JSON),
// as RFC3339 UTC times:
//
//   - Since: when each currently matching (rule, entity) or repair key
//     started to hold (for every rule, also with for_sec 0, so the
//     "Since:" text and the for_sec timer survive a Home Assistant restart
//     that resets last_changed).
//   - Held: when a key without a reading (its entity unavailable, unknown
//     or missing) started to be held; see evaluate. Every Held key is also
//     in Since. Held is omitted when empty, so a state written before it
//     existed decodes unchanged (still version 1).
//
// Maps encode with sorted keys and nothing in the state changes between
// polls while nothing in Home Assistant does, so equal states encode to
// equal bytes and the engine skips the save.
type state struct {
	V     int               `json:"v"`
	Since map[string]string `json:"since"`
	Held  map[string]string `json:"held,omitempty"`
}

func newState() *state {
	return &state{V: stateVersion, Since: map[string]string{}, Held: map[string]string{}}
}

// decodeState parses prev. ok is false when prev is set but unusable (bad
// JSON or another version); the caller then starts empty. Entries with an
// unparsable time are dropped, and Held entries without a Since entry;
// times are normalised to whole-second UTC.
func decodeState(prev collector.State) (st *state, ok bool) {
	st = newState()
	if len(prev) == 0 {
		return st, true
	}
	var in state
	if err := json.Unmarshal(prev, &in); err != nil || in.V != stateVersion {
		return st, false
	}
	for k, v := range in.Since {
		if t, ok := parseStateTime(v); ok && k != "" {
			st.Since[k] = formatStateTime(t)
		}
	}
	for k, v := range in.Held {
		if t, ok := parseStateTime(v); ok && st.Since[k] != "" {
			st.Held[k] = formatStateTime(t)
		}
	}
	return st, true
}

func parseStateTime(v string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC().Truncate(time.Second), true
}

func formatStateTime(t time.Time) string { return t.UTC().Truncate(time.Second).Format(time.RFC3339) }

func lookup(m map[string]string, key string) (time.Time, bool) {
	v, ok := m[key]
	if !ok {
		return time.Time{}, false
	}
	return parseStateTime(v)
}

// since returns when key started to hold, if known.
func (st *state) since(key string) (time.Time, bool) {
	if st == nil {
		return time.Time{}, false
	}
	return lookup(st.Since, key)
}

// heldSince returns when key started to be held, if it is.
func (st *state) heldSince(key string) (time.Time, bool) {
	if st == nil {
		return time.Time{}, false
	}
	return lookup(st.Held, key)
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

// dropNewest removes the n entries that started last (ties: larger key
// first), so the longest-running timers survive.
func (st *state) dropNewest(n int) {
	if n <= 0 {
		return
	}
	keys := make([]string, 0, len(st.Since))
	for k := range st.Since {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int {
		// RFC3339 UTC with whole seconds sorts as text.
		if c := strings.Compare(st.Since[b], st.Since[a]); c != 0 {
			return c
		}
		return strings.Compare(b, a)
	})
	for _, k := range keys[:min(n, len(keys))] {
		delete(st.Since, k)
		delete(st.Held, k)
	}
}

// encodeCapped encodes st within MaxStateEntries and
// collector.MaxStateBytes, dropping the newest timers first. It returns
// the encoded state and how many entries it dropped.
func (st *state) encodeCapped() (collector.State, int, error) {
	dropped := 0
	if n := len(st.Since) - MaxStateEntries; n > 0 {
		st.dropNewest(n)
		dropped += n
	}
	for {
		out, err := st.encode()
		if err != nil {
			return nil, dropped, err
		}
		if len(out) <= collector.MaxStateBytes || len(st.Since) == 0 {
			return out, dropped, nil
		}
		n := max(1, len(st.Since)/10)
		st.dropNewest(n)
		dropped += n
	}
}
