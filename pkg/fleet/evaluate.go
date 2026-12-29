// Package fleet tells a receiver (cloud or relay) which of its agents run
// an outdated release (#115). It has two parts that share nothing but the
// FeedSnapshot type:
//
//   - FeedCache keeps the latest verified manifest of each release channel
//     in memory, fetched through public/pkg/update with the keys compiled
//     into the binary, and never blocks its readers;
//   - Evaluate is a pure function from one agent's last heartbeat, the
//     issues open in its version source and a FeedSnapshot to the complete
//     snapshot the receiver reconciles into protocol.VersionSourceID(agentID).
//
// Both receivers import it from public/, so neither needs the other.
//
// Known limitation: the feed has no security floor. A manifest describes
// only the newest release of its channel, so once a normal release
// supersedes a security release, an agent still older than the security
// release is judged by the normal rules (for example quiet one minor
// behind) and its critical issue drops to warn or resolves. The agent's own
// self-update has the same blind spot; a future security_floor manifest
// field would close it.
package fleet

import (
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
	"github.com/zeroaggro/zeroaggro/pkg/update"
)

// The stable keys of the issues Evaluate reports. A source holds at most
// one issue per key; a key's severity rises from warn to critical when a
// security release appears, which updates the issue in place.
const (
	// KeyOutdated: the agent (or, for a host updater, the service it
	// manages) runs an outdated release.
	KeyOutdated protocol.StableKey = "version:outdated"
	// KeyUpdaterOutdated: a host updater's own binary is outdated.
	KeyUpdaterOutdated protocol.StableKey = "version:updater_outdated"
	// KeyProtocolDeprecated: the agent speaks an older wire protocol that
	// receivers accept only during the deprecation window (ADR 0009).
	KeyProtocolDeprecated protocol.StableKey = "version:protocol_deprecated"
	// KeyProtocolRefused: the receiver refused the agent's latest contact
	// with 426 upgrade_required (AgentSnapshot.Refusal, ADR 0002 §8). Always
	// critical; it stands in for the Dead-Man's-Switch, which the receiver
	// pauses for a refused agent.
	KeyProtocolRefused protocol.StableKey = "version:protocol_refused"
)

// devVersion is what a build without release version stamping reports.
const devVersion = "dev"

// errUnknownVersion marks a target version that is empty or "dev".
var errUnknownVersion = errors.New("fleet: version not known")

// AgentSnapshot is what a receiver knows about one agent from its last
// heartbeat.
type AgentSnapshot struct {
	// Name is the agent's display name, used in issue titles. Untrusted
	// text: Evaluate sanitises it.
	Name string
	// Relay marks a home relay that reports to the receiver like an agent
	// (issue #150). It is judged by the same rules, because one release
	// feed covers every component; only the wording of its issues differs.
	Relay bool
	// AgentVersion is Heartbeat.AgentVersion: the agent's version, or for
	// a host updater (Update.Component set) the updater binary's version.
	AgentVersion string
	// ProtocolVersion is the Batch.Version of the last heartbeat; 0 when
	// unknown.
	ProtocolVersion int
	// Update is Heartbeat.Update; nil from agents that predate it.
	Update *protocol.UpdateStatus
	// Refusal is set while the agent's latest contact with this receiver
	// was a batch it refused with 426 upgrade_required (an authenticated
	// request; ADR 0002 §8); nil once a batch is accepted again. The other
	// fields still describe the last accepted heartbeat.
	Refusal *Refusal
}

// Refusal is a receiver's record of refusing an agent's protocol version.
type Refusal struct {
	// ProtocolVersion is the refused batch version (protocol.RefusedVersion),
	// MinProtocol the oldest version the receiver accepts; both >= 1, and
	// ProtocolVersion < MinProtocol.
	ProtocolVersion, MinProtocol int
}

