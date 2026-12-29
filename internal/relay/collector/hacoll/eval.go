package hacoll

import (
	"cmp"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// The evaluation is pure: it turns what one Collect read from Home
// Assistant (a snapshot), the previous state and the time into the issue
// set and the next state, without I/O, so it can be tested with tables.

// Template placeholders of rules.
const (
	phEntityID    = "entity_id"
	phDomain      = "domain"
	phName        = "name"
	phState       = "state"
	phUnit        = "unit"
	phDeviceClass = "device_class"
	phArea        = "area"
	phAreaID      = "area_id"
	phLabels      = "labels"
	phSince       = "since"
	phRule        = "rule"
)

var placeholders = []string{phEntityID, phDomain, phName, phState, phUnit, phDeviceClass, phArea, phAreaID, phLabels, phSince, phRule}

func isPlaceholder(name string) bool { return slices.Contains(placeholders, name) }

// Overflow issue (see evaluate).
const (
	overflowKey    = "overflow"
	overflowTitle  = "Home Assistant: too many issues, some omitted"
	overflowDetail = "More Home Assistant issues match than one snapshot can hold. " +
		"The most severe are shown; fix or exclude some entities to see the rest."
)

// snapshot is what one Collect read from Home Assistant. A nil part was not
// requested (see needs).
type snapshot struct {
	states   []haState
	registry *registry
	repairs  []haRepair
}

// registry is the entity, device, area and label registries, indexed. areas
// and labels are nil when not requested.
type registry struct {
	entities map[string]haEntity
	devices  map[string]haDevice
	areas    map[string]string // area_id → name
	labels   map[string]string // label_id → name
}

func newRegistry(ents []haEntity, devs []haDevice, areas []haArea, labels []haLabel, withAreas, withLabels bool) *registry {
	r := &registry{entities: make(map[string]haEntity, len(ents)), devices: make(map[string]haDevice, len(devs))}
	for _, e := range ents {
		r.entities[string(e.EntityID)] = e
	}
	for _, d := range devs {
		r.devices[string(d.ID)] = d
	}
	if withAreas {
		r.areas = make(map[string]string, len(areas))
		for _, a := range areas {
			r.areas[string(a.AreaID)] = string(a.Name)
		}
	}
	if withLabels {
		r.labels = make(map[string]string, len(labels))
		for _, l := range labels {
			r.labels[string(l.LabelID)] = string(l.Name)
		}
	}
	return r
}

// entity is one entity as the rules see it.
type entity struct {
	id, domain, state    string
	name, unit, devClass string
	installed, latest    string
	lastChanged          time.Time // zero if unknown
	areaID, areaName     string
	labelIDs, labelNames []string
}

// resolve builds the entity view of st. ok is false for entities to skip
// (no valid ID, or disabled in the registry).
func resolve(st haState, reg *registry) (e entity, ok bool) {
	id := string(st.EntityID)
	domain, _, found := strings.Cut(id, ".")
	if !found || domain == "" {
		return e, false
	}
	e = entity{
		id: id, domain: domain, state: string(st.State),
		name: string(st.Attributes.FriendlyName), unit: string(st.Attributes.Unit), devClass: string(st.Attributes.DeviceClass),
		installed: string(st.Attributes.InstalledVersion), latest: string(st.Attributes.LatestVersion),
	}
	if strings.TrimSpace(e.name) == "" {
		e.name = id
	}
	if t, err := time.Parse(time.RFC3339Nano, string(st.LastChanged)); err == nil {
		e.lastChanged = t.UTC()
	}
	if reg == nil {
		return e, true
	}
	re, inReg := reg.entities[id]
	if inReg && re.DisabledBy != "" {
		return e, false
	}
	var dev haDevice
	if inReg && re.DeviceID != "" {
		dev = reg.devices[string(re.DeviceID)]
	}
	e.areaID = string(re.AreaID)
	if e.areaID == "" {
		e.areaID = string(dev.AreaID)
	}
	if e.areaID != "" && reg.areas != nil {
		e.areaName = reg.areas[e.areaID]
	}
	ids := append(slices.Clone(re.Labels), dev.Labels...)
	slices.Sort(ids)
	e.labelIDs = slices.Compact(ids)
	if reg.labels != nil {
		for _, l := range e.labelIDs {
			n := reg.labels[l]
			if n == "" {
				n = l
			}
			e.labelNames = append(e.labelNames, n)
		}
	}
	return e, true
}

// matcher selects entities; see MatchConfig. All entries are lowercase.
type matcher struct {
	entityID, domain, deviceClass, area, label []string
}

func (m matcher) empty() bool {
	return len(m.entityID)+len(m.domain)+len(m.deviceClass)+len(m.area)+len(m.label) == 0
}

// fields returns the per-field tests of e: nil for an empty field.
func (m matcher) fields(e *entity) []func() bool {
	var out []func() bool
	if len(m.entityID) > 0 {
		id := strings.ToLower(e.id)
		out = append(out, func() bool {
			return slices.ContainsFunc(m.entityID, func(g string) bool { ok, _ := path.Match(g, id); return ok })
		})
	}
	if len(m.domain) > 0 {
		d := strings.ToLower(e.domain)
		out = append(out, func() bool { return slices.Contains(m.domain, d) })
	}
	if len(m.deviceClass) > 0 {
		dc := strings.ToLower(e.devClass)
		out = append(out, func() bool { return dc != "" && slices.Contains(m.deviceClass, dc) })
	}
	if len(m.area) > 0 {
		out = append(out, func() bool { return idOrName(m.area, e.areaID, e.areaName) })
	}
	if len(m.label) > 0 {
		out = append(out, func() bool {
			for i, l := range e.labelIDs {
				n := ""
				if i < len(e.labelNames) {
					n = e.labelNames[i]
				}
				if idOrName(m.label, l, n) {
					return true
				}
			}
			return false
		})
	}
	return out
}

func idOrName(list []string, id, name string) bool {
	id, name = strings.ToLower(id), strings.ToLower(name)
	return slices.ContainsFunc(list, func(v string) bool { return (id != "" && v == id) || (name != "" && v == name) })
}

// all: every non-empty field matches (an empty matcher matches all).
func (m matcher) all(e *entity) bool {
	for _, f := range m.fields(e) {
		if !f() {
			return false
		}
	}
	return true
}

// any: some non-empty field matches (an empty matcher matches nothing).
func (m matcher) any(e *entity) bool {
	return slices.ContainsFunc(m.fields(e), func(f func() bool) bool { return f() })
}

// condition is states, or one numeric bound.
type condition struct {
	states       []string
	below, above *float64
}

// pureStates: the condition only looks at the state string, so Home
// Assistant's last_changed tells when it started to hold.
func (c condition) pureStates() bool { return len(c.states) > 0 }

func (c condition) match(state string) bool {
	if c.pureStates() {
		return slices.Contains(c.states, state)
	}
	v, err := strconv.ParseFloat(state, 64)
	if err != nil || !finite(v) {
		return false
	}
	if c.below != nil {
		return v < *c.below
	}
	return c.above != nil && v > *c.above
}

// describe is the stable "Condition:" text of a numeric condition.
func (c condition) describe(unit string) string {
	var s string
	switch {
	case c.below != nil:
		s = "below " + strconv.FormatFloat(*c.below, 'g', -1, 64)
	case c.above != nil:
		s = "above " + strconv.FormatFloat(*c.above, 'g', -1, 64)
	}
	if unit != "" {
		s += " " + unit
	}
	return s
}

// alternative is one way an entity matches a rule: selector, required unit
// (presets only) and condition.
type alternative struct {
	sel  matcher
	unit string
	cond condition
}

// entityRule is a user rule or an entity preset.
type entityRule struct {
	name      string
	keyPrefix string // "rule:<name>:" or "preset:<name>:"
	preset    string // preset name, "" for a user rule
	alts      []alternative
	exclude   matcher
	severity  protocol.Severity
	forDur    time.Duration
	title     collector.Template
	detail    collector.Template // empty: the default detail
	routeTags []string           // nil: the collector's
}

// uses reports whether the rule needs area or label data.
func (r *entityRule) uses() (areas, labels bool) {
	areas = len(r.exclude.area) > 0 || r.title.Uses(phArea) || r.title.Uses(phAreaID) || r.detail.Uses(phArea) || r.detail.Uses(phAreaID)
	labels = len(r.exclude.label) > 0 || r.title.Uses(phLabels) || r.detail.Uses(phLabels)
	for _, a := range r.alts {
		areas = areas || len(a.sel.area) > 0
		labels = labels || len(a.sel.label) > 0
	}
	return areas, labels
}

// match returns the first alternative e matches, or nil.
func (r *entityRule) match(e *entity) *alternative {
	if r.exclude.any(e) {
		return nil
	}
	for i := range r.alts {
		a := &r.alts[i]
		if a.sel.all(e) && (a.unit == "" || e.unit == a.unit) && a.cond.match(e.state) {
			return a
		}
	}
	return nil
}

// selects returns the first alternative whose selector picks e, ignoring
// the condition and the unit (both say nothing while e has no reading), or
// nil when e is excluded or not selected.
func (r *entityRule) selects(e *entity) *alternative {
	if r.exclude.any(e) {
		return nil
	}
	for i := range r.alts {
		if r.alts[i].sel.all(e) {
			return &r.alts[i]
		}
	}
	return nil
}

// Home Assistant's states for "no reading".
const (
	stateUnavailable = "unavailable"
	stateUnknown     = "unknown"
)

func noReading(state string) bool { return state == stateUnavailable || state == stateUnknown }

// watchesNoReading reports whether a condition of r matches "unavailable"
// or "unknown" itself (the unavailable preset): for r those states are a
// reading, so its keys are never held. An entity that goes from
// "unavailable" to "unknown" clears such an issue at once.
func (r *entityRule) watchesNoReading() bool {
	for _, a := range r.alts {
		if slices.ContainsFunc(a.cond.states, noReading) {
			return true
		}
	}
	return false
}

// entityIDRe is a valid Home Assistant entity ID (<domain>.<object_id>).
// Only such IDs are traced back from a stable key (see holdMissing).
var entityIDRe = regexp.MustCompile(`^[a-z0-9_]+\.[a-z0-9_]+$`)

// MinHold is the shortest time a key without a reading is held; a key is
// held for at most max(MinHold, 2×for_sec), so the issue of an entity that
// was removed from Home Assistant does not stay forever.
const MinHold = 24 * time.Hour

func maxHold(forDur time.Duration) time.Duration { return max(MinHold, 2*forDur) }

// repairsPreset is the compiled repairs preset.
type repairsPreset struct {
	includeIgnored bool
	severity       protocol.Severity // "" = mapped from Home Assistant's
	forDur         time.Duration
	excludeDomains []string
	excludeIssues  []issueGlob
	routeTags      []string
}

type issueGlob struct{ domain, issue string }

func (rp *repairsPreset) skip(r haRepair) bool {
	if r.Active != nil && !*r.Active {
		return true
	}
	if !rp.includeIgnored && (r.Ignored || r.DismissedVersion != "") {
		return true
	}
	dom, id := strings.ToLower(string(r.Domain)), string(r.IssueID)
	if slices.Contains(rp.excludeDomains, dom) {
		return true
	}
	return slices.ContainsFunc(rp.excludeIssues, func(g issueGlob) bool {
		d, _ := path.Match(g.domain, string(r.Domain))
		i, _ := path.Match(g.issue, id)
		return d && i
	})
}

func (rp *repairsPreset) severityOf(r haRepair) protocol.Severity {
	if rp.severity != "" {
		return rp.severity
	}
	switch r.Severity {
	case "critical":
		return protocol.SeverityCritical
	case "error", "warning":
		return protocol.SeverityWarn
	}
	return protocol.SeverityInfo
}

// evalResult is the outcome of evaluate.
type evalResult struct {
	issues []protocol.Observation
	state  *state
	// total and omitted are set when the candidates overflowed the
	// snapshot limit.
	total, omitted int
}

// evaluate computes the issue set and the next state. now must be UTC and
// whole seconds. routeTags are the collector's default route tags.
//
// Every matching key keeps the start time it had in prev ("since"; the
// first match takes last_changed for a pure state condition, created for a
// repair, else now); for_sec counts from it.
//
// No reading is not "cleared": when an entity is unavailable or unknown
// (and the condition does not match that state itself), or is missing from
// get_states, a key that is in prev and whose rule still selects the
// entity is held: its since stays, and if it was due when the hold began
// it is still reported (rendered from what Home Assistant shows now, so
// the default detail of a state rule may say "State: unavailable"). A
// held key that was not due keeps waiting with its since. A key is held for
// at most maxHold, then dropped.
func evaluate(s *Settings, snap *snapshot, prev *state, now time.Time, routeTags []string) evalResult {
	next := newState()
	var cands []protocol.Observation
	seen := map[protocol.StableKey]bool{}
	add := func(o protocol.Observation) {
		if !seen[o.StableKey] {
			seen[o.StableKey] = true
			cands = append(cands, o)
		}
	}
	// track records when key started to hold and says whether the issue
	// is due. init is the start to assume for a new key.
	track := func(key string, forDur time.Duration, init time.Time) (since time.Time, due bool) {
		since, ok := prev.since(key)
		if !ok || since.After(now) {
			since = now
			if !init.IsZero() && !init.After(now) {
				since = init.Truncate(time.Second)
			}
		} else if held, ok := prev.heldSince(key); ok && !held.After(now) && !since.After(held) && held.Sub(since) < forDur {
			// The reading is back after a hold that started before the
			// issue was due: the held time does not count towards for_sec
			// (the hold neither resets nor advances the timer).
			since = since.Add(now.Sub(held))
		}
		next.Since[key] = formatStateTime(since)
		return since, now.Sub(since) >= forDur
	}
	tags := func(own []string) []string {
		if own != nil {
			return slices.Clone(own)
		}
		return slices.Clone(routeTags)
	}
	// hold keeps key of rule r while e has no reading (see above).
	hold := func(r *entityRule, e *entity, a *alternative, key string) {
		if r.watchesNoReading() {
			return
		}
		since, ok := prev.since(key)
		if _, done := next.Since[key]; !ok || done {
			return
		}
		held, ok := prev.heldSince(key)
		if !ok || held.After(now) {
			held = now
		}
		if now.Sub(held) > maxHold(r.forDur) {
			return
		}
		next.Since[key] = formatStateTime(since)
		next.Held[key] = formatStateTime(held)
		if held.Sub(since) >= r.forDur {
			add(r.observation(e, a, key, since, tags(r.routeTags)))
		}
	}

	present := make(map[string]bool, len(snap.states))
	for _, st := range snap.states {
		if !entityIDRe.MatchString(string(st.EntityID)) {
			// Home Assistant never sends such an ID; a key built from it
			// could not be traced back (holdMissing).
			continue
		}
		present[string(st.EntityID)] = true
		e, ok := resolve(st, snap.registry)
		if !ok {
			continue
		}
		for _, r := range s.rules {
			if a := r.match(&e); a != nil {
				key := collector.SanitizeKey(r.keyPrefix+e.id, r.keyPrefix)
				var init time.Time
				if a.cond.pureStates() {
					init = e.lastChanged
				}
				if since, due := track(key, r.forDur, init); due {
					add(r.observation(&e, a, key, since, tags(r.routeTags)))
				}
				continue
			}
			if !noReading(e.state) || len(prev.Since) == 0 {
				continue
			}
			if a := r.selects(&e); a != nil {
				hold(r, &e, a, collector.SanitizeKey(r.keyPrefix+e.id, r.keyPrefix))
			}
		}
	}
	holdMissing(s, snap.registry, prev, present, hold)

	if rp := s.repairs; rp != nil {
		for _, rep := range snap.repairs {
			if rp.skip(rep) {
				continue
			}
			key := collector.SanitizeKey("repair:"+string(rep.Domain)+":"+string(rep.IssueID), "repair")
			created := parseTime(string(rep.Created))
			if _, due := track(key, rp.forDur, created); due {
				add(repairObservation(rep, rp.severityOf(rep), created, key, tags(rp.routeTags)))
			}
		}
	}

	res := evalResult{state: next}
	res.issues, res.total, res.omitted = capIssues(cands, routeTags)
	return res
}

// holdMissing holds the prev keys of entity rules whose entity is missing
// from get_states (see evaluate). The entity ID comes back from the key;
// only a valid Home Assistant entity ID whose key SanitizeKey left
// unchanged is traced back (evaluate ignores entities with other IDs, so
// it is always the original), any other key drops. Entities that are
// disabled in the registry or excluded by the rule drop too. Only the entity ID, domain and registry
// data are known, so the issue renders with the entity ID as its name.
func holdMissing(s *Settings, reg *registry, prev *state, present map[string]bool,
	hold func(r *entityRule, e *entity, a *alternative, key string)) {
	if len(prev.Since) == 0 || len(s.rules) == 0 {
		return
	}
	byPrefix := make(map[string]*entityRule, len(s.rules))
	for _, r := range s.rules {
		byPrefix[r.keyPrefix] = r
	}
	keys := make([]string, 0, len(prev.Since))
	for k := range prev.Since {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, key := range keys {
		// Rule and preset names have no ":", so the prefix ends at the
		// second one.
		kind, rest, ok := strings.Cut(key, ":")
		if !ok || (kind != "rule" && kind != "preset") {
			continue
		}
		name, id, ok := strings.Cut(rest, ":")
		if !ok {
			continue
		}
		r := byPrefix[kind+":"+name+":"]
		if r == nil || present[id] || !entityIDRe.MatchString(id) || collector.SanitizeKey(r.keyPrefix+id, r.keyPrefix) != key {
			continue
		}
		e, ok := resolve(haState{EntityID: looseString(id), State: stateUnavailable}, reg)
		if !ok || r.exclude.any(&e) {
			continue
		}
		if a := r.selectsByID(&e); a != nil {
			hold(r, &e, a, key)
		}
	}
}

// selectsByID returns the first alternative whose entity_id and domain
// selectors (the parts known for a missing entity) allow e, or nil.
func (r *entityRule) selectsByID(e *entity) *alternative {
	m := matcher{}
	for i := range r.alts {
		m.entityID, m.domain = r.alts[i].sel.entityID, r.alts[i].sel.domain
		if m.all(e) {
			return &r.alts[i]
		}
	}
	return nil
}

func parseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

func formatSince(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Truncate(time.Second).Format(time.RFC3339)
}

// observation renders the issue of rule r for entity e.
func (r *entityRule) observation(e *entity, a *alternative, key string, since time.Time, tags []string) protocol.Observation {
	vals := map[string]string{
		phEntityID: e.id, phDomain: e.domain, phName: e.name, phState: e.state, phUnit: e.unit,
		phDeviceClass: e.devClass, phArea: e.areaName, phAreaID: e.areaID,
		phLabels: strings.Join(e.labelNames, ", "), phSince: formatSince(since), phRule: r.name,
	}
	if vals[phLabels] == "" {
		vals[phLabels] = strings.Join(e.labelIDs, ", ")
	}
	detail := r.detail.Render(vals)
	if r.detail.Empty() {
		detail = r.defaultDetail(e, a, vals[phSince])
	}
	if len(tags) == 0 {
		tags = nil
	}
	return protocol.Observation{
		StableKey: protocol.StableKey(key),
		Severity:  r.severity,
		Title:     collector.SanitizeTitle(r.title.Render(vals), r.name+": "+e.id),
		Detail:    collector.SanitizeDetail(detail),
		RouteTags: tags,
	}
}

// defaultDetail is a stable summary: it changes only when the condition's
// meaning changes, never with a moving numeric value.
func (r *entityRule) defaultDetail(e *entity, a *alternative, since string) string {
	var b strings.Builder
	b.WriteString("Entity: " + e.id)
	switch {
	case r.preset == presetUpdates:
		if e.installed != "" {
			b.WriteString("\nInstalled version: " + e.installed)
		}
		if e.latest != "" {
			b.WriteString("\nLatest version: " + e.latest)
		}
	case a.cond.pureStates():
		b.WriteString("\nState: " + e.state)
	default:
		b.WriteString("\nCondition: " + a.cond.describe(cmp.Or(a.unit, e.unit)))
	}
	if e.areaName != "" {
		b.WriteString("\nArea: " + e.areaName)
	}
	if since != "" {
		b.WriteString("\nSince: " + since)
	}
	return b.String()
}

func repairObservation(r haRepair, sev protocol.Severity, created time.Time, key string, tags []string) protocol.Observation {
	var b strings.Builder
	b.WriteString("Domain: " + string(r.Domain) + "\nIssue: " + string(r.IssueID))
	if r.TranslationKey != "" {
		b.WriteString("\nTranslation key: " + string(r.TranslationKey))
	}
	if len(r.TranslationPlaceholders) > 0 {
		keys := make([]string, 0, len(r.TranslationPlaceholders))
		for k := range r.TranslationPlaceholders {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		b.WriteString("\nDetails:")
		for _, k := range keys {
			b.WriteString("\n  " + k + ": " + string(r.TranslationPlaceholders[k]))
		}
	}
	if r.BreaksInHAVersion != "" {
		b.WriteString("\nBreaks in Home Assistant " + string(r.BreaksInHAVersion))
	}
	if c := formatSince(created); c != "" {
		b.WriteString("\nCreated: " + c)
	}
	if len(tags) == 0 {
		tags = nil
	}
	return protocol.Observation{
		StableKey: protocol.StableKey(key),
		Severity:  sev,
		Title:     collector.SanitizeTitle("Home Assistant repair: "+string(r.Domain)+" "+string(r.IssueID), "Home Assistant repair"),
		Detail:    collector.SanitizeDetail(b.String()),
		RouteTags: tags,
	}
}

// capIssues returns the issues sorted by key. Over
// protocol.MaxObservationsPerSnapshot it keeps the most severe (then by
// key) and adds one overflow issue, so the set is never silently partial.
func capIssues(cands []protocol.Observation, routeTags []string) (out []protocol.Observation, total, omitted int) {
	if len(cands) == 0 {
		return nil, 0, 0
	}
	if len(cands) > protocol.MaxObservationsPerSnapshot {
		slices.SortFunc(cands, func(a, b protocol.Observation) int {
			if c := b.Severity.Rank() - a.Severity.Rank(); c != 0 {
				return c
			}
			return strings.Compare(string(a.StableKey), string(b.StableKey))
		})
		keep := protocol.MaxObservationsPerSnapshot - 1
		sev := protocol.SeverityWarn
		for _, o := range cands[keep:] {
			if o.Severity.Rank() > sev.Rank() {
				sev = o.Severity
			}
		}
		total, omitted = len(cands), len(cands)-keep
		var tags []string
		if len(routeTags) > 0 {
			tags = slices.Clone(routeTags)
		}
		cands = append(cands[:keep:keep], protocol.Observation{
			StableKey: overflowKey, Severity: sev, Title: overflowTitle, Detail: overflowDetail, RouteTags: tags,
		})
	}
	slices.SortFunc(cands, func(a, b protocol.Observation) int { return strings.Compare(string(a.StableKey), string(b.StableKey)) })
	return cands, total, omitted
}
