package selfupdate

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Stable keys of the updater's standing issues (decisions D6). Only local
// faults are issues; for the agent "a newer version exists" is the
// receivers' (#115), while the relay reports it itself (keyAvailable).
const (
	keyRollback       protocol.StableKey = "update:rollback"
	keyRollbackFailed protocol.StableKey = "update:rollback_failed"
	keyStateCorrupt   protocol.StableKey = "update:state_corrupt"
	keyStateDir       protocol.StableKey = "update:state_dir"
	keyBinaryDir      protocol.StableKey = "update:binary_dir"
	keyBackup         protocol.StableKey = "update:backup"
	keyAvailable      protocol.StableKey = KeyAvailable
)

type observation struct{ title, detail string }

// KeyAvailable is the stable key of the relay's issue about a release it
// does not install by itself.
const KeyAvailable protocol.StableKey = "update:available"

// Issues returns the updater's current standing issues, the complete set:
// a rolled-back or failed update, a failed rollback, a corrupt state file,
// a state or binary directory the program cannot write, a failed backup
// and, for the relay, a release it does not install by itself. An empty
// set means healthy. ok is false before Preflight, when nothing can be
// said (the standing set stays). Titles and details only change when the
// fault does, so standing issues do not re-notify.
func (m *Manager) Issues() (issues []protocol.Observation, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.ready {
		return nil, false
	}
	obs := []protocol.Observation{}
	if r := m.st.LastRollback; r != nil && !m.stateCorrupt {
		o := protocol.Observation{StableKey: keyRollback, Severity: protocol.SeverityWarn}
		if r.Reason == reasonSmokeTest {
			o.Title = "Self-update to " + r.From + " failed its self-test and was not installed"
		} else {
			o.Title = "Self-update to " + r.From + " failed and was rolled back"
		}
		o.Detail = fmt.Sprintf("The %s runs %s (reason: %s). It will not try %s again; a newer release is installed when it appears. "+
			"The %[1]s log has the details.", m.opts.Component, r.To, r.Reason, r.From)
		o.Title, o.Detail = wireText(o.Title, protocol.MaxTitleLen), wireText(o.Detail, protocol.MaxDetailLen)
		obs = append(obs, o)
	}
	if m.notice != nil {
		obs = append(obs, *m.notice)
	}
	for key, f := range m.faults {
		obs = append(obs, protocol.Observation{
			StableKey: key, Severity: protocol.SeverityWarn,
			Title: wireText(f.title, protocol.MaxTitleLen), Detail: wireText(f.detail, protocol.MaxDetailLen),
		})
	}
	slices.SortFunc(obs, func(a, b protocol.Observation) int { return strings.Compare(string(a.StableKey), string(b.StableKey)) })
	return obs, true
}

// wireText makes s safe for an issue title or detail: valid UTF-8, no
// control characters, at most n runes.
func wireText(s string, n int) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '�'
		}
		return r
	}, s)
	if utf8.RuneCountInString(s) > n {
		s = string([]rune(s)[:n-1]) + "…"
	}
	return s
}
