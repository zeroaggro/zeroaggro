package api

import (
	"fmt"
	"net/url"
	"regexp"
	"time"
)

// Resolution is a storage tier a time series can be served from: raw
// samples or rollup buckets.
type Resolution string

// Resolutions, finest first.
const (
	ResolutionRaw Resolution = "raw"
	Resolution5m  Resolution = "5m"
	Resolution1h  Resolution = "1h"
	Resolution1d  Resolution = "1d"
)

// resolutions are the Resolutions, finest first, with the bucket width a
// time window is served with. The raw step matches the shortest range's.
var resolutions = []struct {
	name Resolution
	step time.Duration
}{
	{ResolutionRaw, 30 * time.Second},
	{Resolution5m, 5 * time.Minute},
	{Resolution1h, time.Hour},
	{Resolution1d, day},
}

// Resolutions returns every resolution, finest first.
func Resolutions() []Resolution {
	out := make([]Resolution, len(resolutions))
	for i, r := range resolutions {
		out[i] = r.name
	}
	return out
}

// Step is the bucket width of a time window served at r: 30s for raw,
// otherwise the width of r's buckets. It is 0 for "" and any other value.
func (r Resolution) Step() time.Duration {
	for _, e := range resolutions {
		if e.name == r {
			return e.step
		}
	}
	return 0
}

// AtLeast is r, or least if that is coarser ("" is finer than any).
func (r Resolution) AtLeast(least Resolution) Resolution {
	if least.Step() > r.Step() {
		return least
	}
	return r
}

// ResolutionOf returns the resolution of buckets of width step: the coarsest
// rollup whose buckets divide it, raw if none does.
func ResolutionOf(step time.Duration) Resolution {
	out := ResolutionRaw
	for _, e := range resolutions[1:] {
		if step >= e.step && step%e.step == 0 {
			out = e.name
		}
	}
	return out
}

// DeviceResolution is the resolution a device chart of a window of length
// span uses: raw up to 6 hours, 5m up to 3 days, 1h up to 45 days, 1d beyond;
// at least least.
func DeviceResolution(span time.Duration, least Resolution) Resolution {
	r := Resolution1d
	switch {
	case span <= 6*time.Hour:
		r = ResolutionRaw
	case span <= 3*day:
		r = Resolution5m
	case span <= 45*day:
		r = Resolution1h
	}
	return r.AtLeast(least)
}

// MaxMetricsSpan is the longest explicit window of a metrics query: three
// years and a few days, the longest retention of any plan.
const MaxMetricsSpan = 3 * 366 * day

// RawWindowSpan is the longest explicit window of a server that keeps raw
// samples only (the relay).
const RawWindowSpan = 48 * time.Hour

// rawWindowBuckets is how many buckets RawWindowStep aims for at most.
const rawWindowBuckets = 720

// RawWindowStep is the bucket width of an explicit window of length span on
// raw samples only: the smallest multiple of 30s that gives at most 720
// buckets, at least least's.
func RawWindowStep(span time.Duration, least Resolution) time.Duration {
	raw := ResolutionRaw.Step()
	n := max(1, (span+raw*rawWindowBuckets-1)/(raw*rawWindowBuckets))
	return max(raw*n, least.Step())
}

// WindowQuery is the time selection of a series query: a named Range up to
// now, or the explicit window [From, To).
type WindowQuery struct {
	// Range is the named range; "" for an explicit window.
	Range Range
	// From and To bound an explicit window; zero for a named range. From
	// lies before To, To not after the now it was parsed at.
	From, To time.Time
	// MinTier is the finest resolution wanted, "" for any. Charts that share
	// a time axis ask for the same one.
	MinTier Resolution
}

// Span is the length of the window.
func (q WindowQuery) Span() time.Duration {
	if q.Range != "" {
		return q.Range.Duration()
	}
	return q.To.Sub(q.From)
}

// Window returns the bucket axis of q with buckets of width step: n buckets,
// the first starting at start (UTC), each at a multiple of step since the
// epoch. An explicit window is widened to whole buckets; a named range gets
// its length in buckets, the last one containing now, but if it is no longer
// than one bucket (a coarse MinTier), every bucket its last Span overlaps:
// "24h" in days is yesterday and today, not today so far.
func (q WindowQuery) Window(now time.Time, step time.Duration) (start time.Time, n int) {
	if q.Range != "" {
		last := floorTime(now, step)
		if q.Span() <= step {
			start = floorTime(now.Add(-q.Span()), step)
			return start, int(last.Sub(start)/step) + 1
		}
		n = int((q.Span() + step - 1) / step)
		return last.Add(-time.Duration(n-1) * step), n
	}
	start = floorTime(q.From, step)
	return start, int((q.To.Sub(start) + step - 1) / step)
}

