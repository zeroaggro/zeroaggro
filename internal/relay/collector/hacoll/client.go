package hacoll

import (
	"github.com/zeroaggro/zeroaggro/internal/relay/collector"
	"github.com/zeroaggro/zeroaggro/internal/relay/haclient"
)

// MaxMessageBytes bounds one WebSocket message from Home Assistant.
const MaxMessageBytes = haclient.MaxMessageBytes

// Wire types. Home Assistant sends more fields than these; unknown fields
// are ignored. looseString fields tolerate null and non-string values, so
// one odd attribute does not fail the whole poll.

// looseString is a JSON string; null or a non-string value decodes as "".
type looseString = haclient.LooseString

type haState struct {
	EntityID    looseString `json:"entity_id"`
	State       looseString `json:"state"`
	LastChanged looseString `json:"last_changed"`
	Attributes  haAttrs     `json:"attributes"`
}

type haAttrs struct {
	FriendlyName     looseString `json:"friendly_name"`
	DeviceClass      looseString `json:"device_class"`
	Unit             looseString `json:"unit_of_measurement"`
	InstalledVersion looseString `json:"installed_version"`
	LatestVersion    looseString `json:"latest_version"`
}

type haEntity struct {
	EntityID   looseString `json:"entity_id"`
	DeviceID   looseString `json:"device_id"`
	AreaID     looseString `json:"area_id"`
	Labels     []string    `json:"labels"`
	DisabledBy looseString `json:"disabled_by"`
}

type haDevice struct {
	ID     looseString `json:"id"`
	AreaID looseString `json:"area_id"`
	Labels []string    `json:"labels"`
}

type haArea struct {
	AreaID looseString `json:"area_id"`
	Name   looseString `json:"name"`
}

type haLabel struct {
	LabelID looseString `json:"label_id"`
	Name    looseString `json:"name"`
}

type haRepair struct {
	Domain                  looseString            `json:"domain"`
	IssueID                 looseString            `json:"issue_id"`
	Severity                looseString            `json:"severity"`
	Active                  *bool                  `json:"active"`
	Ignored                 bool                   `json:"ignored"`
	DismissedVersion        looseString            `json:"dismissed_version"`
	Created                 looseString            `json:"created"`
	BreaksInHAVersion       looseString            `json:"breaks_in_ha_version"`
	TranslationKey          looseString            `json:"translation_key"`
	TranslationPlaceholders map[string]looseString `json:"translation_placeholders"`
}

// collectorErr maps a *haclient.Error to the collector's failure kinds,
// keeping its text: auth and tls stay, a timeout, an unreachable instance
// and an HTTP 5xx on the upgrade are unreachable, everything else
// (including error results such as home_assistant_error) is protocol.
// Other errors pass through unchanged.
func collectorErr(err error) error {
	he, ok := err.(*haclient.Error)
	if !ok {
		return err
	}
	kind := collector.KindProtocol
	switch he.Kind {
	case haclient.KindAuth:
		kind = collector.KindAuth
	case haclient.KindTLS:
		kind = collector.KindTLS
	case haclient.KindUnreachable, haclient.KindTimeout:
		kind = collector.KindUnreachable
	case haclient.KindServerError:
		if he.Status != 0 {
			kind = collector.KindUnreachable
		}
	}
	return &collector.Error{Kind: kind, Err: he}
}
