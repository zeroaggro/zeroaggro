package collector

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zeroaggro/zeroaggro/internal/agent/ingest"
	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// thresholds are a check's warn and critical levels. An unset level never
// fires.
type thresholds struct {
	warn, critical       float64
	warnSet, criticalSet bool
}

// percentThresholds are always-set percentage levels (config guarantees
// warn <= critical in [0, 100]).
func percentThresholds(warn, critical float64) thresholds {
	return thresholds{warn: warn, critical: critical, warnSet: true, criticalSet: true}
}

// byteThresholds are byte-size levels where 0 means unset.
func byteThresholds(warn, critical int64) thresholds {
	return thresholds{
		warn: float64(warn), critical: float64(critical),
		warnSet: warn > 0, criticalSet: critical > 0,
	}
}

// optionalThresholds are levels where nil means unset (local JSON mappings).
func optionalThresholds(warn, critical *float64) thresholds {
	var t thresholds
	if warn != nil {
		t.warn, t.warnSet = *warn, true
	}
	if critical != nil {
		t.critical, t.criticalSet = *critical, true
	}
	return t
}

// level classifies v: at or above critical is critical, otherwise at or
// above warn is warn. ok is false when no level fires (the issue resolves).
// limit is the level that fired.
func (t thresholds) level(v float64) (sev protocol.Severity, limit float64, ok bool) {
	switch {
	case t.criticalSet && v >= t.critical:
		return protocol.SeverityCritical, t.critical, true
	case t.warnSet && v >= t.warn:
		return protocol.SeverityWarn, t.warn, true
	}
	return "", 0, false
}

// thresholdIssue returns the observation for value v when a level fires, or
// nil when v is below every level. The title reads
// "<subject> at <v> (<severity> ≥ <limit>)", with both numbers shown by
// format; title and detail are made wire-safe and truncated.
func thresholdIssue(key protocol.StableKey, subject string, v float64, t thresholds,
	format func(float64) string, detail string) []protocol.Observation {
	sev, limit, ok := t.level(v)
	if !ok {
		return nil
	}
	title := fmt.Sprintf("%s at %s (%s ≥ %s)", subject, format(v), sev, format(limit))
	return []protocol.Observation{{
		StableKey: key,
		Severity:  sev,
		Title:     ingest.Truncate(wireText(title), protocol.MaxTitleLen),
		Detail:    ingest.Truncate(wireText(detail), protocol.MaxDetailLen),
	}}
}

// metric is one sample of source at now.
func metric(source protocol.SourceID, now time.Time, name string, v float64) protocol.MetricSample {
	return protocol.MetricSample{Time: now, SourceID: source, MetricName: name, Value: v}
}

// finish assembles a successful check: a complete snapshot (a nil issues
// slice becomes [] = all clear) plus its metrics. Output that breaks the wire
// contract is a collector bug, so it is returned as an error and the source
// is omitted rather than sent.
func finish(source protocol.SourceID, now time.Time, issues []protocol.Observation,
	metrics []protocol.MetricSample) (Result, error) {
	if issues == nil {
		issues = []protocol.Observation{}
	}
	snap := &protocol.Snapshot{SourceID: source, ObservedAt: now.UTC(), Issues: issues}
	if err := snap.Validate(); err != nil {
		return Result{}, fmt.Errorf("invalid snapshot (bug): %w", err)
	}
	for _, m := range metrics {
		if err := m.Validate(); err != nil {
			return Result{}, fmt.Errorf("invalid metric %q (bug): %w", m.MetricName, err)
		}
	}
	return Result{Snapshot: snap, Metrics: metrics}, nil
}

// wireText makes s safe for an issue title or detail: invalid UTF-8 and
// control characters (possible in raw mount paths) become U+FFFD.
func wireText(s string) string {
	s = strings.ToValidUTF8(s, "�")
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '�'
		}
		return r
	}, s)
}

// stableKey is prefix+s when that is a valid stable key. Otherwise (a path
// that is too long, invalid UTF-8 or holds control characters) it is a
// shortened, cleaned form ending in "~" and a hash of s, so it stays stable
// and distinct per path.
func stableKey(prefix, s string) protocol.StableKey {
	k := protocol.StableKey(prefix + s)
	if k.Validate() == nil {
		return k
	}
	sum := sha256.Sum256([]byte(s))
	suffix := "~" + hex.EncodeToString(sum[:6])
	return protocol.StableKey(prefix + truncateBytes(wireText(s), protocol.MaxStableKeyLen-len(prefix)-len(suffix)) + suffix)
}

// truncateBytes cuts s to at most n bytes on a rune boundary.
func truncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// formatPercent shows a percentage with at most one decimal: "91%", "91.3%".
// It rounds down, so a value below a threshold never reads as reaching it
// (94.96 is "94.9%", not "95%").
func formatPercent(v float64) string {
	return strconv.FormatFloat(floor1(v), 'f', -1, 64) + "%"
}

// floor1 rounds v down to one decimal.
func floor1(v float64) float64 { return math.Floor(v*10) / 10 }

// formatNumber shows v exactly (shortest round-trip form), so a value below
// a threshold never reads as reaching it: "0.05", "1234", "-3.5". Very large
// or very small magnitudes use exponent form ("1e+20").
func formatNumber(v float64) string {
	if a := math.Abs(v); a != 0 && (a < 1e-6 || a >= 1e15) {
		return strconv.FormatFloat(v, 'g', -1, 64)
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// formatBytes shows a byte count in IEC units with one decimal, rounded
// down like formatPercent: "512 B", "412.3 GiB".
func formatBytes(v float64) string {
	const unit = 1024
	if v < unit {
		return strconv.FormatFloat(v, 'f', 0, 64) + " B"
	}
	units := []string{"KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	i := -1
	for v >= unit && i < len(units)-1 {
		v /= unit
		i++
	}
	return strconv.FormatFloat(floor1(v), 'f', 1, 64) + " " + units[i]
}

// usedOf is the detail line "412.3 GiB of 450.0 GiB used".
func usedOf(u Usage) string {
	return formatBytes(float64(u.UsedBytes)) + " of " + formatBytes(float64(u.TotalBytes)) + " used"
}
