package chat

import (
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// State says what a Message shows, and so which rendering a platform uses.
type State string

// Message states.
const (
	// StateOpen is a standing issue: the full card.
	StateOpen State = "open"
	// StateResolved is the fallback text of a message whose delete was
	// refused: a short card that says the issue resolved.
	StateResolved State = "resolved"
	// StateSuperseded is the fallback text of a message that a newer one
	// replaced but whose delete was refused: a short card that points to
	// the newer message.
	StateSuperseded State = "superseded"
	// StateTest is the test message (Sink.SendTest): a full card that
	// describes no real issue.
	StateTest State = "test"
)

// Short reports whether s is rendered as a short card (Label, the crossed
// out title and the source) instead of the full card.
func (s State) Short() bool { return s == StateResolved || s == StateSuperseded }

// Message is a platform-neutral card. Every string in it is untrusted text
// that the platform escapes when it renders the card.
type Message struct {
	// State selects the rendering.
	State State
	// Severity is the issue's severity (StateOpen; StateTest uses info).
	Severity protocol.Severity
	// Title is the one-line summary.
	Title string
	// Detail is free text, possibly several lines; "" if none. Platforms
	// truncate it first when the card exceeds their length limit.
	Detail string
	// SourceID is the reporting source.
	SourceID protocol.SourceID
	// RouteTags are the issue's route tags, rendered as "#tag".
	RouteTags []string
	// FirstSeenAt is when the occurrence was first seen; zero if unknown.
	FirstSeenAt time.Time
	// Link is an absolute http(s) URL with a host, or "" if the issue has
	// none or an unusable one.
	Link string
}

// Shared wording. Platforms add only their markup.
const (
	// TestTitle is the test message's title.
	TestTitle = "ZeroAggro test message"
	// TestDetail is the test message's text.
	TestDetail = "This channel can receive ZeroAggro alerts. It does not describe a real issue."
	// LinkText is the visible text of the issue's link.
	LinkText = "Open"
	// SinceText introduces the first-seen time in the footer.
	SinceText = "since"
)

// FromIssue returns the card of issue in state st.
func FromIssue(issue protocol.Issue, st State) Message {
	m := Message{
		State:       st,
		Severity:    issue.Severity,
		Title:       issue.Title,
		Detail:      issue.Detail,
		SourceID:    issue.SourceID,
		RouteTags:   slices.Clone(issue.RouteTags),
		FirstSeenAt: issue.FirstSeenAt,
	}
	if linkable(issue.URL) {
		m.Link = issue.URL
	}
	return m
}

// TestMessage returns the test message's card.
func TestMessage() Message {
	return Message{State: StateTest, Severity: protocol.SeverityInfo, Title: TestTitle, Detail: TestDetail}
}

// Label is the card's first line: a severity marker for an open issue
// ("🔴 CRITICAL"), or the state's marker for the other states. An unknown
// severity is shown upper-cased, so Label is untrusted text too.
func (m Message) Label() string {
	switch m.State {
	case StateResolved:
		return "✅ RESOLVED"
	case StateSuperseded:
		return "↻ Moved to a newer message"
	case StateTest:
		return "🧪 TEST"
	}
	switch m.Severity {
	case protocol.SeverityCritical:
		return "🔴 CRITICAL"
	case protocol.SeverityWarn:
		return "🟡 WARN"
	case protocol.SeverityInfo:
		return "🔵 INFO"
	default:
		return "⚪ " + strings.ToUpper(string(m.Severity))
	}
}

// linkable reports whether u is shown as a link: only absolute http(s)
// URLs with a host. Protocol validation already guarantees this, but the
// package is shared, so it does not rely on its callers for it.
func linkable(u string) bool {
	if u == "" {
		return false
	}
	p, err := url.Parse(u)
	return err == nil && p.Host != "" &&
		(strings.EqualFold(p.Scheme, "http") || strings.EqualFold(p.Scheme, "https"))
}
