package fleet_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/zeroaggro/zeroaggro/pkg/fleet"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
	"github.com/zeroaggro/zeroaggro/pkg/update/updatetest"
)

var issued = time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)

func stable(version string, edit ...func(*update.Manifest)) update.Manifest {
	m := updatetest.Manifest(update.ChannelStable, version, 7, issued)
	for _, e := range edit {
		e(&m)
	}
	return m
}

func edge(version string, edit ...func(*update.Manifest)) update.Manifest {
	m := updatetest.Manifest(update.ChannelEdge, version, 9, issued)
	for _, e := range edit {
		e(&m)
	}
	return m
}

func securityForced(m *update.Manifest) { m.SecurityForced = true }

func minUpdateFrom(v string) func(*update.Manifest) {
	return func(m *update.Manifest) { m.MinUpdateFrom = v }
}

func agentStatus(edit ...func(*protocol.UpdateStatus)) *protocol.UpdateStatus {
	u := &protocol.UpdateStatus{Mode: protocol.UpdateModeAuto, State: protocol.UpdateStateUpToDate}
	for _, e := range edit {
		e(u)
	}
	return u
}

func hostUpdater(component, current string, edit ...func(*protocol.UpdateStatus)) *protocol.UpdateStatus {
	return agentStatus(append([]func(*protocol.UpdateStatus){func(u *protocol.UpdateStatus) {
		u.Component, u.CurrentVersion, u.Channel = component, current, protocol.UpdateChannelStable
	}}, edit...)...)
}

// Issues as a receiver stored them in an agent's version source.
var (
	openWarn = protocol.Observation{StableKey: fleet.KeyOutdated, Severity: protocol.SeverityWarn,
		Title: "nas is on v1.2.0, current is v1.4.0", Detail: "Runs v1.2.0 on the stable channel, 2 minor versions behind v1.4.0."}
	openCritical = protocol.Observation{StableKey: fleet.KeyOutdated, Severity: protocol.SeverityCritical,
		Title: "nas is on v1.2.0, security update v1.2.1 required", Detail: "Runs v1.2.0 on the stable channel; v1.2.1 is a security release. Update now."}
	openUpdater = protocol.Observation{StableKey: fleet.KeyUpdaterOutdated, Severity: protocol.SeverityWarn,
		Title: "Updater (vps-1) is on v1.1.0, current is v1.4.0"}
	openProtocol = protocol.Observation{StableKey: fleet.KeyProtocolDeprecated, Severity: protocol.SeverityWarn,
		Title: "nas uses deprecated protocol v1, current is v2"}
)

// standing returns obs as the store keeps them: open issues of the
// agent's version source, as reconciler.Store.Standing returns them.
func standing(obs ...protocol.Observation) []protocol.Issue {
	var out []protocol.Issue
	for _, o := range obs {
		key := protocol.IssueKey{Project: "p1", Source: protocol.VersionSourceID("ag_01"), StableKey: o.StableKey}
		out = append(out, protocol.Issue{
			ID: key.String(), ProjectID: key.Project, SourceID: key.Source, StableKey: o.StableKey,
			Severity: o.Severity, Title: o.Title, Detail: o.Detail, URL: o.URL, RouteTags: o.RouteTags,
			Status: protocol.StatusOpen, FirstSeenAt: issued, LastSeenAt: issued,
		})
	}
	return out
}

// want is the part of an observation each case pins.
type want struct {
	key   protocol.StableKey
	sev   protocol.Severity
	title string
}

