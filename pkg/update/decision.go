package update

import "fmt"

// Policy is how a client acts on a newer release. Policy "off" is not a
// Policy: the caller then does not check at all.
type Policy string

const (
	// PolicyAuto installs new releases within the same major version and
	// only notifies about a new major.
	PolicyAuto Policy = "auto"
	// PolicyNotify only notifies.
	PolicyNotify Policy = "notify"
)

// Action is what Evaluate tells the caller to do.
type Action string

const (
	// ActionNone: nothing to do (no newer release, or a dev build).
	ActionNone Action = "none"
	// ActionUpdate: install the release.
	ActionUpdate Action = "update"
	// ActionNotify: tell the operator a newer release exists.
	ActionNotify Action = "notify"
	// ActionBlocked: the running version is older than the release's
	// min_update_from; it needs a manual update.
	ActionBlocked Action = "blocked"
)

// Decision is the result of Evaluate.
type Decision struct {
	Action Action
	// Current and Target are the running and the manifest's version.
	Current, Target string
	// Major is set when Target has a higher major version than Current.
	Major bool
	// SecurityForced is the manifest's security_forced flag. Callers skip a
	// maintenance window for it and raise the notification to critical; it
	// never turns a notify into an update.
	SecurityForced bool
	// Reason explains the action in one sentence, for logs.
	Reason string
}

// Evaluate decides what a client running version current does with a
// verified manifest under policy p (ADR 0009 decision table):
//
//   - current "dev" (local build): none;
//   - current >= the manifest version: none (never a downgrade);
//   - current < min_update_from: blocked;
//   - a higher major (0.x minors count as major 0): notify, under every
//     policy;
//   - otherwise auto: update; notify: notify.
//
// An unknown policy is an error; a current that is neither "dev" nor a
// valid version matches ErrInvalidVersion; an invalid manifest version or
// min_update_from matches ErrInvalidManifest.
func Evaluate(current string, m Manifest, p Policy) (Decision, error) {
	if p != PolicyAuto && p != PolicyNotify {
		return Decision{}, fmt.Errorf("update: unknown policy %q", p)
	}
	d := Decision{Current: current, Target: m.Version, SecurityForced: m.SecurityForced}
	if current == "dev" {
		d.Action, d.Reason = ActionNone, "development build is never replaced"
		return d, nil
	}
	cur, err := ParseVersion(current)
	if err != nil {
		return Decision{}, fmt.Errorf("update: current version: %w", err)
	}
	target, err := ParseVersion(m.Version)
	if err != nil {
		return Decision{}, manifestErr("version", "%v", err)
	}
	if cur.Compare(target) >= 0 {
		d.Action, d.Reason = ActionNone, fmt.Sprintf("%s is not newer than the running %s", m.Version, current)
		return d, nil
	}
	d.Major = target.Major() > cur.Major()
	if m.MinUpdateFrom != "" {
		min, err := ParseVersion(m.MinUpdateFrom)
		if err != nil {
			return Decision{}, manifestErr("min_update_from", "%v", err)
		}
		if cur.Compare(min) < 0 {
			d.Action, d.Reason = ActionBlocked, fmt.Sprintf("%s needs at least %s to update; update manually", m.Version, m.MinUpdateFrom)
			return d, nil
		}
	}
	switch {
	case d.Major:
		d.Action, d.Reason = ActionNotify, fmt.Sprintf("%s is a new major version; update manually", m.Version)
	case p == PolicyAuto:
		d.Action, d.Reason = ActionUpdate, fmt.Sprintf("update %s to %s", current, m.Version)
	default:
		d.Action, d.Reason = ActionNotify, fmt.Sprintf("%s is available (policy notify)", m.Version)
	}
	return d, nil
}
