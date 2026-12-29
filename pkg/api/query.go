package api

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/protocol"
)

// Range is the time window of a metrics query.
type Range string

// Ranges. BaseRanges are answered by every server; the longer ones only
// for projects whose allowed_metric_ranges name them.
const (
	Range1h   Range = "1h"
	Range6h   Range = "6h"
	Range24h  Range = "24h"
	Range7d   Range = "7d"
	Range30d  Range = "30d"
	Range90d  Range = "90d"
	Range365d Range = "365d"
)

// DefaultRange is used when the range parameter is absent.
const DefaultRange = Range1h

// MetricBuckets is the number of buckets of a window of BaseRanges.
const MetricBuckets = 120

const day = 24 * time.Hour

// rangeAxes is the one table of ranges, shortest first: the bucket width
// and the number of buckets, which multiply to the range. The steps from 7d
// on are multiples of an hour, so hourly rollups tile their buckets.
var rangeAxes = []struct {
	name    Range
	step    time.Duration
	buckets int
}{
	{Range1h, 30 * time.Second, MetricBuckets},
	{Range6h, 180 * time.Second, MetricBuckets},
	{Range24h, 720 * time.Second, MetricBuckets},
	{Range7d, time.Hour, 168},
	{Range30d, 6 * time.Hour, 120},
	{Range90d, day, 90},
	{Range365d, day, 365},
}

// Ranges returns every range, shortest first.
func Ranges() []Range {
	out := make([]Range, len(rangeAxes))
	for i, a := range rangeAxes {
		out[i] = a.name
	}
	return out
}

// BaseRanges returns the ranges every server answers for every project
// (1h, 6h and 24h): what a project without allowed_metric_ranges has.
func BaseRanges() []Range { return []Range{Range1h, Range6h, Range24h} }

// ParseRange parses the range query parameter of a server that answers the
// supported ranges. "" yields DefaultRange; any other value is a
// *QueryError that lists them.
func ParseRange(s string, supported []Range) (Range, error) {
	if s == "" {
		return DefaultRange, nil
	}
	if r := Range(s); slices.Contains(supported, r) {
		return r, nil
	}
	names := make([]string, len(supported))
	for i, r := range supported {
		names[i] = strconv.Quote(string(r))
	}
	return "", &QueryError{Param: "range", Reason: "must be one of " + strings.Join(names, ", ")}
}

// axis returns r's bucket width and count. It panics on a Range not
// returned by ParseRange (a programmer error).
func (r Range) axis() (step time.Duration, buckets int) {
	for _, a := range rangeAxes {
		if a.name == r {
			return a.step, a.buckets
		}
	}
	panic(fmt.Sprintf("api: invalid range %q", string(r)))
}

// Step returns the bucket width, from 30s for 1h to a day for 90d and
// 365d. It panics on a Range not returned by ParseRange.
func (r Range) Step() time.Duration {
	step, _ := r.axis()
	return step
}

// Duration returns the length of the range: its buckets times its step. It
// panics on a Range not returned by ParseRange.
func (r Range) Duration() time.Duration {
	step, n := r.axis()
	return time.Duration(n) * step
}

// Window returns the bucket axis of r at now: n buckets of width step, the
// first starting at start = floor(now/step)*step - (n-1)*step (in Unix
// time), so the last bucket contains now and every bucket starts at a
// multiple of step (a day's at 00:00 UTC). start is UTC.
func (r Range) Window(now time.Time) (start time.Time, step time.Duration, n int) {
	step, n = r.axis()
	return floorTime(now, step).Add(-time.Duration(n-1) * step), step, n
}

// Limits of the issues query.
const (
	// DefaultResolvedLimit is the resolved-row cap when limit is absent.
	DefaultResolvedLimit = 100
	// MaxResolvedLimit is the largest accepted limit.
	MaxResolvedLimit = 500
)

// IssueQuery is the parsed query of GET /api/v1/projects/{p}/issues.
type IssueQuery struct {
	// Status is protocol.StatusOpen, protocol.StatusResolved, or "" for
	// both.
	Status protocol.Status
	// ResolvedLimit caps the number of resolved rows (newest first). Open
	// issues are never capped.
	ResolvedLimit int
}

// ParseIssueQuery parses the status and limit query parameters. status is
// "", "open" or "resolved"; limit is "" (DefaultResolvedLimit) or an integer
// in [0, MaxResolvedLimit]. Errors are *QueryError.
func ParseIssueQuery(status, limit string) (IssueQuery, error) {
	q := IssueQuery{ResolvedLimit: DefaultResolvedLimit}
	switch s := protocol.Status(status); s {
	case "", protocol.StatusOpen, protocol.StatusResolved:
		q.Status = s
	default:
		return IssueQuery{}, &QueryError{Param: "status", Reason: `must be "open" or "resolved"`}
	}
	if limit != "" {
		n, err := parseBoundedInt(limit, 0, MaxResolvedLimit)
		if err != nil {
			return IssueQuery{}, &QueryError{Param: "limit", Reason: err.Error()}
		}
		q.ResolvedLimit = n
	}
	return q, nil
}

// Limits of the homepage query.
const (
	// DefaultHomepageLimit is the number of top issues when limit is absent.
	DefaultHomepageLimit = 5
	// MaxHomepageLimit is the largest accepted limit.
	MaxHomepageLimit = 20
)

// ParseHomepageLimit parses the limit query parameter of /api/v1/homepage:
// "" yields DefaultHomepageLimit, otherwise an integer in
// [0, MaxHomepageLimit]. Errors are *QueryError.
func ParseHomepageLimit(s string) (int, error) {
	if s == "" {
		return DefaultHomepageLimit, nil
	}
	n, err := parseBoundedInt(s, 0, MaxHomepageLimit)
	if err != nil {
		return 0, &QueryError{Param: "limit", Reason: err.Error()}
	}
	return n, nil
}

func parseBoundedInt(s string, lo, hi int) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n < lo || n > hi {
		return 0, fmt.Errorf("must be an integer in [%d, %d]", lo, hi)
	}
	return n, nil
}