func TestEvaluate(t *testing.T) {
	feed := func(ms ...update.Manifest) fleet.FeedSnapshot {
		var fs fleet.FeedSnapshot
		for _, m := range ms {
			if m.Channel == update.ChannelEdge {
				fs.Edge = m
			} else {
				fs.Stable = m
			}
		}
		return fs
	}
	outdated := func(title string) want { return want{fleet.KeyOutdated, protocol.SeverityWarn, title} }
	critical := func(title string) want { return want{fleet.KeyOutdated, protocol.SeverityCritical, title} }

	cases := []struct {
		name     string
		agent    fleet.AgentSnapshot
		feed     fleet.FeedSnapshot
		open     []protocol.Observation // the version source's open issues
		receiver int                    // 0 means protocol.Version
		want     []want
	}{
		// A home relay that reports to the cloud (#150): an agent's rules,
		// a relay's fallback name.
		{name: "relay", agent: fleet.AgentSnapshot{Name: "attic", Relay: true, AgentVersion: "v1.1.0"}, feed: feed(stable("v1.4.0")),
			want: []want{outdated("attic is on v1.1.0, current is v1.4.0")}},
		{name: "relay without a name", agent: fleet.AgentSnapshot{Relay: true, AgentVersion: "v1.1.0"}, feed: feed(stable("v1.4.0")),
			want: []want{outdated("Relay is on v1.1.0, current is v1.4.0")}},
		// Versions that are not checked.
		{name: "dev build", agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "dev"}, feed: feed(stable("v9.0.0"))},
		{name: "empty version", agent: fleet.AgentSnapshot{Name: "nas"}, feed: feed(stable("v9.0.0"))},
		{name: "unparseable version", agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "1.0.0"}, feed: feed(stable("v9.0.0"))},
		{name: "dev build with update status", agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "dev", Update: agentStatus()}, feed: feed(stable("v9.0.0"))},

		// The stable rules.
		{name: "up to date", agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.0"}, feed: feed(stable("v1.4.0"))},
		{name: "newer than the feed", agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.5.0"}, feed: feed(stable("v1.4.0"))},
		{name: "patch behind", agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.0"}, feed: feed(stable("v1.4.3"))},
		{name: "one minor behind", agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.3.9"}, feed: feed(stable("v1.4.0"))},
		{
			name: "two minors behind", agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.2.5"}, feed: feed(stable("v1.4.0")),
			want: []want{outdated("nas is on v1.2.5, current is v1.4.0")},
		},
		{
			name: "a major behind", agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v0.9.0"}, feed: feed(stable("v1.0.0")),
			want: []want{outdated("nas is on v0.9.0, current is v1.0.0")},
		},
		{
			name: "security release", agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.0"}, feed: feed(stable("v1.4.1", securityForced)),
			want: []want{critical("nas is on v1.4.0, security update v1.4.1 required")},
		},
		{
			name: "security release beats a major behind", agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v0.1.0"}, feed: feed(stable("v1.4.1", securityForced)),
			want: []want{critical("nas is on v0.1.0, security update v1.4.1 required")},
		},
		{name: "security release installed", agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.1"}, feed: feed(stable("v1.4.1", securityForced))},
		{
			name: "older than min_update_from", agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.3.0"}, feed: feed(stable("v1.4.0", minUpdateFrom("v1.3.5"))),
			want: []want{outdated("nas is on v1.3.0, current is v1.4.0")},
		},
		{name: "at min_update_from", agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.3.5"}, feed: feed(stable("v1.4.0", minUpdateFrom("v1.3.5")))},

		// Channels.
		{
			name:  "edge build without update status follows edge",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.1-edge.10.gaaaaaaa"},
			feed:  feed(stable("v1.9.0"), edge("v1.4.1-edge.20.gbbbbbbb")),
		},
		{
			name:  "edge build two minors behind",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.1-edge.10.gaaaaaaa"},
			feed:  feed(stable("v1.4.0"), edge("v1.6.1-edge.90.gbbbbbbb")),
			want:  []want{outdated("nas is on v1.4.1-edge.10.gaaaaaaa, current is v1.6.1-edge.90.gbbbbbbb")},
		},
		{
			name:  "edge same minor stays quiet without a security release",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.1-edge.10.gaaaaaaa", Update: agentStatus()},
			feed:  feed(edge("v1.4.1-edge.600.gbbbbbbb")),
		},
		{
			name:  "edge security release",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.1-edge.10.gaaaaaaa"},
			feed:  feed(edge("v1.4.1-edge.11.gbbbbbbb", securityForced)),
			want:  []want{critical("nas is on v1.4.1-edge.10.gaaaaaaa, security update v1.4.1-edge.11.gbbbbbbb required")},
		},
		{
			name:  "release build without update status follows stable",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.2.0"},
			feed:  feed(stable("v1.4.0"), edge("v1.2.1-edge.5.gbbbbbbb")),
			want:  []want{outdated("nas is on v1.2.0, current is v1.4.0")},
		},
		{
			name: "reported channel wins over the version's",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.2.0", Update: agentStatus(func(u *protocol.UpdateStatus) {
				u.Channel = protocol.UpdateChannelEdge
			})},
			feed: feed(stable("v1.9.0"), edge("v1.2.1-edge.5.gbbbbbbb")),
		},
		{
			name: "reported stable channel on an edge build",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.2.1-edge.5.gbbbbbbb", Update: agentStatus(func(u *protocol.UpdateStatus) {
				u.Channel = protocol.UpdateChannelStable
			})},
			feed: feed(stable("v1.4.0"), edge("v1.2.1-edge.6.gccccccc")),
			want: []want{outdated("nas is on v1.2.1-edge.5.gbbbbbbb, current is v1.4.0")},
		},
		{
			name:  "no manifest for the channel",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.1-edge.10.gaaaaaaa"},
			feed:  feed(stable("v9.0.0")),
		},

		// Without a manifest only the agent's own security report counts.
		{name: "no feed", agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v0.1.0", Update: agentStatus()}},
		{
			name: "no feed, agent reports a security release",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.0", Update: agentStatus(func(u *protocol.UpdateStatus) {
				u.State, u.AvailableVersion, u.SecurityForced = protocol.UpdateStateAvailable, "v1.4.1", true
			})},
			want: []want{critical("nas is on v1.4.0, security update v1.4.1 required")},
		},
		{
			name: "no feed, security flag without a version",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.0", Update: agentStatus(func(u *protocol.UpdateStatus) {
				u.SecurityForced = true
			})},
		},
		{
			name: "no feed, security version not newer",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.1", Update: agentStatus(func(u *protocol.UpdateStatus) {
				u.AvailableVersion, u.SecurityForced = "v1.4.1", true
			})},
		},
		{
			name: "no feed, unparseable security version",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.0", Update: agentStatus(func(u *protocol.UpdateStatus) {
				u.AvailableVersion, u.SecurityForced = "1.4.1", true
			})},
		},
		{
			name: "the manifest wins over the agent's report",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.0", Update: agentStatus(func(u *protocol.UpdateStatus) {
				u.AvailableVersion, u.SecurityForced = "v1.4.1", true
			})},
			feed: feed(stable("v1.4.1")),
		},

		// Failed updates are the agent's own issues (decision 1).
		{
			name: "rolled back", agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.0", Update: agentStatus(func(u *protocol.UpdateStatus) {
				u.State, u.RolledBackFrom = protocol.UpdateStateRolledBack, "v1.4.1"
			})},
			feed: feed(stable("v1.4.1")),
		},
		{
			name: "update error", agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.0", Update: agentStatus(func(u *protocol.UpdateStatus) {
				u.State, u.LastError = protocol.UpdateStateError, "feed_unreachable"
			})},
			feed: feed(stable("v1.4.1")),
		},

		// Host updaters: the managed service and the updater binary.
		{
			name:  "host updater, both outdated",
			agent: fleet.AgentSnapshot{Name: "vps-1", AgentVersion: "v1.1.0", Update: hostUpdater("cloud", "v1.2.0")},
			feed:  feed(stable("v1.4.0")),
			want: []want{
				outdated("Cloud (vps-1) is on v1.2.0, current is v1.4.0"),
				{fleet.KeyUpdaterOutdated, protocol.SeverityWarn, "Updater (vps-1) is on v1.1.0, current is v1.4.0"},
			},
		},
		{
			name:  "host updater, only the updater outdated",
			agent: fleet.AgentSnapshot{Name: "vps-1", AgentVersion: "v1.1.0", Update: hostUpdater("relay", "v1.4.0")},
			feed:  feed(stable("v1.4.0")),
			want:  []want{{fleet.KeyUpdaterOutdated, protocol.SeverityWarn, "Updater (vps-1) is on v1.1.0, current is v1.4.0"}},
		},
		{
			name:  "host updater, only the service outdated",
			agent: fleet.AgentSnapshot{Name: "vps-1", AgentVersion: "v1.4.0", Update: hostUpdater("relay", "v1.1.0")},
			feed:  feed(stable("v1.4.0")),
			want:  []want{outdated("Relay (vps-1) is on v1.1.0, current is v1.4.0")},
		},
		{
			name:  "host updater, security release for both",
			agent: fleet.AgentSnapshot{Name: "vps-1", AgentVersion: "v1.4.0", Update: hostUpdater("cloud", "v1.4.0")},
			feed:  feed(stable("v1.4.1", securityForced)),
			want: []want{
				critical("Cloud (vps-1) is on v1.4.0, security update v1.4.1 required"),
				{fleet.KeyUpdaterOutdated, protocol.SeverityCritical, "Updater (vps-1) is on v1.4.0, security update v1.4.1 required"},
			},
		},
		{
			name: "host updater, no feed, service security report",
			agent: fleet.AgentSnapshot{Name: "vps-1", AgentVersion: "v1.4.0", Update: hostUpdater("cloud", "v1.4.0", func(u *protocol.UpdateStatus) {
				u.AvailableVersion, u.SecurityForced = "v1.4.1", true
			})},
			want: []want{critical("Cloud (vps-1) is on v1.4.0, security update v1.4.1 required")},
		},
		{
			name:  "host updater, service version unknown",
			agent: fleet.AgentSnapshot{Name: "vps-1", AgentVersion: "v1.1.0", Update: hostUpdater("cloud", "")},
			feed:  feed(stable("v1.4.0")),
			want:  []want{{fleet.KeyUpdaterOutdated, protocol.SeverityWarn, "Updater (vps-1) is on v1.1.0, current is v1.4.0"}},
		},
		{
			name:  "host updater, dev updater build",
			agent: fleet.AgentSnapshot{Name: "vps-1", AgentVersion: "dev", Update: hostUpdater("cloud", "v1.2.0")},
			feed:  feed(stable("v1.4.0")),
			want:  []want{outdated("Cloud (vps-1) is on v1.2.0, current is v1.4.0")},
		},
		{
			name: "host updater on edge",
			agent: fleet.AgentSnapshot{Name: "vps-1", AgentVersion: "v1.2.1-edge.1.gaaaaaaa", Update: hostUpdater("cloud", "v1.2.1-edge.1.gaaaaaaa", func(u *protocol.UpdateStatus) {
				u.Channel = protocol.UpdateChannelEdge
			})},
			feed: feed(stable("v1.4.0"), edge("v1.2.1-edge.9.gbbbbbbb")),
		},

		{
			name: "host updater binary follows the reported channel",
			agent: fleet.AgentSnapshot{Name: "vps-1", AgentVersion: "v1.2.0", Update: hostUpdater("cloud", "v1.2.1-edge.9.gbbbbbbb", func(u *protocol.UpdateStatus) {
				u.Channel = protocol.UpdateChannelEdge
			})},
			feed: feed(stable("v1.4.0"), edge("v1.2.1-edge.9.gbbbbbbb")),
		},
		{
			name:  "host updater binary on an edge build, stable channel",
			agent: fleet.AgentSnapshot{Name: "vps-1", AgentVersion: "v1.2.1-edge.9.gbbbbbbb", Update: hostUpdater("cloud", "v1.4.0")},
			feed:  feed(stable("v1.4.0"), edge("v1.2.1-edge.9.gbbbbbbb")),
			want:  []want{{fleet.KeyUpdaterOutdated, protocol.SeverityWarn, "Updater (vps-1) is on v1.2.1-edge.9.gbbbbbbb, current is v1.4.0"}},
		},

		// The protocol deprecation window.
		{
			name:     "deprecated protocol",
			agent:    fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.0", ProtocolVersion: 1},
			feed:     feed(stable("v1.4.0")),
			receiver: 2,
			want:     []want{{fleet.KeyProtocolDeprecated, protocol.SeverityWarn, "nas uses deprecated protocol v1, current is v2"}},
		},
		{
			name:     "deprecated protocol and outdated, sorted by key",
			agent:    fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.0.0", ProtocolVersion: 1},
			feed:     feed(stable("v1.4.0")),
			receiver: 2,
			want: []want{
				outdated("nas is on v1.0.0, current is v1.4.0"),
				{fleet.KeyProtocolDeprecated, protocol.SeverityWarn, "nas uses deprecated protocol v1, current is v2"},
			},
		},
		{
			name:     "deprecated protocol on a dev build",
			agent:    fleet.AgentSnapshot{Name: "nas", AgentVersion: "dev", ProtocolVersion: 1},
			receiver: 2,
			want:     []want{{fleet.KeyProtocolDeprecated, protocol.SeverityWarn, "nas uses deprecated protocol v1, current is v2"}},
		},
		{name: "current protocol", agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.0", ProtocolVersion: 2}, receiver: 2},

		// A refusal (ADR 0002 §8) is critical, replaces the deprecation
		// warn and never depends on the feed.
		{
			name:     "refused, no feed",
			agent:    fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.0", ProtocolVersion: 1, Refusal: &fleet.Refusal{ProtocolVersion: 1, MinProtocol: 2}},
			receiver: 2,
			want:     []want{{fleet.KeyProtocolRefused, protocol.SeverityCritical, "nas uses protocol v1, this receiver needs v2 or later"}},
		},
		{
			name:     "refused and outdated, both kept",
			agent:    fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.0.0", ProtocolVersion: 1, Refusal: &fleet.Refusal{ProtocolVersion: 1, MinProtocol: 3}},
			feed:     feed(stable("v1.4.0")),
			receiver: 3,
			want: []want{
				outdated("nas is on v1.0.0, current is v1.4.0"),
				{fleet.KeyProtocolRefused, protocol.SeverityCritical, "nas uses protocol v1, this receiver needs v3 or later"},
			},
		},
		{
			name:     "refused, the open deprecation warn resolves",
			agent:    fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.0", ProtocolVersion: 1, Refusal: &fleet.Refusal{ProtocolVersion: 1, MinProtocol: 2}},
			open:     []protocol.Observation{openProtocol},
			receiver: 2,
			want:     []want{{fleet.KeyProtocolRefused, protocol.SeverityCritical, "nas uses protocol v1, this receiver needs v2 or later"}},
		},
		{
			name:     "refusal cleared by an accepted batch resolves it",
			agent:    fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.0", ProtocolVersion: 2},
			open:     []protocol.Observation{{StableKey: fleet.KeyProtocolRefused, Severity: protocol.SeverityCritical, Title: "nas uses protocol v1, this receiver needs v2 or later"}},
			receiver: 2,
		},
		{
			name: "refused host updater",
			agent: fleet.AgentSnapshot{Name: "vps-1", AgentVersion: "v1.4.0", ProtocolVersion: 1, Update: hostUpdater("cloud", "v1.4.0"),
				Refusal: &fleet.Refusal{ProtocolVersion: 1, MinProtocol: 2}},
			receiver: 2,
			want:     []want{{fleet.KeyProtocolRefused, protocol.SeverityCritical, "Updater (vps-1) uses protocol v1, this receiver needs v2 or later"}},
		},
		{name: "newer protocol", agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.0", ProtocolVersion: 3}, receiver: 2},
		{name: "unknown protocol", agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.0"}, receiver: 2},

		{
			name:     "host updater on a deprecated protocol",
			agent:    fleet.AgentSnapshot{Name: "vps-1", AgentVersion: "v1.4.0", ProtocolVersion: 1, Update: hostUpdater("cloud", "v1.4.0")},
			feed:     feed(stable("v1.4.0")),
			receiver: 2,
			want:     []want{{fleet.KeyProtocolDeprecated, protocol.SeverityWarn, "Updater (vps-1) uses deprecated protocol v1, current is v2"}},
		},

		// An unknown channel (no verified, unexpired manifest) keeps the
		// version issues as they are (decision 7).
		{
			name:  "unknown channel keeps an open warn",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.2.0", Update: agentStatus(func(u *protocol.UpdateStatus) { u.State = protocol.UpdateStateIdle })},
			open:  []protocol.Observation{openWarn},
			want:  []want{outdated(openWarn.Title)},
		},
		{
			name:  "unknown channel keeps an open critical",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.2.0"},
			open:  []protocol.Observation{openCritical},
			want:  []want{critical(openCritical.Title)},
		},
		{
			name:  "unknown channel opens nothing",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v0.1.0"},
		},
		{
			name: "unknown channel, the agent's security report raises a warn",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.2.0", Update: agentStatus(func(u *protocol.UpdateStatus) {
				u.AvailableVersion, u.SecurityForced = "v1.4.1", true
			})},
			open: []protocol.Observation{openWarn},
			want: []want{critical("nas is on v1.2.0, security update v1.4.1 required")},
		},
		{
			name: "unknown channel, the agent's security report keeps an open critical as is",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.2.0", Update: agentStatus(func(u *protocol.UpdateStatus) {
				u.AvailableVersion, u.SecurityForced = "v1.4.1", true
			})},
			open: []protocol.Observation{openCritical},
			want: []want{critical(openCritical.Title)},
		},
		{
			name:  "unknown edge channel while stable is known",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.2.1-edge.5.gaaaaaaa"},
			feed:  feed(stable("v1.2.0")),
			open:  []protocol.Observation{openWarn},
			want:  []want{outdated(openWarn.Title)},
		},
		{
			name:  "unknown channel keeps both host updater issues",
			agent: fleet.AgentSnapshot{Name: "vps-1", AgentVersion: "v1.1.0", Update: hostUpdater("cloud", "v1.2.0", func(u *protocol.UpdateStatus) { u.State = protocol.UpdateStateIdle })},
			open:  []protocol.Observation{openUpdater, openWarn},
			want:  []want{outdated(openWarn.Title), {fleet.KeyUpdaterOutdated, protocol.SeverityWarn, openUpdater.Title}},
		},
		{
			name:  "unknown channel, the agent's up_to_date report clears a kept warn",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.0", Update: agentStatus()},
			open:  []protocol.Observation{openWarn},
		},
		{
			name: "unknown channel, up_to_date with a newer version known keeps the issue",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.2.0", Update: agentStatus(func(u *protocol.UpdateStatus) {
				u.AvailableVersion = "v1.4.0"
			})},
			open: []protocol.Observation{openWarn},
			want: []want{outdated(openWarn.Title)},
		},
		{
			name: "unknown channel, up_to_date with a security flag keeps the issue",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.2.0", Update: agentStatus(func(u *protocol.UpdateStatus) {
				u.SecurityForced = true
			})},
			open: []protocol.Observation{openCritical},
			want: []want{critical(openCritical.Title)},
		},
		{
			name: "unknown channel, another state keeps the issue",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.2.0", Update: agentStatus(func(u *protocol.UpdateStatus) {
				u.State, u.LastError = protocol.UpdateStateError, "feed_unreachable"
			})},
			open: []protocol.Observation{openWarn},
			want: []want{outdated(openWarn.Title)},
		},
		{
			name:  "unknown channel, no update status keeps the issue",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.0"},
			open:  []protocol.Observation{openWarn},
			want:  []want{outdated(openWarn.Title)},
		},
		{
			name:  "unknown channel, the service's up_to_date report clears only the service issue",
			agent: fleet.AgentSnapshot{Name: "vps-1", AgentVersion: "v1.1.0", Update: hostUpdater("cloud", "v1.4.0")},
			open:  []protocol.Observation{openUpdater, openWarn},
			want:  []want{{fleet.KeyUpdaterOutdated, protocol.SeverityWarn, openUpdater.Title}},
		},
		{
			name:  "host updater without a service version keeps the service issue",
			agent: fleet.AgentSnapshot{Name: "vps-1", AgentVersion: "v1.4.0", Update: hostUpdater("cloud", "")},
			feed:  feed(stable("v1.4.0")),
			open:  []protocol.Observation{openWarn},
			want:  []want{outdated(openWarn.Title)},
		},
		{
			name:  "host updater without a service version, unknown channel",
			agent: fleet.AgentSnapshot{Name: "vps-1", AgentVersion: "v1.4.0", Update: hostUpdater("cloud", "")},
			open:  []protocol.Observation{openWarn, openUpdater},
			want:  []want{outdated(openWarn.Title), {fleet.KeyUpdaterOutdated, protocol.SeverityWarn, openUpdater.Title}},
		},
		{
			name:  "host updater with an unparseable service version keeps the service issue",
			agent: fleet.AgentSnapshot{Name: "vps-1", AgentVersion: "v1.4.0", Update: hostUpdater("cloud", "1.2.0")},
			feed:  feed(stable("v1.4.0")),
			open:  []protocol.Observation{openWarn},
			want:  []want{outdated(openWarn.Title)},
		},
		{
			name:  "host updater with a dev service version keeps the service issue",
			agent: fleet.AgentSnapshot{Name: "vps-1", AgentVersion: "v1.4.0", Update: hostUpdater("relay", "dev")},
			feed:  feed(stable("v1.4.0")),
			open:  []protocol.Observation{openWarn},
			want:  []want{outdated(openWarn.Title)},
		},
		{
			name:  "host updater without a service version opens nothing",
			agent: fleet.AgentSnapshot{Name: "vps-1", AgentVersion: "v1.4.0", Update: hostUpdater("cloud", "")},
			feed:  feed(stable("v1.4.0")),
		},
		{
			name:     "unknown channel still judges the protocol",
			agent:    fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.2.0", ProtocolVersion: 2},
			open:     []protocol.Observation{openWarn, openProtocol},
			receiver: 2,
			want:     []want{outdated(openWarn.Title)},
		},
		{
			name:  "a known channel resolves an open issue",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.4.0"},
			feed:  feed(stable("v1.4.0")),
			open:  []protocol.Observation{openWarn},
		},
		{
			name:  "a known channel replaces an open issue",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.2.0"},
			feed:  feed(stable("v1.5.0")),
			open:  []protocol.Observation{openCritical},
			want:  []want{outdated("nas is on v1.2.0, current is v1.5.0")},
		},
		{
			name:  "a dev build resolves an open issue without a feed",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "dev"},
			open:  []protocol.Observation{openWarn},
		},
		{
			name:  "open issues under other keys resolve",
			agent: fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.2.0"},
			open:  []protocol.Observation{{StableKey: "version:update_failed", Severity: protocol.SeverityWarn, Title: "nas update failed"}},
		},

		// Names.
		{
			name: "blank name", agent: fleet.AgentSnapshot{Name: " \t", AgentVersion: "v1.0.0"}, feed: feed(stable("v1.4.0")),
			want: []want{outdated("Agent is on v1.0.0, current is v1.4.0")},
		},
		{
			name: "blank host updater name", agent: fleet.AgentSnapshot{Name: "\x00", AgentVersion: "v1.0.0", Update: hostUpdater("cloud", "v1.0.0")},
			feed: feed(stable("v1.4.0")),
			want: []want{
				outdated("Cloud is on v1.0.0, current is v1.4.0"),
				{fleet.KeyUpdaterOutdated, protocol.SeverityWarn, "Updater is on v1.0.0, current is v1.4.0"},
			},
		},
		{
			name: "control characters in the name", agent: fleet.AgentSnapshot{Name: "nas\x1b[31m\n", AgentVersion: "v1.0.0"}, feed: feed(stable("v1.4.0")),
			want: []want{outdated("nas[31m is on v1.0.0, current is v1.4.0")},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			receiver := tc.receiver
			if receiver == 0 {
				receiver = protocol.Version
			}
			got := fleet.Evaluate(tc.agent, standing(tc.open...), tc.feed, receiver)
			checkObservations(t, got)
			var gotWant []want
			for _, o := range got {
				gotWant = append(gotWant, want{o.StableKey, o.Severity, o.Title})
			}
			if !reflect.DeepEqual(gotWant, tc.want) {
				t.Fatalf("got %+v\nwant %+v", gotWant, tc.want)
			}
			if again := fleet.Evaluate(tc.agent, standing(tc.open...), tc.feed, receiver); !reflect.DeepEqual(again, got) {
				t.Fatalf("not deterministic:\n%+v\n%+v", got, again)
			}
		})
	}
}

