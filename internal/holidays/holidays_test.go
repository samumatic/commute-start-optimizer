package holidays

import (
	"testing"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/geo"
)

func TestEaster(t *testing.T) {
	for y, want := range map[int]string{2024: "2024-03-31", 2025: "2025-04-20", 2026: "2026-04-05", 2027: "2027-03-28", 2038: "2038-04-25"} {
		if got := easter(y).Format("2006-01-02"); got != want {
			t.Errorf("easter(%d) = %s, want %s", y, got, want)
		}
	}
}

func TestName(t *testing.T) {
	cases := []struct{ date, state, want string }{
		{"2026-12-25", "NW", "Christmas Day"},
		{"2026-12-24", "NW", ""},
		{"2026-04-03", "NW", "Good Friday"},
		{"2026-04-06", "NW", "Easter Monday"},
		{"2026-05-14", "NW", "Ascension Day"},
		{"2026-05-25", "NW", "Whit Monday"},
		{"2026-06-04", "NW", "Corpus Christi"},
		{"2026-06-04", "NI", ""},
		{"2026-11-01", "NW", "All Saints' Day"},
		{"2026-10-31", "NW", ""},
		{"2026-10-31", "NI", "Reformation Day"},
		{"2017-10-31", "NI", ""}, // nationwide only in 2017, not a state rule yet
		{"2026-01-06", "BY", "Epiphany"},
		{"2026-03-08", "BE", "International Women's Day"},
		{"2022-03-08", "MV", ""},
		{"2026-11-18", "SN", "Day of Repentance and Prayer"},
		{"2025-11-19", "SN", "Day of Repentance and Prayer"},
		{"2026-09-20", "TH", "World Children's Day"},
		{"2026-08-15", "SL", "Assumption Day"},
		{"2026-12-25", "", ""},
		{"2026-07-01", "NW", ""},
	}
	for _, c := range cases {
		if got := Name(c.date, c.state); got != c.want {
			t.Errorf("Name(%s, %s) = %q, want %q", c.date, c.state, got, c.want)
		}
	}
}

func TestState(t *testing.T) {
	cases := []struct {
		lat, lon float64
		want     string
	}{
		{51.614, 7.197, "NW"},  // Recklinghausen
		{50.938, 6.960, "NW"},  // Köln
		{52.520, 13.405, "BE"}, // Berlin, inside Brandenburg's outline
		{52.396, 13.058, "BB"}, // Potsdam
		{53.075, 8.807, "HB"},  // Bremen, inside Lower Saxony's outline
		{53.551, 9.993, "HH"},  // Hamburg
		{48.137, 11.575, "BY"}, // München
		{48.775, 9.182, "BW"},  // Stuttgart
		{50.110, 8.682, "HE"},  // Frankfurt
		{51.050, 13.738, "SN"}, // Dresden
		{54.323, 10.123, "SH"}, // Kiel
		{54.090, 12.140, "MV"}, // Rostock
		{51.312, 9.480, "HE"},  // Kassel
		{51.534, 9.934, "NI"},  // Göttingen
		{48.857, 2.352, ""},    // Paris
		{52.370, 4.895, ""},    // Amsterdam
	}
	for _, c := range cases {
		if got := State(geo.Point{Lat: c.lat, Lon: c.lon}); got != c.want {
			t.Errorf("State(%v, %v) = %q, want %q", c.lat, c.lon, got, c.want)
		}
	}
}

func TestRoute(t *testing.T) {
	c := Route("51.614,7.197", "50.938,6.960")
	if len(c.States) != 1 || c.States[0] != "NW" {
		t.Fatalf("states = %v", c.States)
	}
	if got := c.Holiday(time.Date(2026, 11, 1, 7, 0, 0, 0, time.Local)); got != "All Saints' Day" {
		t.Errorf("1 Nov = %q", got)
	}
	// across a state border: a holiday at either end counts
	x := Route("51.534,9.934", "51.312,9.480") // Göttingen (NI) -> Kassel (HE)
	if got := x.HolidayOn("2026-10-31"); got != "Reformation Day" {
		t.Errorf("31 Oct NI->HE = %q", got)
	}
	if got := x.HolidayOn("2026-06-04"); got != "Corpus Christi" {
		t.Errorf("Corpus Christi NI->HE = %q", got)
	}
	if got := Route("Hauptstraße 1", "52.370,4.895").HolidayOn("2026-12-25"); got != "" {
		t.Errorf("no German end: %q", got)
	}
}
