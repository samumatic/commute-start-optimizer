package report

import (
	"fmt"
	"testing"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/slots"
	"github.com/samumatic/commute-start-optimizer/internal/store"
)

func trip(id int64, name, from, to, days, window string) store.Commute {
	d, _ := slots.ParseWeekdays(days)
	w, _ := slots.ParseWindow(window)
	return store.Commute{ID: id, Name: name, Origin: from, Destination: to, Weekdays: d, Window: w, Enabled: true}
}

func TestFoldPairs(t *testing.T) {
	cs := []store.Commute{
		trip(1, "To work", "A", "B", "Mon,Tue,Wed,Thu,Fri", "07:00-08:00"),
		trip(2, "Football", "A", "C", "Wed", "18:00-19:00"),
		trip(3, "Back home", "B", "A", "Mon,Tue,Wed,Thu,Fri", "16:00-18:00"),
		trip(4, "Late shift home", "B", "A", "Sat", "22:00-23:00"), // a third trip on the route gets its own row
		trip(5, "Airport", "A", "D", "Sun", "05:00-06:00"),
	}
	rows := fold(cs)
	var got []string
	for _, r := range rows {
		got = append(got, fmt.Sprintf("%s %v", r.Name, r.IDs()))
	}
	want := "[Work [1 3] Football [2] Late shift home [4] Airport [5]]"
	if fmt.Sprint(got) != want {
		t.Fatalf("rows %v, want %v", got, want)
	}
	cs[2].Place = "Office" // a stored name on either trip renames the route
	if n := fold(cs)[0].Name; n != "Office" {
		t.Fatalf("place %q", n)
	}
}

func TestNextTrip(t *testing.T) {
	loc := time.UTC
	row := fold([]store.Commute{
		trip(1, "To work", "A", "B", "Mon,Tue,Wed,Thu,Fri", "07:00-08:00"),
		trip(2, "Back home", "B", "A", "Mon,Tue,Wed,Thu,Fri", "16:00-18:00"),
	})[0]
	for at, want := range map[string]int64{
		"2026-12-03 06:00": 1, // Thursday morning
		"2026-12-03 07:30": 1, // inside the window
		"2026-12-03 12:00": 2,
		"2026-12-03 17:59": 2,
		"2026-12-03 21:00": 1, // both done: the trip that starts first
		"2026-12-05 12:00": 1, // Saturday, no trip today
	} {
		now, _ := time.ParseInLocation("2006-01-02 15:04", at, loc)
		if got := nextTrip(row, now).ID; got != want {
			t.Errorf("%s: trip %d, want %d", at, got, want)
		}
	}
	now, _ := time.ParseInLocation("2006-01-02 15:04", "2026-12-03 12:00", loc)
	r := navRows([]store.Commute{row.Trips[0], row.Trips[1]}, now, map[int64]string{2: "16:45"}, 1)[0]
	if r.Href != "c/2" || r.Leave != "16:45" || !r.Current {
		t.Fatalf("row %+v", r)
	}
	sat, _ := time.ParseInLocation("2006-01-02 15:04", "2026-12-05 12:00", loc)
	if r := navRows(row.Trips, sat, nil, 0)[0]; r.Leave != "" {
		t.Fatalf("no trip on Saturday, got %q", r.Leave)
	}
}

func TestNavListLong(t *testing.T) {
	now, _ := time.ParseInLocation("2006-01-02 15:04", "2026-12-03 06:00", time.UTC) // Thursday
	var cs []store.Commute
	for i := range 10 {
		days := "Thu"
		if i%2 == 1 {
			days = "Sat"
		}
		cs = append(cs, trip(int64(i+1), fmt.Sprintf("Place %d", i+1), fmt.Sprint("o", i), fmt.Sprint("d", i), days, "07:00-08:00"))
	}
	l := newNavList(navRows(cs, now, nil, 2), "")
	if !l.Filter || len(l.Rows) != 5 || len(l.Other) != 5 || !l.Open {
		t.Fatalf("list: filter %v, %d today, %d other, open %v", l.Filter, len(l.Rows), len(l.Other), l.Open)
	}
	if p := l.Pinned(); p[0].Key() != 2 || len(p) != 10 {
		t.Fatalf("pinned %v", p[0].Name)
	}
	// the server-side filter keeps the current row
	l = newNavList(navRows(cs, now, nil, 2), "place 3")
	if len(l.Rows) != 1 || l.Rows[0].Key() != 3 || len(l.Other) != 1 || l.Other[0].Key() != 2 {
		t.Fatalf("filtered: %+v %+v", l.Rows, l.Other)
	}
	// a short list has no filter and no fold
	l = newNavList(navRows(cs[:4], now, nil, 0), "place 3")
	if l.Filter || len(l.Rows) != 4 || len(l.Other) != 0 {
		t.Fatalf("short: %+v", l)
	}
}

func TestPlaceName(t *testing.T) {
	for in, want := range map[string]string{"To work": "Work", "to the gym": "The gym", "Football": "Football", "To ": "To"} {
		if got := placeName(store.Commute{Name: in}); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
