package slots

import (
	"testing"
	"time"
)

func TestWindowClocks(t *testing.T) {
	w, err := ParseWindow("05:00-09:00")
	if err != nil {
		t.Fatal(err)
	}
	c := w.Clocks(10 * time.Minute)
	if len(c) != 25 || c[0].String() != "05:00" || c[24].String() != "09:00" {
		t.Fatalf("got %d slots %v..%v", len(c), c[0], c[len(c)-1])
	}
	if _, err := ParseWindow("09:00-05:00"); err == nil {
		t.Fatal("want error for reversed window")
	}
}

func TestParseWeekdays(t *testing.T) {
	d, err := ParseWeekdays("Mon, wed,Friday")
	if err != nil {
		t.Fatal(err)
	}
	if len(d) != 3 || d[0] != time.Monday || d[1] != time.Wednesday || d[2] != time.Friday {
		t.Fatalf("got %v", d)
	}
	if _, err := ParseWeekdays("Mon,xx"); err == nil {
		t.Fatal("want error")
	}
}

func TestClockOnDST(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Berlin")
	c, _ := ParseClock("08:30")
	// summer (CEST, UTC+2) and winter (CET, UTC+1)
	if got := c.On(time.Date(2026, 7, 1, 12, 0, 0, 0, loc), loc).UTC().Hour(); got != 6 {
		t.Fatalf("summer: got UTC hour %d", got)
	}
	if got := c.On(time.Date(2026, 12, 1, 12, 0, 0, 0, loc), loc).UTC().Hour(); got != 7 {
		t.Fatalf("winter: got UTC hour %d", got)
	}
}

func TestWindowGrid(t *testing.T) {
	w, _ := ParseWindow("06:45-08:30")
	g := w.Grid(30 * time.Minute) // on the half hours from midnight, not from 06:45
	if len(g) != 4 || g[0].String() != "07:00" || g[3].String() != "08:30" {
		t.Fatalf("got %v", g)
	}
}