// checkObservations checks the contract every result keeps: non-nil,
// sorted by key, unique keys, valid observations without route tags.
func checkObservations(t *testing.T, obs []protocol.Observation) {
	t.Helper()
	if obs == nil {
		t.Fatal("nil result; an all-clear snapshot needs []")
	}
	if !slices.IsSortedFunc(obs, func(a, b protocol.Observation) int { return strings.Compare(string(a.StableKey), string(b.StableKey)) }) {
		t.Fatalf("not sorted by stable key: %+v", obs)
	}
	snap := protocol.Snapshot{SourceID: protocol.VersionSourceID("ag_01"), ObservedAt: issued, Issues: obs}
	if err := snap.Validate(); err != nil {
		t.Fatalf("snapshot invalid: %v", err)
	}
	for _, o := range obs {
		if o.RouteTags != nil {
			t.Fatalf("%s: route tags %v, want nil", o.StableKey, o.RouteTags)
		}
	}
}

// TestEvaluateNoChurn: the weekly feed refresh re-signs the same release
// with a new serial and times; the issues must stay byte-identical, so
// reconciling them changes nothing and notifies no one.
func TestEvaluateNoChurn(t *testing.T) {
	agent := fleet.AgentSnapshot{Name: "vps-1", AgentVersion: "v1.1.0", ProtocolVersion: 1, Update: hostUpdater("cloud", "v1.2.0")}
	first := stable("v1.4.0", func(m *update.Manifest) { m.ReleaseNotesURL = "https://example.org/v1.4.0" })
	refreshed := updatetest.Manifest(update.ChannelStable, "v1.4.0", first.Serial+3, issued.Add(7*24*time.Hour))
	refreshed.ReleaseNotesURL = first.ReleaseNotesURL
	a := fleet.Evaluate(agent, nil, fleet.FeedSnapshot{Stable: first}, 2)
	b := fleet.Evaluate(agent, standing(a...), fleet.FeedSnapshot{Stable: refreshed}, 2)
	if len(a) != 3 {
		t.Fatalf("want 3 issues, got %+v", a)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("issues changed on a re-signed manifest:\n%+v\n%+v", a, b)
	}
	for _, o := range a {
		for _, s := range []string{o.Title, o.Detail} {
			if strings.Contains(s, "2026") {
				t.Errorf("%s: %q mentions a date", o.StableKey, s)
			}
		}
	}
	// Sorted: outdated, protocol_deprecated (no release notes), updater_outdated.
	if a[0].URL != "https://example.org/v1.4.0" || a[1].URL != "" || a[2].URL != "https://example.org/v1.4.0" {
		t.Errorf("URLs %q %q %q", a[0].URL, a[1].URL, a[2].URL)
	}
}

