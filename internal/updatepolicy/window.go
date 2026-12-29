package updatepolicy

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Window is a recurring maintenance window: a daily wall-clock span on some
// weekdays in one time zone. The zero Window is "always" (no window set).
//
// Times are wall-clock times in the window's zone, so daylight saving
// changes move the window with the clock: "02:00-03:00" in Europe/Berlin
// does not occur on the spring-forward day (02:00-03:00 is skipped), and on
// the fall-back day both passes through 02:00-03:00 are inside it. A window
// that wraps midnight ("23:00-02:00") belongs to the day it starts on: with
// "Fri 23:00-02:00", Saturday 01:00 is inside and Friday 01:00 is not.
type Window struct {
	days       [7]bool // indexed by time.Weekday
	start, end int     // minutes after midnight; start != end
	loc        *time.Location
	text       string
}

// ParseWindow parses "[<days> ]HH:MM-HH:MM[ <tz>]":
//
//   - days: a comma list of three-letter weekdays and ranges, case-insensitive
//     ("Mon-Fri", "Sat,Sun", "Mon,Wed-Fri"; a range may wrap: "Sat-Mon").
//     Omitted means every day.
//   - HH:MM-HH:MM: 24-hour start and end, start != end. An end before the
//     start wraps past midnight.
//   - tz: "UTC", "Local" (both case-insensitive) or an IANA zone name such
//     as "Europe/Berlin" (case-sensitive, as in the tz database). Omitted
//     means Local.
//
// An empty or blank s yields the zero Window (always).
func ParseWindow(s string) (Window, error) {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return Window{}, nil
	}
	if len(fields) > 3 {
		return Window{}, errors.New(`must be "[<days> ]HH:MM-HH:MM[ <tz>]", e.g. "Mon-Fri 02:00-04:00 Europe/Berlin"`)
	}
	// The time range is the first field that looks like one; days come
	// before it, the zone after it.
	at := -1
	for i, f := range fields {
		if strings.Count(f, ":") == 2 && strings.Contains(f, "-") {
			at = i
			break
		}
	}
	if at < 0 || at > 1 || len(fields)-at > 2 {
		return Window{}, errors.New(`must be "[<days> ]HH:MM-HH:MM[ <tz>]", e.g. "Mon-Fri 02:00-04:00 Europe/Berlin"`)
	}
	w := Window{loc: time.Local, text: strings.Join(fields, " ")}
	if at == 1 {
		days, err := parseDays(fields[0])
		if err != nil {
			return Window{}, err
		}
		w.days = days
	} else {
		for i := range w.days {
			w.days[i] = true
		}
	}
	var err error
	if w.start, w.end, err = parseSpan(fields[at]); err != nil {
		return Window{}, err
	}
	if at+1 < len(fields) {
		if w.loc, err = parseZone(fields[at+1]); err != nil {
			return Window{}, err
		}
	}
	return w, nil
}

var weekdays = map[string]time.Weekday{
	"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday,
	"thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday,
}

func parseWeekday(s string) (time.Weekday, error) {
	d, ok := weekdays[strings.ToLower(s)]
	if !ok {
		return 0, fmt.Errorf("unknown weekday %q; use Mon, Tue, Wed, Thu, Fri, Sat or Sun", s)
	}
	return d, nil
}

func parseDays(s string) ([7]bool, error) {
	var days [7]bool
	for _, item := range strings.Split(s, ",") {
		from, to, isRange := strings.Cut(item, "-")
		first, err := parseWeekday(from)
		if err != nil {
			return days, err
		}
		last := first
		if isRange {
			if last, err = parseWeekday(to); err != nil {
				return days, err
			}
		}
		for d := first; ; d = (d + 1) % 7 {
			days[d] = true
			if d == last {
				break
			}
		}
	}
	return days, nil
}

func parseSpan(s string) (start, end int, err error) {
	a, b, _ := strings.Cut(s, "-")
	if start, err = parseClock(a); err != nil {
		return 0, 0, err
	}
	if end, err = parseClock(b); err != nil {
		return 0, 0, err
	}
	if start == end {
		return 0, 0, fmt.Errorf("start and end must differ, got %q (omit window for always)", s)
	}
	return start, end, nil
}

