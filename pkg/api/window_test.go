package api_test

import (
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/zeroaggro/zeroaggro/pkg/api"
)

const oneDay = 24 * time.Hour

func TestDeviceResolution(t *testing.T) {
	for _, c := range []struct {
		span  time.Duration
		least api.Resolution
		want  api.Resolution
	}{
		{time.Second, "", api.ResolutionRaw},
		{6 * time.Hour, "", api.ResolutionRaw},
		{6 * time.Hour, api.Resolution5m, api.Resolution5m},
		{6*time.Hour + 1, "", api.Resolution5m},
		{3 * oneDay, "", api.Resolution5m},
		{3 * oneDay, api.Resolution1h, api.Resolution1h},
		{3*oneDay + 1, "", api.Resolution1h},
		{45 * oneDay, "", api.Resolution1h},
		{45 * oneDay, api.Resolution5m, api.Resolution1h}, // a hint never makes it finer
		{45*oneDay + 1, "", api.Resolution1d},
	} {
		if got := api.DeviceResolution(c.span, c.least); got != c.want {
			t.Errorf("DeviceResolution(%v, %q) = %s, want %s", c.span, c.least, got, c.want)
		}
	}
}

func TestResolutionOf(t *testing.T) {
	for step, want := range map[time.Duration]api.Resolution{
		30 * time.Second: api.ResolutionRaw, 3 * time.Minute: api.ResolutionRaw, 12 * time.Minute: api.ResolutionRaw,
		5 * time.Minute: api.Resolution5m, 10 * time.Minute: api.Resolution5m,
		time.Hour: api.Resolution1h, 6 * time.Hour: api.Resolution1h, oneDay: api.Resolution1d,
	} {
		if got := api.ResolutionOf(step); got != want {
			t.Errorf("ResolutionOf(%v) = %s, want %s", step, got, want)
		}
	}
	for _, r := range api.Resolutions() {
		if got := api.ResolutionOf(r.Step()); got != r {
			t.Errorf("ResolutionOf(%s.Step()) = %s", r, got)
		}
	}
}

func TestRawWindowStep(t *testing.T) {
	for _, c := range []struct {
		span  time.Duration
		least api.Resolution
		want  time.Duration
	}{
		{time.Second, "", 30 * time.Second},
		{6 * time.Hour, "", 30 * time.Second},
		{6*time.Hour + 1, "", time.Minute},
		{24 * time.Hour, "", 2 * time.Minute},
		{api.RawWindowSpan, "", 4 * time.Minute},
		{time.Hour, api.Resolution5m, 5 * time.Minute},
		{api.RawWindowSpan, api.Resolution1h, time.Hour},
	} {
		got := api.RawWindowStep(c.span, c.least)
		if got != c.want {
			t.Errorf("RawWindowStep(%v, %q) = %v, want %v", c.span, c.least, got, c.want)
		}
		if n := (c.span + got - 1) / got; n > 720 {
			t.Errorf("RawWindowStep(%v, %q): %d buckets", c.span, c.least, n)
		}
	}
}

