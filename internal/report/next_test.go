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

func TestNextBorrowsNearestSampledDay(t *testing.T) {
	// A fresh commute sampled on Thursday and Friday only: on Friday afternoon the next trip is Monday,
	// which has no drives yet, so Friday's pick stands in and says so.
	days, _ := slots.ParseWeekdays("Mon,Tue,Wed,Thu,Fri")
	w, _ := slots.ParseWindow("05:00-09:00")
	cm := store.Commute{Weekdays: days, Window: w}
	recs := []Recommendation{{Weekday: time.Thursday, Slot: "07:10", Median: 70}, {Weekday: time.Friday, Slot: "07:20", Median: 68}}
	n := newNext(cm, recs, nil, time.Date(2026, 12, 4, 15, 9, 0, 0, time.UTC))
	if n == nil || n.When != "Mon 7 Dec" || n.Day != "Monday" || n.From != "Friday" || n.Rec.Slot != "07:20" || n.LeaveAt() != "2026-12-07T07:20:00Z" {
		t.Fatalf("%+v", n)
	}
	// Thursday morning uses Thursday's own pick
	if n := newNext(cm, recs, nil, time.Date(2026, 12, 3, 6, 0, 0, 0, time.UTC)); n == nil || n.From != "" || n.Rec.Slot != "07:10" {
		t.Fatalf("own day: %+v", n)
	}
	if n := newNext(cm, nil, nil, time.Date(2026, 12, 3, 6, 0, 0, 0, time.UTC)); n != nil {
		t.Fatalf("no data: %+v", n)
	}
}

func TestNextSkipsPublicHoliday(t *testing.T) {
	days, _ := slots.ParseWeekdays("Mon,Tue,Wed,Thu,Fri")
	w, _ := slots.ParseWindow("06:30-08:30")
	cm := store.Commute{Weekdays: days, Window: w, Origin: "51.614,7.197", Destination: "50.938,6.960"}
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC) // Thu after the window; Fri is Christmas Day
	d, ok := nextDay(cm, now)
	if got := dayLabel(d, now); !ok || got != "Mon 28 Dec" {
		t.Fatalf("next day %q", got)
	}
	if got := skippedHoliday(cm, now, d); got != "Fri 25 Dec is Christmas Day" {
		t.Errorf("skip %q", got)
	}
	if got := skippedHoliday(cm, now.AddDate(0, 0, -2), now); got != "" {
		t.Errorf("no holiday passed: %q", got)
	}
}

func TestWorkdaysDropsHolidays(t *testing.T) {
	cm := store.Commute{Origin: "51.614,7.197", Destination: "50.938,6.960"}
	pts := []store.Point{{LocalDate: "2026-12-24"}, {LocalDate: "2026-12-25"}, {LocalDate: "2026-12-28"}}
	kept, dropped := cm.Workdays(pts)
	if dropped != 1 || len(kept) != 2 || kept[1].LocalDate != "2026-12-28" {
		t.Fatalf("kept %v, dropped %d", kept, dropped)
	}
	if kept, dropped := (store.Commute{Origin: "home", Destination: "work"}).Workdays(pts); dropped != 0 || len(kept) != 3 {
		t.Fatalf("text addresses: kept %v, dropped %d", kept, dropped)
	}
}
