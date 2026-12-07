package report

import (
	"fmt"
	"math"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/slots"
	"github.com/samumatic/commute-start-optimizer/internal/store"
)

// nextView is the head of a commute's report: when to leave on the next trip.
type nextView struct {
	When   string         // "today, Thu 3 Dec", "tomorrow, Fri 4 Dec" or "Mon 7 Dec"
	Rec    Recommendation // that day's pick
	Arrive string         // typical arrival when leaving at the pick, with an arrival target
	Others string         // how the commute's other days compare
	Since  string         // month of the first observed drive: "Oct 2026"
	At     time.Time      // the pick as an instant, for the "in 25 min" countdown
	Day    string         // the trip's weekday, "Monday"
	From   string         // the weekday whose pick stands in while the trip's own weekday has no drives
	Skip   string         // a public holiday passed over on the way to the trip: "Fri 25 Dec is Christmas Day"
}

// LeaveAt is At for a <time datetime> and the page's countdown; empty when unknown.
func (n nextView) LeaveAt() string {
	if n.At.IsZero() {
		return ""
	}
	return n.At.Format(time.RFC3339)
}

// Safer is the latest start that is on time 99 of 100 trips, when it is earlier than the pick.
func (n nextView) Safer() *OnTime {
	if s := n.Rec.Sure; s != nil && s.Slot != n.Rec.Slot {
		return s
	}
	return nil
}

// nextDay is the day of commute cm's next trip: today until today's window has ended, else the next
// day it runs.
func nextDay(cm store.Commute, now time.Time) (time.Time, bool) {
	for i := 0; i < 8; i++ {
		d := now.AddDate(0, 0, i)
		if !cm.Runs(d) {
			continue
		}
		if i == 0 && cm.On(d.Weekday()).Window.To < slots.ClockOf(now) {
			continue
		}
		return d, true
	}
	return time.Time{}, false
}

// daysAhead is how many calendar days d is after now.
func daysAhead(d, now time.Time) int {
	y1, m1, d1 := d.Date()
	y2, m2, d2 := now.Date()
	return int(math.Round(time.Date(y1, m1, d1, 0, 0, 0, 0, time.UTC).Sub(time.Date(y2, m2, d2, 0, 0, 0, 0, time.UTC)).Hours() / 24))
}

// dayLabel names a trip day as seen from now: "today, Thu 3 Dec", "tomorrow, Fri 4 Dec", "Mon 7 Dec".
func dayLabel(d, now time.Time) string {
	date := d.Format("Mon 2 Jan")
	switch daysAhead(d, now) {
	case 0:
		return "today, " + date
	case 1:
		return "tomorrow, " + date
	}
	return date
}

// shortDayLabel is dayLabel for small spaces: "Today", "Tomorrow" or "Mon".
func shortDayLabel(d, now time.Time) string {
	switch daysAhead(d, now) {
	case 0:
		return "Today"
	case 1:
		return "Tomorrow"
	}
	return d.Format("Mon")
}

// pickFor is the recommendation of weekday wd in recs. While wd has no drives yet, the nearest earlier
// weekday that has stands in (Friday's for a Monday), and borrowed is true: a fresh commute then
// still answers "when do I leave" from its first days.
func pickFor(recs []Recommendation, wd time.Weekday) (r Recommendation, borrowed, ok bool) {
	for i := 0; i < 7; i++ {
		for _, r := range recs {
			if r.Weekday == (wd+7-time.Weekday(i))%7 {
				return r, i > 0, true
			}
		}
	}
	return Recommendation{}, false, false
}

// othersText compares the pick's drive with the other days' picks: "Mon–Thu take 3–5 min longer".
func othersText(pick Recommendation, recs []Recommendation) string {
	var slower, faster []Recommendation
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, r := range recs {
		if r.Weekday == pick.Weekday {
			continue
		}
		d := r.Median - pick.Median
		if math.Abs(d) < 1 {
			continue
		}
		if d > 0 {
			slower = append(slower, r)
		} else {
			faster = append(faster, r)
		}
		lo, hi = math.Min(lo, math.Abs(d)), math.Max(hi, math.Abs(d))
	}
	span := func() string {
		if math.Round(lo) == math.Round(hi) {
			return fmt.Sprintf("%.0f min", lo)
		}
		return fmt.Sprintf("%.0f–%.0f min", lo, hi)
	}
	days := func(rs []Recommendation) string {
		var ws []time.Weekday
		for _, r := range rs {
			ws = append(ws, r.Weekday)
		}
		return daysText(ws)
	}
	switch {
	case len(slower) == 0 && len(faster) == 0:
		return "About as long"
	case len(faster) == 0:
		return days(slower) + " take " + span() + " longer"
	case len(slower) == 0:
		return days(faster) + " are " + span() + " quicker"
	}
	return fmt.Sprintf("%s slower, %s quicker", days(slower), days(faster))
}

