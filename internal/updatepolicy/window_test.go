package updatepolicy

import (
	"strings"
	"testing"
	"time"
)

func mustWindow(t *testing.T, s string) Window {
	t.Helper()
	w, err := ParseWindow(s)
	if err != nil {
		t.Fatalf("ParseWindow(%q): %v", s, err)
	}
	return w
}

func berlin(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatalf("load Europe/Berlin: %v", err)
	}
	return loc
}

func utc(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestWindowZeroIsAlways(t *testing.T) {
	for _, s := range []string{"", "   "} {
		w := mustWindow(t, s)
		if !w.IsZero() || w.String() != "always" {
			t.Fatalf("%q: %+v", s, w)
		}
		now := utc("2026-12-12T13:37:00Z")
		if !w.Contains(now) || !w.NextStart(now).Equal(now) {
			t.Fatalf("%q: zero window must always be open", s)
		}
	}
	if (Window{}).String() != "always" || !(Window{}).Contains(time.Time{}) {
		t.Fatal("Window{} must be always")
	}
}

func TestParseWindowRejects(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"02:00", "must be"},
		{"Mon-Fri", "must be"},
		{"02:00-04:00 UTC extra", "must be"},
		{"Mon 02:00-04:00 UTC extra", "must be"},
		{"UTC 02:00-04:00", "unknown weekday"},
		{"Mon Tue 02:00-04:00", "must be"},
		{"Mon,Tue 02:00-04:00 UTC Local", "must be"},
		{"Monday 02:00-04:00", "unknown weekday"},
		{"Mon, 02:00-04:00", "unknown weekday"},
		{"Mon- 02:00-04:00", "unknown weekday"},
		{"Mon-Fri-Sat 02:00-04:00", "unknown weekday"},
		{"24:00-02:00", "HH:MM"},
		{"02:60-03:00", "HH:MM"},
		{"2:5-03:00", "HH:MM"},
		{"02:00-", "must be"},
		{"02:00-03:00-04:00", "HH:MM"},
		{"x2:00-03:00", "HH:MM"},
		{"03:00-03:00", "must differ"},
		{"02:00-04:00 Mars/Olympus", "unknown time zone"},
		{"02:00-04:00 europe/berlin_x", "unknown time zone"},
	} {
		_, err := ParseWindow(tc.in)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: err = %v, want %q", tc.in, err, tc.want)
		}
	}
}

func TestParseWindowForms(t *testing.T) {
	for _, tc := range []struct {
		in   string
		days string // the seven weekdays Sun..Sat, "x" = in
		loc  string
	}{
		{"02:00-04:00", "xxxxxxx", "Local"},
		{"  2:00-04:00  ", "xxxxxxx", "Local"},
		{"02:00-04:00 UTC", "xxxxxxx", "UTC"},
		{"02:00-04:00 utc", "xxxxxxx", "UTC"},
		{"02:00-04:00 LOCAL", "xxxxxxx", "Local"},
		{"02:00-04:00 Europe/Berlin", "xxxxxxx", "Europe/Berlin"},
		{"Mon-Fri 02:00-04:00", ".xxxxx.", "Local"},
		{"sat,SUN 02:00-04:00 UTC", "x.....x", "UTC"},
		{"Mon,Wed-Fri 02:00-04:00", ".x.xxx.", "Local"},
		{"Sat-Mon 02:00-04:00", "xx....x", "Local"},
		{"Wed 23:00-01:00", "...x...", "Local"},
		{"Mon,Mon 02:00-04:00", ".x.....", "Local"},
		{"Sun-Sat 02:00-04:00", "xxxxxxx", "Local"},
	} {
		w := mustWindow(t, tc.in)
		var got strings.Builder
		for _, in := range w.days {
			if in {
				got.WriteByte('x')
			} else {
				got.WriteByte('.')
			}
		}
		if got.String() != tc.days || w.loc.String() != tc.loc {
			t.Errorf("%q: days %s loc %s, want %s %s", tc.in, got.String(), w.loc, tc.days, tc.loc)
		}
		if w.String() != strings.Join(strings.Fields(tc.in), " ") {
			t.Errorf("%q: String() = %q", tc.in, w.String())
		}
	}
}