// parseClock parses a 24-hour "HH:MM" (or "H:MM") into minutes after
// midnight.
func parseClock(s string) (int, error) {
	t, err := time.Parse("15:04", s)
	if err != nil || len(s) < 4 {
		return 0, fmt.Errorf("time %q must be HH:MM (24-hour, 00:00..23:59)", s)
	}
	return t.Hour()*60 + t.Minute(), nil
}

func parseZone(s string) (*time.Location, error) {
	switch {
	case strings.EqualFold(s, "UTC"):
		return time.UTC, nil
	case strings.EqualFold(s, "Local"):
		return time.Local, nil
	}
	loc, err := time.LoadLocation(s)
	if err != nil {
		return nil, fmt.Errorf(`unknown time zone %q; use UTC, Local or an IANA name such as "Europe/Berlin" (IANA names are case-sensitive)`, s)
	}
	return loc, nil
}

// IsZero reports whether w is the zero Window, which is always open.
func (w Window) IsZero() bool { return w.loc == nil }

// String returns the window as configured (fields joined by single
// spaces), or "always" for the zero Window.
func (w Window) String() string {
	if w.IsZero() {
		return "always"
	}
	return w.text
}

// Contains reports whether t lies inside the window. The zero Window
// contains every t.
func (w Window) Contains(t time.Time) bool {
	if w.IsZero() {
		return true
	}
	lt := t.In(w.loc)
	m := lt.Hour()*60 + lt.Minute()
	wd := lt.Weekday()
	if w.start < w.end {
		return w.days[wd] && m >= w.start && m < w.end
	}
	// Wraps midnight: the evening part belongs to today, the morning part
	// to yesterday's occurrence.
	return w.days[wd] && m >= w.start || w.days[(wd+6)%7] && m < w.end
}

// NextStart returns the first instant at or after t at which the window
// opens, i.e. Contains turns true. Openings follow the wall clock, so
// daylight saving changes add or remove some:
//
//   - a start that falls into a spring-forward gap opens when the clock
//     jumps past it, if any of the window is left that day; a window lying
//     wholly inside the gap does not open that day;
//   - on a fall-back day, a window the clock re-enters when it turns back
//     (one shorter than the repeated hour, or the morning part of an
//     overnight window that ended within it) opens a second time.
//
// The zero Window returns t. The zero time.Time means no opening was found
// within the next 15 days, which cannot happen for a Window from
// ParseWindow; a caller treats it as "no opening known" and checks again
// later rather than installing.
func (w Window) NextStart(t time.Time) time.Time {
	if w.IsZero() {
		return t
	}
	// Contains only changes when the wall-clock minute reaches the window's
	// start or end, or when the zone offset changes. So the candidates are
	// every instant whose wall clock reads the start time and every zone
	// transition nearby; one counts if the window is open there and closed
	// just before it. A DST gap can skip a day's window, and gaps are rare,
	// so two weeks always hold an opening.
	lt := t.In(w.loc)
	h, mi := w.start/60, w.start%60
	var cands []time.Time
	for d := 0; d <= 14; d++ {
		c := time.Date(lt.Year(), lt.Month(), lt.Day()+d, h, mi, 0, 0, w.loc)
		zs, ze := c.ZoneBounds()
		cands = append(cands, zs, ze)
		// Every instant showing the start wall clock is that wall time
		// minus the UTC offset of one of the zones around c: two on a
		// fall-back day, none inside a gap.
		wall := time.Date(lt.Year(), lt.Month(), lt.Day()+d, h, mi, 0, 0, time.UTC)
		for _, p := range []time.Time{c, zs.Add(-time.Nanosecond), ze} {
			_, off := p.Zone()
			cand := wall.Add(-time.Duration(off) * time.Second)
			if lc := cand.In(w.loc); lc.Day() == wall.Day() && lc.Hour() == h && lc.Minute() == mi {
				cands = append(cands, cand)
			}
		}
	}
	slices.SortFunc(cands, func(a, b time.Time) int { return a.Compare(b) })
	for _, o := range cands {
		if !o.IsZero() && !o.Before(t) && w.Contains(o) && !w.Contains(o.Add(-time.Nanosecond)) {
			return o
		}
	}
	return time.Time{} // unreachable for a parsed window
}