// newNext builds the report head for commute cm from its per-day picks; nil without data for its
// next day. Once today's pick has passed, the head moves on to the next trip day: a "Leave by 07:10"
// at 07:40 helps nobody.
func newNext(cm store.Commute, recs []Recommendation, months []MonthStat, now time.Time) *nextView {
	d, ok := nextDay(cm, now)
	if !ok {
		return nil
	}
	rec, borrowed, ok := pickFor(recs, d.Weekday())
	if !ok {
		return nil
	}
	at := leaveAt(d, rec.Slot)
	if daysAhead(d, now) == 0 && !at.IsZero() && at.Before(now.Truncate(time.Minute)) {
		y, m, dd := now.Date()
		if d, ok = nextDay(cm, time.Date(y, m, dd+1, 0, 0, 0, 0, now.Location())); !ok {
			return nil
		}
		rec, borrowed, _ = pickFor(recs, d.Weekday())
		at = leaveAt(d, rec.Slot)
	}
	n := &nextView{When: dayLabel(d, now), Rec: rec, Others: othersText(rec, recs), At: at, Day: weekdayNames[d.Weekday()],
		Skip: skippedHoliday(cm, now, d)}
	if borrowed {
		n.From = weekdayNames[rec.Weekday]
	}
	for _, s := range rec.Slots {
		if s.Slot == rec.Slot {
			n.Arrive = s.Arrive
		}
	}
	if len(months) > 0 {
		n.Since = monthName(months[0].Month)
	}
	return n
}

// skippedHoliday names the first public holiday on one of the commute's days from now up to the trip
// day d, so the page can say why the next trip is later than usual; "" when none was passed over.
func skippedHoliday(cm store.Commute, now, d time.Time) string {
	for i := 0; i < daysAhead(d, now); i++ {
		day := now.AddDate(0, 0, i)
		if !slots.HasDay(cm.Weekdays, day.Weekday()) {
			continue
		}
		if i == 0 && cm.On(day.Weekday()).Window.To < slots.ClockOf(now) {
			continue
		}
		if h := cm.Holiday(day); h != "" {
			return day.Format("Mon 2 Jan") + " is " + h
		}
	}
	return ""
}

// leaveAt is clock slot ("07:10") on day d, in d's time zone; zero if slot doesn't parse.
func leaveAt(d time.Time, slot string) time.Time {
	c, err := slots.ParseClock(slot)
	if err != nil {
		return time.Time{}
	}
	return c.On(d, d.Location())
}

// monthName turns "2026-10" into "Oct 2026".
func monthName(ym string) string {
	t, err := time.Parse("2006-01", ym)
	if err != nil {
		return ym
	}
	return t.Format("Jan 2006")
}

// MonthFmt is the month as shown: "Oct 2026".
func (m MonthStat) MonthFmt() string { return monthName(m.Month) }

// MonthShort is the month without its year: "Oct".
func (m MonthStat) MonthShort() string {
	t, err := time.Parse("2006-01", m.Month)
	if err != nil {
		return m.Month
	}
	return t.Format("Jan")
}

// trendText states how the latest month compares with the one before.
func trendText(ms []MonthStat) string {
	if len(ms) < 2 {
		return "Average drive per month"
	}
	a, b := ms[len(ms)-2], ms[len(ms)-1]
	name := func(m MonthStat) string {
		t, err := time.Parse("2006-01", m.Month)
		if err != nil {
			return m.Month
		}
		return t.Format("January")
	}
	d := b.Mean - a.Mean
	switch {
	case math.Abs(d) < 1:
		return fmt.Sprintf("Steady: %s about as long as %s", name(b), name(a))
	case d > 0:
		return fmt.Sprintf("%s was %.0f min slower than %s", name(b), d, name(a))
	}
	return fmt.Sprintf("%s was %.0f min quicker than %s", name(b), -d, name(a))
}

// fmtDate is the one way dates are written: "Tue 8 Dec", with the year only when it isn't now's
// ("Fri 2 Apr 2027"), and ", 15:04" when clock is set.
func fmtDate(t, now time.Time, clock bool) string {
	f := "Mon 2 Jan"
	if t.Year() != now.Year() {
		f += " 2006"
	}
	if clock {
		f += ", 15:04"
	}
	return t.Format(f)
}

// noteDrives keeps the date of the newest drive in points for the page head.
func (d *pageData) noteDrives(points []store.Point, now time.Time) {
	for _, p := range points {
		if p.LocalDate > d.lastDate {
			d.lastDate = p.LocalDate
		}
	}
	t, err := time.ParseInLocation("2006-01-02", d.lastDate, now.Location())
	if err != nil {
		return
	}
	switch daysAhead(t, now) {
	case 0:
		d.LastDrive = "today"
	case -1:
		d.LastDrive = "yesterday"
	default:
		d.LastDrive = fmtDate(t, now, false)
	}
}
