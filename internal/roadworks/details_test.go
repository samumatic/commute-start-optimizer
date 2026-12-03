package roadworks

import (
	"testing"
	"time"
)

func TestParseDetailsPhase(t *testing.T) {
	raw := []byte(`{"future":false,"isBlocked":"false","startTimestamp":"2026-05-20T09:00:00+02:00",
	 "impact":{"symbols":["ARROW_DOWN","SEPARATE","ARROW_UP"]},
	 "description":["Zeitraum dieser Bauphase:","Beginn: 20.05.26 um 09:00 Uhr","Ende: 19.05.28 um 22:00 Uhr",
	  "(Ende der Gesamtmaßnahme: 19.05.29)","","A1: Northtown -> Southtown, zwischen 4.2 km hinter AK Eastcross und 0.7 km vor River Bridge",
	  "","Länge: 1.55 km | Max. 80 km/h | Maximale Durchfahrtsbreite: 9.5 m","","River bridge works"],
	 "geometry":{"type":"LineString","coordinates":[[7.0,52.0],[7.01,52.01]]}}`)
	d := ParseDetails(raw)
	if len(d.Windows) != 1 || d.Start().Format("2006-01-02 15:04") != "2026-05-20 09:00" || d.End().Format("2006-01-02 15:04") != "2028-05-19 22:00" {
		t.Fatalf("windows: %+v", d.Windows)
	}
	if d.TotalEnd.Format("2006-01-02") != "2029-05-19" || d.LengthM != 1550 || d.WidthM != 9.5 || d.SpeedKmh != 80 {
		t.Fatalf("got %+v", d)
	}
	if d.Where == "" || len(d.Notes) != 1 || d.Notes[0] != "River bridge works" || len(d.Lanes) != 3 {
		t.Fatalf("text: where %q notes %q lanes %v", d.Where, d.Notes, d.Lanes)
	}
	if len(d.Line) != 2 || d.Line[0].Lat != 52.0 || d.Line[0].Lon != 7.0 {
		t.Fatalf("line: %v", d.Line)
	}
	if !d.ActiveAt(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) || d.ActiveAt(time.Date(2026, 5, 20, 6, 0, 0, 0, time.UTC)) {
		t.Fatal("ActiveAt")
	}
}

func TestParseDetailsDays(t *testing.T) {
	raw := []byte(`{"future":true,"description":["Die Baustelle ist zu folgenden Zeiträumen gültig:",
	 "12.12.26 von 09:00 bis 15:00 Uhr","03.12.26 19:00 bis zum 04.12.26 05:00 Uhr.","14.12.26 von 22:00 bis 05:00 Uhr","",
	 "Die Baustelle gilt nicht an folgenden Tagen:","13.12.26","",
	 "Abfahrt von der A1: AK Eastcross (aus Richtung Westtown)","","Länge: 0.03 km | Maximale Durchfahrtsbreite: 3.5 m"]}`)
	d := ParseDetails(raw)
	if !d.Planned || len(d.Windows) != 3 {
		t.Fatalf("windows: %+v", d.Windows)
	}
	f := func(t time.Time) string { return t.Format("02.01. 15:04") }
	if f(d.Windows[0].From) != "03.12. 19:00" || f(d.Windows[0].To) != "04.12. 05:00" ||
		f(d.Windows[1].From) != "12.12. 09:00" || f(d.Windows[2].To) != "15.12. 05:00" {
		t.Fatalf("windows: %+v", d.Windows)
	}
	if d.LengthM != 30 || d.Where == "" || len(d.Notes) != 0 {
		t.Fatalf("got %+v", d)
	}
}

func TestParseDetailsEvery(t *testing.T) {
	raw := []byte(`{"description":["Die Baustelle ist zu folgenden Zeiträumen gültig:",
	 "Jeden Montag und Freitag zwischen dem 30.11.26 und dem 12.12.26 von 19:00 bis 00:00 Uhr."]}`)
	d := ParseDetails(raw)
	// Mondays 30.11. and 07.12., Fridays 04.12. and 11.12.
	if len(d.Windows) != 4 || d.Windows[0].From.Format("02.01. 15:04") != "30.11. 19:00" || d.End().Format("02.01. 15:04") != "12.12. 00:00" {
		t.Fatalf("windows: %+v", d.Windows)
	}
}
