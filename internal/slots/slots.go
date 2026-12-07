// Package slots turns departure windows into concrete departure times.
package slots

import (
	"fmt"
	"strings"
	"time"
)

// Clock is a wall-clock time of day in minutes after midnight.
type Clock int

func ParseClock(s string) (Clock, error) {
	t, err := time.Parse("15:04", strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("want HH:MM, got %q", s)
	}
	return Clock(t.Hour()*60 + t.Minute()), nil
}

func (c Clock) String() string { return fmt.Sprintf("%02d:%02d", int(c)/60, int(c)%60) }

// On returns the clock time on the calendar day of d, in loc.
func (c Clock) On(d time.Time, loc *time.Location) time.Time {
	d = d.In(loc)
	return time.Date(d.Year(), d.Month(), d.Day(), int(c)/60, int(c)%60, 0, 0, loc)
}

func ClockOf(t time.Time) Clock { return Clock(t.Hour()*60 + t.Minute()) }

// Window is an inclusive range of departure times.
type Window struct{ From, To Clock }

func ParseWindow(s string) (Window, error) {
	a, b, ok := strings.Cut(s, "-")
	if !ok {
		return Window{}, fmt.Errorf("want HH:MM-HH:MM, got %q", s)
	}
	from, err := ParseClock(a)
	if err != nil {
		return Window{}, err
	}
	to, err := ParseClock(b)
	if err != nil {
		return Window{}, err
	}
	if to < from {
		return Window{}, fmt.Errorf("window end before start: %q", s)
	}
	return Window{from, to}, nil
}

// Grid lists the times in the window that are whole multiples of every, counted from midnight, so
// windows that start at different times still share departures.
func (w Window) Grid(every time.Duration) []Clock {
	m := Clock(every / time.Minute)
	if m <= 0 {
		return nil
	}
	var out []Clock
	for c := (w.From + m - 1) / m * m; c <= w.To; c += m {
		out = append(out, c)
	}
	return out
}

// Clocks lists every departure slot in the window, step apart, inclusive of both ends when aligned.
func (w Window) Clocks(step time.Duration) []Clock {
	m := Clock(step / time.Minute)
	var out []Clock
	for c := w.From; c <= w.To; c += m {
		out = append(out, c)
	}
	return out
}

func (w Window) Contains(c Clock) bool { return c >= w.From && c <= w.To }

var dayNames = map[string]time.Weekday{
	"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday,
	"thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday,
}

func ParseWeekdays(s string) ([]time.Weekday, error) {
	var out []time.Weekday
	for _, p := range strings.Split(s, ",") {
		p = strings.ToLower(strings.TrimSpace(p))
		if len(p) < 3 {
			return nil, fmt.Errorf("unknown weekday %q", p)
		}
		d, ok := dayNames[p[:3]]
		if !ok {
			return nil, fmt.Errorf("unknown weekday %q", p)
		}
		out = append(out, d)
	}
	return out, nil
}

func HasDay(days []time.Weekday, d time.Weekday) bool {
	for _, x := range days {
		if x == d {
			return true
		}
	}
	return false
}

func (w Window) String() string { return w.From.String() + "-" + w.To.String() }