// TestEvaluateEscalates: a security release turns the warn into a critical
// under the same key, so the receiver updates the one issue in place, and
// installing it resolves the issue.
func TestEvaluateEscalates(t *testing.T) {
	agent := fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.2.0"}
	warn := fleet.Evaluate(agent, nil, fleet.FeedSnapshot{Stable: stable("v1.4.0")}, protocol.Version)
	crit := fleet.Evaluate(agent, standing(warn...), fleet.FeedSnapshot{Stable: stable("v1.4.1", securityForced)}, protocol.Version)
	if len(warn) != 1 || len(crit) != 1 || warn[0].StableKey != crit[0].StableKey ||
		warn[0].Severity != protocol.SeverityWarn || crit[0].Severity != protocol.SeverityCritical {
		t.Fatalf("warn %+v, critical %+v", warn, crit)
	}
	agent.AgentVersion = "v1.4.1"
	if got := fleet.Evaluate(agent, standing(crit...), fleet.FeedSnapshot{Stable: stable("v1.4.1", securityForced)}, protocol.Version); len(got) != 0 {
		t.Fatalf("after the update: %+v, want []", got)
	}
}

func TestEvaluateLongNameAndURL(t *testing.T) {
	agent := fleet.AgentSnapshot{Name: strings.Repeat("ä", 300), AgentVersion: "v1.0.0", ProtocolVersion: 1,
		Update: hostUpdater("cloud", "v1.0.0")}
	m := stable("v1.4.0", securityForced, func(m *update.Manifest) {
		m.ReleaseNotesURL = "https://example.org/" + strings.Repeat("n", protocol.MaxURLLen)
	})
	got := fleet.Evaluate(agent, nil, fleet.FeedSnapshot{Stable: m}, 2)
	checkObservations(t, got)
	if len(got) != 3 {
		t.Fatalf("want 3 issues, got %d", len(got))
	}
	for _, o := range got {
		if n := utf8.RuneCountInString(o.Title); n > protocol.MaxTitleLen {
			t.Errorf("%s: title has %d runes", o.StableKey, n)
		}
		if !strings.Contains(o.Title, "…") {
			t.Errorf("%s: title %q not cut", o.StableKey, o.Title)
		}
		if o.URL != "" {
			t.Errorf("%s: over-long release notes URL kept", o.StableKey)
		}
	}
}