// 2026-12-07 is a Monday.
func TestWindowContainsUTC(t *testing.T) {
	for _, tc := range []struct {
		window string
		at     string
		want   bool
	}{
		// Every day.
		{"02:00-04:00 UTC", "2026-12-07T02:00:00Z", true},
		{"02:00-04:00 UTC", "2026-12-12T03:59:59Z", true},
		{"02:00-04:00 UTC", "2026-12-07T04:00:00Z", false},
		{"02:00-04:00 UTC", "2026-12-07T01:59:59Z", false},
		// Weekday range and list.
		{"Mon-Fri 02:00-04:00 UTC", "2026-12-11T03:00:00Z", true},  // Fri
		{"Mon-Fri 02:00-04:00 UTC", "2026-12-12T03:00:00Z", false}, // Sat
		{"Sat,Sun 02:00-04:00 UTC", "2026-12-13T03:00:00Z", true},  // Sun
		{"Sat,Sun 02:00-04:00 UTC", "2026-12-07T03:00:00Z", false}, // Mon
		{"Sat-Mon 02:00-04:00 UTC", "2026-12-07T03:00:00Z", true},  // Mon, wrapped range
		{"Sat-Mon 02:00-04:00 UTC", "2026-12-08T03:00:00Z", false}, // Tue
		// Overnight wrap belongs to the day it starts on.
		{"Fri 23:00-02:00 UTC", "2026-12-11T23:00:00Z", true},  // Fri evening
		{"Fri 23:00-02:00 UTC", "2026-12-11T23:59:59Z", true},  // Fri, just before midnight
		{"Fri 23:00-02:00 UTC", "2026-12-12T00:00:00Z", true},  // Sat, midnight
		{"Fri 23:00-02:00 UTC", "2026-12-12T01:59:00Z", true},  // Sat morning
		{"Fri 23:00-02:00 UTC", "2026-12-12T02:00:00Z", false}, // Sat, end
		{"Fri 23:00-02:00 UTC", "2026-12-11T01:00:00Z", false}, // Fri morning: Thursday's part
		{"Fri 23:00-02:00 UTC", "2026-12-12T23:30:00Z", false}, // Sat evening
		{"Fri 23:00-02:00 UTC", "2026-12-11T22:59:59Z", false},
		{"22:00-00:00 UTC", "2026-12-11T23:59:59Z", true},
		{"22:00-00:00 UTC", "2026-12-12T00:00:00Z", false},
		{"00:00-01:00 UTC", "2026-12-12T00:00:00Z", true},
	} {
		if got := mustWindow(t, tc.window).Contains(utc(tc.at)); got != tc.want {
			t.Errorf("%q.Contains(%s) = %v, want %v", tc.window, tc.at, got, tc.want)
		}
	}
}

// The same instant against the same wall-clock span in different zones.
func TestWindowZones(t *testing.T) {
	at := utc("2026-12-07T01:30:00Z") // 02:30 in Berlin (CET), 10:30 in Tokyo
	for _, tc := range []struct {
		window string
		want   bool
	}{
		{"02:00-03:00 UTC", false},
		{"02:00-03:00 Europe/Berlin", true},
		{"10:00-11:00 Asia/Tokyo", true},
		{"02:00-03:00 Asia/Tokyo", false},
	} {
		if got := mustWindow(t, tc.window).Contains(at); got != tc.want {
			t.Errorf("%q.Contains = %v, want %v", tc.window, got, tc.want)
		}
	}
	// Local follows time.Local, also when it is the default.
	lt := at.In(time.Local)
	start := lt.Add(-time.Minute).Format("15:04")
	end := lt.Add(2 * time.Minute).Format("15:04")
	for _, s := range []string{start + "-" + end, start + "-" + end + " Local"} {
		w := mustWindow(t, s)
		if w.loc != time.Local || !w.Contains(at) {
			t.Errorf("%q: loc %v contains %v", s, w.loc, w.Contains(at))
		}
	}
}