// RangeStep is the bucket width of a named range: its own step, or
// MinTier's if that is wider.
func (q WindowQuery) RangeStep() time.Duration {
	return max(q.Range.Step(), q.MinTier.Step())
}

// ParseWindowQuery parses the time selection of a series query at now:
//
//   - range, one of ranges (ParseRange), or
//   - from and to, both required, each given once as an RFC 3339 time with
//     an offset. to may lie in the future and is then now; from must lie
//     before both, and the window must not be longer than maxSpan.
//
// Without any of them it is DefaultRange. min_tier (5m, 1h or 1d) is
// optional and sets the finest resolution. Errors are *QueryError. Other
// parameters are not looked at.
func ParseWindowQuery(vals url.Values, ranges []Range, maxSpan time.Duration, now time.Time) (WindowQuery, error) {
	var q WindowQuery
	if vals.Has("min_tier") {
		vs := vals["min_tier"]
		q.MinTier = Resolution(vs[0])
		if len(vs) != 1 || q.MinTier == ResolutionRaw || q.MinTier.Step() == 0 {
			return WindowQuery{}, &QueryError{Param: "min_tier", Reason: `must be "5m", "1h" or "1d", given once`}
		}
	}
	if !vals.Has("from") && !vals.Has("to") {
		var err error
		q.Range, err = ParseRange(vals.Get("range"), ranges)
		if err != nil {
			return WindowQuery{}, err
		}
		return q, nil
	}
	if vals.Has("range") {
		return WindowQuery{}, &QueryError{Param: "range", Reason: "cannot be combined with from and to"}
	}
	var err error
	if q.From, err = ParseQueryTime(vals, "from"); err != nil {
		return WindowQuery{}, err
	}
	if q.To, err = ParseQueryTime(vals, "to"); err != nil {
		return WindowQuery{}, err
	}
	switch {
	case !q.From.Before(q.To):
		return WindowQuery{}, &QueryError{Param: "to", Reason: "must be after from"}
	case !q.From.Before(now):
		return WindowQuery{}, &QueryError{Param: "from", Reason: "must lie in the past"}
	}
	if q.To.After(now) {
		q.To = now.UTC()
	}
	if q.Span() > maxSpan {
		limit := fmt.Sprintf("%d hours", maxSpan/time.Hour)
		if maxSpan > RawWindowSpan {
			limit = fmt.Sprintf("%d days", maxSpan/day)
		}
		return WindowQuery{}, &QueryError{Param: "from", Reason: "the window must not be longer than " + limit}
	}
	return q, nil
}

// ParseQueryTime parses the required query parameter name, given exactly
// once as an RFC 3339 time with an offset. The error is a *QueryError.
func ParseQueryTime(vals url.Values, name string) (time.Time, error) {
	vs := vals[name]
	if len(vs) != 1 {
		return time.Time{}, &QueryError{Param: name, Reason: "is required once, as an RFC 3339 time"}
	}
	// time.Parse alone is lenient (it takes e.g. a one-digit hour or a
	// fraction after a comma); the shape check makes the contract exact.
	if rfc3339Shape.MatchString(vs[0]) {
		if t, err := time.Parse(time.RFC3339Nano, vs[0]); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, &QueryError{Param: name, Reason: "must be an RFC 3339 time with an offset"}
}

// rfc3339Shape is the exact RFC 3339 date-time shape ParseQueryTime accepts:
// seconds required, an optional fraction of up to nine digits, an
// uppercase T and Z or a numeric offset within -23:59..+23:59 (time.Parse
// takes +24:00 and +01:60 and shifts the time).
var rfc3339Shape = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,9})?(Z|[+-]([01]\d|2[0-3]):[0-5]\d)$`)

// floorTime rounds t down to a multiple of step since the epoch, in UTC.
func floorTime(t time.Time, step time.Duration) time.Time {
	us, stepUS := t.UnixMicro(), step.Microseconds()
	floor := us / stepUS * stepUS
	if us < 0 && us%stepUS != 0 {
		floor -= stepUS // floor, not truncation toward zero
	}
	return time.UnixMicro(floor).UTC()
}