// Evaluate returns the complete set of version issues of agent: the value
// the receiver reconciles into the agent's version source, always and
// unchanged. open must be the source's standing issues exactly as the
// store returns them (reconciler.Store.Standing; any order, nil when there
// are none; resolved ones are ignored), because a version Evaluate cannot
// judge keeps its issue from open. receiverProtocol is the wire protocol
// version the receiver speaks (protocol.Version in production).
//
// Concurrency (decision 7): reading open, calling Evaluate and reconciling
// the result must run under the same per-source serialisation that
// reconciler.Process requires (the relay's per-scope mutex, the cloud's row
// or advisory lock, or one store transaction). Otherwise a concurrent round
// (a heartbeat and an OnChange re-evaluation) can carry a stale issue back,
// which resolves and then reopens it.
//
// Evaluate is pure and deterministic: the result is non-nil and sorted by
// StableKey, and titles and details depend only on versions, channels and
// the agent name (never on the time), so reconciling the same inputs again
// changes nothing and notifies no one. Every new observation passes
// Validate, with RouteTags nil for the caller to set; a carried-over issue
// keeps its stored severity, title, detail, URL and route tags.
//
// Rules, for each version it checks (the agent's own; for a host updater the
// managed service's, Update.CurrentVersion, under KeyOutdated and the
// updater binary's, AgentVersion, under KeyUpdaterOutdated):
//
//   - an empty, "dev" or unparseable version has no issue, except a host
//     updater's managed-service version: then the service's version is not
//     known, and its issue in open is kept as it is;
//   - the channel is Update.Channel when set, else edge for an edge build
//     (-edge.<height>.g<sha7>), else stable;
//   - when feed holds a manifest of that channel (verified and unexpired),
//     the version is judged: older than the manifest's version is critical
//     when the manifest is security_forced, and warn when it is a major
//     version behind, more than one minor version behind, or older than
//     min_update_from (it cannot update itself). One minor behind, or the
//     same minor (also on edge), has no issue;
//   - otherwise the channel is unknown (before the first fetch, after the
//     manifest expired, or in a build without trusted keys; decision 7 of
//     #115): the feed never opens or resolves the version's issue, so the
//     issue in open is kept exactly as it is. Only the reporting agent's own
//     verified evidence changes it (never for the updater binary, which has
//     no status): a pending security release (Update.SecurityForced with a
//     newer AvailableVersion) raises it to critical or opens it as critical,
//     and a report of being current (Update.State up_to_date with no
//     AvailableVersion and no SecurityForced, which the agent sends only
//     after its own verified feed check) clears it.
//
// Independent of the feed, a ProtocolVersion below receiverProtocol is a
// warn under KeyProtocolDeprecated; it is always judged. A Refusal is a
// critical under KeyProtocolRefused, naming the refused protocol and the
// receiver's minimum, and replaces that warn; the feed never affects it,
// and it clears with the Refusal. Issues in open under any other key are
// dropped (resolved).
//
// Failed or rolled-back updates are not reported here: the agent's update
// collector and the host updater raise those on their own sources.
func Evaluate(agent AgentSnapshot, open []protocol.Issue, feed FeedSnapshot, receiverProtocol int) []protocol.Observation {
	out := []protocol.Observation{}
	u := agent.Update
	// who names the binary that speaks the protocol in its issue.
	who, whoFallback, binary := agent.Name, "Agent", "agent"
	if agent.Relay {
		whoFallback, binary = "Relay", "relay"
	}
	if u != nil && u.Component != "" {
		// The updater updates itself from the channel it updates the
		// service from (ADR 0010), so both follow u.Channel.
		comp := componentName(u.Component)
		service := target{key: KeyOutdated, subject: qualified(comp, agent.Name), fallback: comp,
			version: u.CurrentVersion, channel: u.Channel, status: u, keepUnknownVersion: true}
		updater := target{key: KeyUpdaterOutdated, subject: qualified("Updater", agent.Name), fallback: "Updater",
			version: agent.AgentVersion, channel: u.Channel}
		out = appendIssue(out, service.evaluate(feed, open))
		out = appendIssue(out, updater.evaluate(feed, open))
		who, whoFallback, binary = qualified("Updater", agent.Name), "Updater", "updater"
	} else {
		self := target{key: KeyOutdated, subject: agent.Name, fallback: whoFallback, version: agent.AgentVersion}
		if u != nil {
			self.channel, self.status = u.Channel, u
		}
		out = appendIssue(out, self.evaluate(feed, open))
	}
	if r := agent.Refusal; r != nil {
		out = append(out, protocol.Observation{
			StableKey: KeyProtocolRefused,
			Severity:  protocol.SeverityCritical,
			Title: protocol.TitleWithSuffix(who,
				" uses protocol v"+strconv.Itoa(r.ProtocolVersion)+", this receiver needs v"+strconv.Itoa(r.MinProtocol)+" or later", whoFallback),
			Detail: "The receiver refuses its batches with 426 upgrade_required (protocol v" + strconv.Itoa(r.ProtocolVersion) +
				", oldest accepted v" + strconv.Itoa(r.MinProtocol) + "), so it keeps none of its data and does not page its Dead-Man's-Switch. " +
				"Update the " + binary + ".",
		})
	} else if p := agent.ProtocolVersion; p > 0 && p < receiverProtocol {
		out = append(out, protocol.Observation{
			StableKey: KeyProtocolDeprecated,
			Severity:  protocol.SeverityWarn,
			Title: protocol.TitleWithSuffix(who,
				" uses deprecated protocol v"+strconv.Itoa(p)+", current is v"+strconv.Itoa(receiverProtocol), whoFallback),
			Detail: "Receivers accept protocol v" + strconv.Itoa(p) +
				" only during the deprecation window (ADR 0009); update the " + binary + " before support ends.",
		})
	}
	slices.SortFunc(out, func(a, b protocol.Observation) int { return strings.Compare(string(a.StableKey), string(b.StableKey)) })
	return out
}