func TestEvaluateDetails(t *testing.T) {
	cases := []struct {
		agent  fleet.AgentSnapshot
		m      update.Manifest
		detail string
	}{
		{fleet.AgentSnapshot{AgentVersion: "v1.1.0"}, stable("v1.4.0"),
			"Runs v1.1.0 on the stable channel, 3 minor versions behind v1.4.0."},
		{fleet.AgentSnapshot{AgentVersion: "v0.9.0"}, stable("v1.4.0"),
			"Runs v0.9.0 on the stable channel, a major version behind v1.4.0."},
		{fleet.AgentSnapshot{AgentVersion: "v1.9.0"}, stable("v3.0.0"),
			"Runs v1.9.0 on the stable channel, 2 major versions behind v3.0.0."},
		{fleet.AgentSnapshot{AgentVersion: "v1.4.1-edge.3.gaaaaaaa"}, edge("v1.6.1-edge.9.gbbbbbbb"),
			"Runs v1.4.1-edge.3.gaaaaaaa on the edge channel, 2 minor versions behind v1.6.1-edge.9.gbbbbbbb."},
		{fleet.AgentSnapshot{AgentVersion: "v1.3.0"}, stable("v1.4.0", minUpdateFrom("v1.3.1")),
			"Runs v1.3.0 on the stable channel; v1.4.0 updates automatically only from v1.3.1 or later, so update it manually."},
		{fleet.AgentSnapshot{AgentVersion: "v1.4.0"}, stable("v1.4.1", securityForced),
			"Runs v1.4.0 on the stable channel; v1.4.1 is a security release. Update now."},
	}
	for _, tc := range cases {
		got := fleet.Evaluate(tc.agent, nil, fleet.FeedSnapshot{Stable: tc.m, Edge: tc.m}, protocol.Version)
		if len(got) != 1 || got[0].Detail != tc.detail {
			t.Errorf("%s vs %s: %+v\nwant detail %q", tc.agent.AgentVersion, tc.m.Version, got, tc.detail)
		}
	}
	got := fleet.Evaluate(fleet.AgentSnapshot{AgentVersion: "v1.4.0", ProtocolVersion: 1}, nil, fleet.FeedSnapshot{}, 2)
	if want := "Receivers accept protocol v1 only during the deprecation window (ADR 0009); update the agent before support ends."; len(got) != 1 || got[0].Detail != want {
		t.Errorf("protocol detail: %+v", got)
	}
}