// Europe/Berlin 2026: spring forward on Sun 29 March at 02:00 CET (01:00Z)
// to 03:00 CEST; fall back on Sun 25 October at 03:00 CEST (01:00Z) to
// 02:00 CET.
func TestWindowDSTBerlin(t *testing.T) {
	_ = berlin(t)
	contains := []struct {
		window, at string
		want       bool
	}{
		// Spring forward: 02:00-03:00 does not exist that day.
		{"02:00-03:00 Europe/Berlin", "2026-03-29T00:59:00Z", false}, // 01:59 CET
		{"02:00-03:00 Europe/Berlin", "2026-03-29T01:00:00Z", false}, // 03:00 CEST
		{"02:30-04:00 Europe/Berlin", "2026-03-29T01:00:00Z", true},  // 03:00 CEST
		{"02:30-04:00 Europe/Berlin", "2026-03-29T00:59:00Z", false},
		{"02:00-03:00 Europe/Berlin", "2026-03-30T00:30:00Z", true}, // 02:30 CEST next day
		// Fall back: both passes through 02:00-03:00 are inside.
		{"02:00-03:00 Europe/Berlin", "2026-10-25T00:00:00Z", true},  // 02:00 CEST
		{"02:00-03:00 Europe/Berlin", "2026-10-25T00:59:00Z", true},  // 02:59 CEST
		{"02:00-03:00 Europe/Berlin", "2026-10-25T01:00:00Z", true},  // 02:00 CET
		{"02:00-03:00 Europe/Berlin", "2026-10-25T01:59:00Z", true},  // 02:59 CET
		{"02:00-03:00 Europe/Berlin", "2026-10-25T02:00:00Z", false}, // 03:00 CET
	}
	for _, tc := range contains {
		if got := mustWindow(t, tc.window).Contains(utc(tc.at)); got != tc.want {
			t.Errorf("%q.Contains(%s) = %v, want %v", tc.window, tc.at, got, tc.want)
		}
	}
	next := []struct{ window, from, want string }{
		// Spring forward: a window wholly inside the gap is skipped that day.
		{"02:00-03:00 Europe/Berlin", "2026-03-28T12:00:00Z", "2026-03-30T00:00:00Z"},
		{"Sun 02:00-02:30 Europe/Berlin", "2026-03-28T12:00:00Z", "2026-04-05T00:00:00Z"},
		// A window starting in the gap opens when the clock jumps.
		{"02:30-04:00 Europe/Berlin", "2026-03-28T12:00:00Z", "2026-03-29T01:00:00Z"},
		{"02:00-03:01 Europe/Berlin", "2026-03-28T12:00:00Z", "2026-03-29T01:00:00Z"},
		// Ordinary days around it.
		{"02:00-03:00 Europe/Berlin", "2026-03-27T12:00:00Z", "2026-03-28T01:00:00Z"},
		// Fall back: the first pass opens the window; the second is no new start.
		{"02:00-03:00 Europe/Berlin", "2026-10-24T12:00:00Z", "2026-10-25T00:00:00Z"},
		{"02:00-03:00 Europe/Berlin", "2026-10-25T00:30:00Z", "2026-10-26T01:00:00Z"},
		{"02:30-03:30 Europe/Berlin", "2026-10-24T12:00:00Z", "2026-10-25T00:30:00Z"},
		// Overnight across the change.
		{"23:00-04:00 Europe/Berlin", "2026-03-28T23:00:00Z", "2026-03-29T21:00:00Z"},
	}
	for _, tc := range next {
		if got := mustWindow(t, tc.window).NextStart(utc(tc.from)); !got.Equal(utc(tc.want)) {
			t.Errorf("%q.NextStart(%s) = %s, want %s", tc.window, tc.from, got.UTC().Format(time.RFC3339), tc.want)
		}
	}
}