func appendIssue(out []protocol.Observation, o *protocol.Observation) []protocol.Observation {
	if o == nil {
		return out
	}
	return append(out, *o)
}

// target is one version Evaluate checks.
type target struct {
	key protocol.StableKey
	// subject names what runs the version in the title; fallback replaces
	// it when it is blank after sanitising.
	subject, fallback string
	version           string
	// channel is the reported channel, empty when unknown.
	channel protocol.UpdateChannel
	// status is the update status whose State, AvailableVersion and
	// SecurityForced describe this version, nil when none does (the updater
	// binary).
	status *protocol.UpdateStatus
	// keepUnknownVersion keeps the open issue when version is empty or
	// does not parse (a host updater run that failed before it read the
	// service's version), instead of resolving it.
	keepUnknownVersion bool
}

func (t target) evaluate(feed FeedSnapshot, open []protocol.Issue) *protocol.Observation {
	var cur update.Version
	err := errUnknownVersion
	if t.version != "" && t.version != devVersion {
		cur, err = update.ParseVersion(t.version)
	}
	if err != nil {
		if t.keepUnknownVersion {
			return openIssue(open, t.key)
		}
		return nil
	}
	channel := channelOf(cur, t.channel)
	m, ok := feed.Manifest(channel)
	if !ok {
		kept := openIssue(open, t.key)
		if t.status != nil && reportsCurrent(*t.status) {
			kept = nil
		}
		return keepOrRaise(kept, t.agentReportedSecurity(cur, channel))
	}
	latest, err := update.ParseVersion(m.Version) // verified manifests always parse
	if err != nil || cur.Compare(latest) >= 0 {
		return nil
	}
	notes := releaseNotesURL(m.ReleaseNotesURL)
	if m.SecurityForced {
		return t.security(cur, latest, channel, notes)
	}
	runs := "Runs " + cur.String() + " on the " + string(channel) + " channel"
	var detail string
	switch {
	case latest.Major() == cur.Major()+1:
		detail = runs + ", a major version behind " + latest.String() + "."
	case latest.Major() > cur.Major():
		detail = runs + ", " + strconv.FormatUint(latest.Major()-cur.Major(), 10) + " major versions behind " + latest.String() + "."
	case latest.Minor() > cur.Minor()+1:
		detail = runs + ", " + strconv.FormatUint(latest.Minor()-cur.Minor(), 10) + " minor versions behind " + latest.String() + "."
	case m.MinUpdateFrom != "" && olderThan(cur, m.MinUpdateFrom):
		detail = runs + "; " + latest.String() + " updates automatically only from " + m.MinUpdateFrom + " or later, so update it manually."
	default:
		return nil
	}
	return &protocol.Observation{
		StableKey: t.key,
		Severity:  protocol.SeverityWarn,
		Title:     protocol.TitleWithSuffix(t.subject, " is on "+cur.String()+", current is "+latest.String(), t.fallback),
		Detail:    detail,
		URL:       notes,
	}
}