func TestParseWindowQuery(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) time.Time { return now.Add(-d) }
	ts := func(d time.Duration) string { return at(d).Format(time.RFC3339) }
	for _, c := range []struct {
		query string
		want  api.WindowQuery
	}{
		{"", api.WindowQuery{Range: api.Range1h}},
		{"range=7d", api.WindowQuery{Range: api.Range7d}},
		{"range=6h&min_tier=5m", api.WindowQuery{Range: api.Range6h, MinTier: api.Resolution5m}},
		{"unknown=1", api.WindowQuery{Range: api.Range1h}},
		{"from=" + ts(time.Hour) + "&to=" + ts(0), api.WindowQuery{From: at(time.Hour), To: now}},
		{"from=" + ts(oneDay) + "&to=" + ts(time.Hour) + "&min_tier=1h", api.WindowQuery{From: at(oneDay), To: at(time.Hour), MinTier: api.Resolution1h}},
		{"from=2026-12-11T12:00:00%2B02:00&to=" + ts(0), api.WindowQuery{From: at(2 * time.Hour), To: now}}, // an offset is converted
		{"from=" + ts(time.Hour) + "&to=" + ts(-10*oneDay), api.WindowQuery{From: at(time.Hour), To: now}},  // the future is empty
		{"from=" + ts(10*oneDay) + "&to=" + ts(0), api.WindowQuery{From: at(10 * oneDay), To: now}},         // exactly the limit
	} {
		vals, err := url.ParseQuery(c.query)
		if err != nil {
			t.Fatal(err)
		}
		got, err := api.ParseWindowQuery(vals, api.Ranges(), 10*oneDay, now)
		if err != nil || got != c.want {
			t.Errorf("ParseWindowQuery(%q) = %+v, %v; want %+v", c.query, got, err, c.want)
		}
	}
	for _, c := range []struct{ query, param string }{
		{"range=2h", "range"},
		{"range=1h&from=" + ts(time.Hour) + "&to=" + ts(0), "range"},
		{"range=&to=" + ts(0), "range"},
		{"from=" + ts(time.Hour), "to"},
		{"to=" + ts(0), "from"},
		{"from=&to=" + ts(0), "from"},
		{"from=yesterday&to=" + ts(0), "from"},
		{"from=1765400000&to=" + ts(0), "from"},
		{"from=2026-12-11T11:00:00&to=" + ts(0), "from"}, // no offset
		{"from=" + ts(time.Hour) + "&from=" + ts(time.Hour) + "&to=" + ts(0), "from"},
		{"from=" + ts(time.Hour) + "&to=soon", "to"},
		{"from=" + ts(0) + "&to=" + ts(time.Hour), "to"},               // inverted
		{"from=" + ts(time.Hour) + "&to=" + ts(time.Hour), "to"},       // empty
		{"from=" + ts(0) + "&to=" + ts(-time.Hour), "from"},            // all in the future
		{"from=" + ts(10*oneDay+time.Second) + "&to=" + ts(0), "from"}, // too long
		{"min_tier=raw", "min_tier"},
		{"min_tier=", "min_tier"},
		{"min_tier=2h", "min_tier"},
		{"min_tier=5m&min_tier=1h", "min_tier"},
	} {
		vals, err := url.ParseQuery(c.query)
		if err != nil {
			t.Fatal(err)
		}
		_, err = api.ParseWindowQuery(vals, api.Ranges(), 10*oneDay, now)
		var qe *api.QueryError
		if !errors.As(err, &qe) || qe.Param != c.param {
			t.Errorf("ParseWindowQuery(%q) err = %v, want a QueryError on %s", c.query, err, c.param)
		}
	}
}

func TestWindowQueryWindow(t *testing.T) {
	now := time.Date(2026, 12, 11, 14, 7, 47, 0, time.UTC)
	// A named range is the same axis as Range.Window.
	for _, r := range api.Ranges() {
		start, step, n := r.Window(now)
		q := api.WindowQuery{Range: r}
		if s, m := q.Window(now, q.RangeStep()); q.RangeStep() != step || !s.Equal(start) || m != n {
			t.Errorf("%s: %v x%d step %v, want %v x%d step %v", r, s, m, q.RangeStep(), start, n, step)
		}
	}
	// A range no longer than one bucket gets every bucket it overlaps, not
	// only the one containing now.
	for _, c := range []struct {
		r     api.Range
		at    time.Time
		start time.Time
		n     int
	}{
		{api.Range24h, time.Date(2026, 12, 11, 0, 5, 0, 0, time.UTC), time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC), 2},
		{api.Range24h, time.Date(2026, 12, 11, 23, 59, 0, 0, time.UTC), time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC), 2},
		{api.Range6h, time.Date(2026, 12, 11, 5, 59, 0, 0, time.UTC), time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC), 2},
		{api.Range6h, time.Date(2026, 12, 11, 6, 1, 0, 0, time.UTC), time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC), 1},
	} {
		if start, n := (api.WindowQuery{Range: c.r, MinTier: api.Resolution1d}).Window(c.at, oneDay); n != c.n || !start.Equal(c.start) {
			t.Errorf("%s in days at %v: %d from %v, want %d from %v", c.r, c.at, n, start, c.n, c.start)
		}
	}
	// A coarser min_tier keeps the length and the bucket containing now.
	q := api.WindowQuery{Range: api.Range1h, MinTier: api.Resolution5m}
	if start, n := q.Window(now, q.RangeStep()); n != 12 || !start.Equal(time.Date(2026, 12, 11, 13, 10, 0, 0, time.UTC)) {
		t.Errorf("1h in 5m buckets: %v x%d", start, n)
	}
	// An explicit window is widened to whole buckets on both sides.
	q = api.WindowQuery{From: time.Date(2026, 12, 11, 13, 2, 0, 0, time.UTC), To: time.Date(2026, 12, 11, 13, 11, 0, 0, time.UTC)}
	if start, n := q.Window(now, 5*time.Minute); n != 3 || !start.Equal(time.Date(2026, 12, 11, 13, 0, 0, 0, time.UTC)) {
		t.Errorf("widened: %v x%d", start, n)
	}
	// Whole buckets stay as they are; To is exclusive.
	q = api.WindowQuery{From: time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)}
	if start, n := q.Window(now, oneDay); n != 2 || !start.Equal(q.From) {
		t.Errorf("aligned: %v x%d", start, n)
	}
}