// TestEvaluateUnknownKeepsIssueExactly: with the channel unknown, the open
// issue comes back byte for byte (route tags and URL included), so the
// reconciler sees no change: nothing resolves, reopens or notifies.
func TestEvaluateUnknownKeepsIssueExactly(t *testing.T) {
	open := openWarn
	open.URL = "https://example.org/v1.4.0"
	open.RouteTags = []string{"ops"}
	agent := fleet.AgentSnapshot{Name: "renamed", AgentVersion: "v1.3.0", ProtocolVersion: 1}
	got := fleet.Evaluate(agent, standing(open), fleet.FeedSnapshot{}, 2)
	if len(got) != 2 || !reflect.DeepEqual(got[0], open) || got[1].StableKey != fleet.KeyProtocolDeprecated {
		t.Fatalf("got %+v, want the open issue unchanged plus the protocol issue", got)
	}
}

// TestEvaluateUnknownClearsOnAgentReport (review 2, P2-1): on an unknown
// channel the agent's own reports both open and clear its issue. A
// critical opened from a pending security release clears once the agent
// reports the installed release up_to_date.
func TestEvaluateUnknownClearsOnAgentReport(t *testing.T) {
	agent := fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.2.0", Update: agentStatus(func(u *protocol.UpdateStatus) {
		u.State, u.AvailableVersion, u.SecurityForced = protocol.UpdateStateAvailable, "v1.2.1", true
	})}
	open := fleet.Evaluate(agent, nil, fleet.FeedSnapshot{}, protocol.Version)
	if len(open) != 1 || open[0].Severity != protocol.SeverityCritical || open[0].Title != "nas is on v1.2.0, security update v1.2.1 required" {
		t.Fatalf("security report: %+v", open)
	}
	// The agent installs it; before its next check it still reports the
	// pending release, so the issue stays.
	agent.AgentVersion = "v1.2.1"
	if got := fleet.Evaluate(agent, standing(open...), fleet.FeedSnapshot{}, protocol.Version); !reflect.DeepEqual(got, open) {
		t.Fatalf("installed, not yet checked: %+v, want the critical kept", got)
	}
	agent.Update = agentStatus() // up_to_date, nothing newer, no security flag
	if got := fleet.Evaluate(agent, standing(open...), fleet.FeedSnapshot{}, protocol.Version); len(got) != 0 {
		t.Fatalf("up_to_date: %+v, want []", got)
	}
}

// Resolved issues in the store's list are not carried over.
func TestEvaluateIgnoresResolvedIssues(t *testing.T) {
	open := standing(openWarn)
	open[0].Status = protocol.StatusResolved
	if got := fleet.Evaluate(fleet.AgentSnapshot{Name: "nas", AgentVersion: "v1.2.0"}, open, fleet.FeedSnapshot{}, protocol.Version); len(got) != 0 {
		t.Fatalf("got %+v, want []", got)
	}
}