// keepOrRaise is the rule for an unknown channel: the open issue stays as it
// is unless reported has a higher severity; with no open issue, reported
// (possibly nil) stands.
func keepOrRaise(open, reported *protocol.Observation) *protocol.Observation {
	if open == nil || reported != nil && reported.Severity.Rank() > open.Severity.Rank() {
		return reported
	}
	return open
}

// reportsCurrent reports whether s is the agent's verified evidence that
// it runs the newest release of its channel: up_to_date, with nothing newer
// known and no pending security release.
func reportsCurrent(s protocol.UpdateStatus) bool {
	return s.State == protocol.UpdateStateUpToDate && s.AvailableVersion == "" && !s.SecurityForced
}

// openIssue returns the open issue under key in open as an observation,
// with its stored content, or nil.
func openIssue(open []protocol.Issue, key protocol.StableKey) *protocol.Observation {
	for _, is := range open {
		if is.StableKey == key && is.Status == protocol.StatusOpen {
			return &protocol.Observation{
				StableKey: is.StableKey,
				Severity:  is.Severity,
				Title:     is.Title,
				Detail:    is.Detail,
				URL:       is.URL,
				RouteTags: is.RouteTags,
			}
		}
	}
	return nil
}

// agentReportedSecurity is the rule without a manifest: the agent's own
// report of a pending security release.
func (t target) agentReportedSecurity(cur update.Version, channel update.Channel) *protocol.Observation {
	s := t.status
	if s == nil || !s.SecurityForced || s.AvailableVersion == "" {
		return nil
	}
	avail, err := update.ParseVersion(s.AvailableVersion)
	if err != nil || cur.Compare(avail) >= 0 {
		return nil
	}
	return t.security(cur, avail, channel, "")
}

func (t target) security(cur, latest update.Version, channel update.Channel, notes string) *protocol.Observation {
	return &protocol.Observation{
		StableKey: t.key,
		Severity:  protocol.SeverityCritical,
		Title:     protocol.TitleWithSuffix(t.subject, " is on "+cur.String()+", security update "+latest.String()+" required", t.fallback),
		Detail:    "Runs " + cur.String() + " on the " + string(channel) + " channel; " + latest.String() + " is a security release. Update now.",
		URL:       notes,
	}
}

// channelOf is the channel a version follows: the reported one, else edge
// for an edge build, else stable.
func channelOf(v update.Version, reported protocol.UpdateChannel) update.Channel {
	if reported.Valid() {
		return update.Channel(reported)
	}
	if v.IsEdge() {
		return update.ChannelEdge
	}
	return update.ChannelStable
}

func olderThan(v update.Version, min string) bool {
	m, err := update.ParseVersion(min)
	return err == nil && v.Compare(m) < 0
}

// releaseNotesURL returns u when it fits an observation's URL rules, else
// "" (a verified manifest's URL is https but may be longer than MaxURLLen).
func releaseNotesURL(u string) string {
	o := protocol.Observation{StableKey: KeyOutdated, Severity: protocol.SeverityWarn, Title: "x", URL: u}
	if u == "" || o.Validate() != nil {
		return ""
	}
	return u
}

// qualified is "<what> (<name>)" with name sanitised, or just what when the
// name is blank.
func qualified(what, name string) string {
	if clean := protocol.TitleWithSuffix(name, "", ""); clean != "" {
		return what + " (" + clean + ")"
	}
	return what
}

// componentName capitalises a host updater's component code ("cloud" →
// "Cloud") for titles; the code is [a-z0-9_] on the wire.
// Callers pass a non-empty code.
func componentName(c string) string {
	return strings.ToUpper(c[:1]) + c[1:]
}
