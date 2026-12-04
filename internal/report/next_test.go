package report

import (
	"testing"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/slots"
	"github.com/samumatic/commute-start-optimizer/internal/store"
)

func TestNextDay(t *testing.T) {
	days, _ := slots.ParseWeekdays("Mon,Tue,Wed,Thu,Fri")
	w, _ := slots.ParseWindow("06:30-08:30")
	cm := store.Commute{Weekdays: days, Window: w}
	loc := time.UTC
	for _, c := range []struct {
		now  time.Time
		want string
	}{
		{time.Date(2026, 12, 3, 7, 0, 0, 0, loc), "today, Thu 3 Dec"},      // inside today's window
		{time.Date(2026, 12, 3, 23, 28, 0, 0, loc), "tomorrow, Fri 4 Dec"}, // window over
		{time.Date(2026, 12, 4, 9, 0, 0, 0, loc), "Mon 7 Dec"},             // Friday after the window: Monday next
	} {
		d, ok := nextDay(cm, c.now)
		if got := dayLabel(d, c.now); !ok || got != c.want {
			t.Errorf("%v: %q, want %q", c.now, got, c.want)
		}
	}
}

func TestDaysText(t *testing.T) {
	for in, want := range map[string]string{
		"Mon,Tue,Wed,Thu,Fri": "Mon–Fri", "Mon,Tue,Wed,Thu": "Mon–Thu", "Mon,Wed,Fri": "Mon, Wed, Fri",
		"Mon,Tue": "Mon, Tue", "Sat,Sun": "weekends", "Mon,Tue,Wed,Fri": "Mon–Wed, Fri",
	} {
		days, _ := slots.ParseWeekdays(in)
		if got := daysText(days); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

func TestOthersAndTrend(t *testing.T) {
	rec := func(d time.Weekday, m float64) Recommendation { return Recommendation{Weekday: d, Median: m} }
	recs := []Recommendation{rec(time.Monday, 52), rec(time.Tuesday, 54), rec(time.Wednesday, 52), rec(time.Thursday, 53), rec(time.Friday, 49)}
	if got := othersText(recs[4], recs); got != "Mon–Thu take 3–5 min longer" {
		t.Errorf("others: %q", got)
	}
	if got := othersText(recs[1], recs); got != "Mon, Wed–Fri are 1–5 min quicker" {
		t.Errorf("others, slowest day: %q", got)
	}
	ms := []MonthStat{{Month: "2026-10", Stat: Stat{Mean: 50}}, {Month: "2026-11", Stat: Stat{Mean: 52}}}
	if got := trendText(ms); got != "November was 2 min slower than October" {
		t.Errorf("trend: %q", got)
	}
	if got := ms[0].MonthFmt(); got != "Oct 2026" {
		t.Errorf("month: %q", got)
	}
}

func TestNextMovesOnOncePickPassed(t *testing.T) {
	days, _ := slots.ParseWeekdays("Mon,Tue,Wed,Thu,Fri")
	w, _ := slots.ParseWindow("06:30-08:30")
	cm := store.Commute{Weekdays: days, Window: w}
	var recs []Recommendation
	for d := time.Monday; d <= time.Friday; d++ {
		recs = append(recs, Recommendation{Weekday: d, Slot: "07:10", Median: 40})
	}
	loc := time.UTC
	for _, c := range []struct {
		now      time.Time
		want, at string
	}{
		{time.Date(2026, 12, 3, 6, 50, 0, 0, loc), "today, Thu 3 Dec", "2026-12-03T07:10:00Z"},
		{time.Date(2026, 12, 3, 7, 10, 30, 0, loc), "today, Thu 3 Dec", "2026-12-03T07:10:00Z"},   // the minute itself
		{time.Date(2026, 12, 3, 7, 40, 0, 0, loc), "tomorrow, Fri 4 Dec", "2026-12-04T07:10:00Z"}, // window open, pick passed
		{time.Date(2026, 12, 4, 7, 40, 0, 0, loc), "Mon 7 Dec", "2026-12-07T07:10:00Z"},           // Friday: Monday next
	} {
		n := newNext(cm, recs, nil, c.now)
		if n == nil || n.When != c.want || n.LeaveAt() != c.at {
			t.Errorf("%v: %+v, want %q at %s", c.now, n, c.want, c.at)
		}
	}
}