func TestWindowNextStartUTC(t *testing.T) {
	for _, tc := range []struct{ window, from, want string }{
		{"Mon-Fri 02:00-04:00 UTC", "2026-12-07T02:00:00Z", "2026-12-07T02:00:00Z"}, // at the start: now
		{"Mon-Fri 02:00-04:00 UTC", "2026-12-07T02:00:01Z", "2026-12-08T02:00:00Z"}, // inside: the next one
		{"Mon-Fri 02:00-04:00 UTC", "2026-12-11T03:00:00Z", "2026-12-14T02:00:00Z"}, // Fri -> Mon
		{"Mon-Fri 02:00-04:00 UTC", "2026-12-12T00:00:00Z", "2026-12-14T02:00:00Z"}, // Sat -> Mon
		{"Mon-Fri 02:00-04:00 UTC", "2026-12-07T01:00:00Z", "2026-12-07T02:00:00Z"},
		{"Fri 23:00-02:00 UTC", "2026-12-12T01:00:00Z", "2026-12-18T23:00:00Z"}, // inside Friday's: next Friday
		{"Fri 23:00-02:00 UTC", "2026-12-11T22:00:00Z", "2026-12-11T23:00:00Z"},
		{"02:00-04:00 Asia/Tokyo", "2026-12-07T00:00:00Z", "2026-12-07T17:00:00Z"},
		{"Mon 02:00-04:00 Asia/Tokyo", "2026-12-06T16:00:00Z", "2026-12-06T17:00:00Z"}, // Mon in Tokyo, Sun in UTC
	} {
		if got := mustWindow(t, tc.window).NextStart(utc(tc.from)); !got.Equal(utc(tc.want)) {
			t.Errorf("%q.NextStart(%s) = %s, want %s", tc.window, tc.from, got.UTC().Format(time.RFC3339), tc.want)
		}
	}
}

// TestWindowNextStartMatchesContains checks NextStart against a minute-by-
// minute scan of Contains across DST changes (Europe/Berlin at 02:00/03:00,
// America/Havana at midnight): the result is always the first minute at or
// after t where the window turns open.
func TestWindowNextStartMatchesContains(t *testing.T) {
	_ = berlin(t)
	cases := []struct {
		periods []string // scan starts; each scan covers five weeks
		windows []string
	}{
		{
			[]string{"2026-03-15T00:00:00Z", "2026-10-11T00:00:00Z", "2026-07-01T00:00:00Z"},
			[]string{
				"02:00-03:00 Europe/Berlin", "02:30-04:00 Europe/Berlin", "Sun 02:00-02:30 Europe/Berlin",
				"Sat,Sun 23:00-02:30 Europe/Berlin", "Sat 23:00-02:30 Europe/Berlin", "Mon-Fri 01:00-02:15 Europe/Berlin",
				"00:00-00:30 Europe/Berlin", "02:59-03:00 Europe/Berlin", "Sun 03:00-02:00 Europe/Berlin",
				"Sun 01:30-03:30 Europe/Berlin", "Mon-Fri 02:00-04:00 UTC",
			},
		},
		{
			[]string{"2026-03-01T00:00:00Z", "2026-10-25T00:00:00Z"},
			[]string{
				"00:00-00:30 America/Havana", "23:30-00:30 America/Havana", "Sun 00:15-02:00 America/Havana",
				"Sat 22:00-00:10 America/Havana",
			},
		},
	}
	for _, c := range cases {
		for _, period := range c.periods {
			from := utc(period)
			to := from.Add(5 * 7 * 24 * time.Hour)
			for _, s := range c.windows {
				w := mustWindow(t, s)
				var opens []time.Time
				prev := w.Contains(from.Add(-time.Minute))
				for m := from; m.Before(to); m = m.Add(time.Minute) {
					cur := w.Contains(m)
					if cur && !prev {
						opens = append(opens, m)
					}
					prev = cur
				}
				i := 0
				for at := from; at.Before(to.Add(-15 * 24 * time.Hour)); at = at.Add(37 * time.Minute) {
					for i < len(opens) && opens[i].Before(at) {
						i++
					}
					got := w.NextStart(at)
					if i >= len(opens) || !got.Equal(opens[i]) {
						want := "none"
						if i < len(opens) {
							want = opens[i].UTC().Format(time.RFC3339)
						}
						t.Fatalf("%q.NextStart(%s) = %s, scan says %s", s, at.UTC().Format(time.RFC3339), got.UTC().Format(time.RFC3339), want)
					}
				}
			}
		}
	}
}
