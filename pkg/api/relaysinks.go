package api

import "github.com/zeroaggro/zeroaggro/pkg/protocol"

// RelaySink is one entry of the relay's GET /api/v1/projects/{p}/sinks, a
// bare array sorted by ID like the cloud's. The relay's sinks live in its
// config file, so the list is read-only, and it shows neither targets nor
// credentials. Its fields carry the names and meanings they have in the
// cloud's answer.
type RelaySink struct {
	// ID is "<type>:<id>", or "telegram:<chat_id>" for a chat of the legacy
	// telegram block.
	ID string `json:"id"`
	// Type is the kind as the relay config spells it, e.g. home_assistant.
	Type string `json:"type"`
	// Name is the display name; the config id if none is set, "" for a
	// legacy telegram chat.
	Name string `json:"name"`
	// RouteTags are sorted; empty means every issue. Never null.
	RouteTags []string `json:"route_tags"`
	// Fallback marks the legacy telegram block's default chat: besides its
	// RouteTags it receives every issue that no legacy route matches.
	Fallback bool `json:"fallback,omitempty"`
	// MinSeverity is the lowest severity the sink receives.
	MinSeverity protocol.Severity `json:"min_severity"`
	// Status is the delivery status; {} before the first delivery.
	Status SinkStatus `json:"status"`
}
