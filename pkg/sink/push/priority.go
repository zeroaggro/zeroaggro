package push

import (
	"fmt"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Priorities map an issue's severity to a service's priority number. Each
// kind has its own valid range and defaults (e.g. ntfy.DefaultPriorities);
// the zero value is not a default.
type Priorities struct {
	Info     int
	Warn     int
	Critical int
}

// For returns the priority of sev. An unknown severity gets Info's.
func (p Priorities) For(sev protocol.Severity) int {
	switch sev {
	case protocol.SeverityCritical:
		return p.Critical
	case protocol.SeverityWarn:
		return p.Warn
	}
	return p.Info
}

// Validate checks that every priority lies in [lo, hi]. The error names
// the field, e.g. "priorities.warn must be between 1 and 5".
func (p Priorities) Validate(lo, hi int) error {
	for _, f := range []struct {
		name string
		v    int
	}{{"info", p.Info}, {"warn", p.Warn}, {"critical", p.Critical}} {
		if f.v < lo || f.v > hi {
			return fmt.Errorf("priorities.%s must be between %d and %d", f.name, lo, hi)
		}
	}
	return nil
}
