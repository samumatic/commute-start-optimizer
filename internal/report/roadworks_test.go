package report

import (
	"testing"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/geo"
	"github.com/samumatic/commute-start-optimizer/internal/slots"
	"github.com/samumatic/commute-start-optimizer/internal/store"
)

func TestAnalyzeRoadworks(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Berlin")
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, loc)
	// A northbound roadwork in place since November, and a planned one starting on Monday 7 Dec at 06:00.
	active := store.Roadwork{Identifier: "a", Road: "A1", Title: "A1 | X - Y", FirstSeen: now.AddDate(0, 0, -20), Raw: []byte(`{
		"description":["Beginn: 01.11.26 um 00:00 Uhr","Ende: 01.03.27 um 22:00 Uhr"],
		"geometry":{"type":"LineString","coordinates":[[7.0,51.01],[7.0,51.02]]}}`)}
	planned := store.Roadwork{Identifier: "p", Road: "A1", Title: "A1 | Y - Z", FirstSeen: now, Raw: []byte(`{"future":true,
		"description":["Die Baustelle ist zu folgenden Zeiträumen gültig:","07.12.26 von 06:00 bis 10:00 Uhr"],
		"geometry":{"type":"LineString","coordinates":[[7.0,51.03],[7.0,51.04]]}}`)}
	nearby := store.Roadwork{Identifier: "n", Road: "A1", Title: "A1 | Y - X", FirstSeen: now, Raw: []byte(`{}`)}
	win, _ := slots.ParseWindow("06:30-08:00")
	commutes := []store.Commute{{ID: 1, Name: "Out", Weekdays: []time.Weekday{time.Monday}, Window: win}}
	on := map[string][]int64{"a": {1}, "p": {1}}

	queue := geo.Encode([]geo.Point{{Lat: 51.000, Lon: 7.0}, {Lat: 51.0095, Lon: 7.0}}) // ends just before the roadwork
	along := geo.Encode([]geo.Point{{Lat: 51.012, Lon: 7.0}, {Lat: 51.018, Lon: 7.0}})
	south := geo.Encode([]geo.Point{{Lat: 51.018, Lon: 7.0}, {Lat: 51.012, Lon: 7.0}}) // other carriageway
	far := geo.Encode([]geo.Point{{Lat: 51.20, Lon: 7.0}, {Lat: 51.21, Lon: 7.0}})
	at := now.Add(-24 * time.Hour)
	samples := []store.TrafficSample{
		{ID: 1, CommuteID: 1, DepartureAt: at, Slowdowns: []store.Slowdown{{DelayS: 120, Polyline: queue}, {DelayS: 60, Polyline: along}}},
		{ID: 2, CommuteID: 1, DepartureAt: at, Slowdowns: []store.Slowdown{{DelayS: 500, Polyline: south}, {DelayS: 400, Polyline: far}}},
		{ID: 3, CommuteID: 1, DepartureAt: at},
		{ID: 4, CommuteID: 1, DepartureAt: time.Date(2026, 10, 1, 7, 0, 0, 0, loc), Slowdowns: []store.Slowdown{{DelayS: 900, Polyline: along}}}, // before it started
	}
	views, sums := analyzeRoadworks([]store.Roadwork{nearby, planned, active}, on, samples, commutes, now, loc)
	// Active ones first (the delayed one leading), then planned.
	if len(views) != 3 || views[0].Identifier != "a" || views[1].Identifier != "n" || views[2].Identifier != "p" {
		t.Fatalf("order: %s %s %s", views[0].Identifier, views[1].Identifier, views[2].Identifier)
	}
	a, n, p := views[0], views[1], views[2]
	if a.Status != "active" || a.Delay.Trips != 3 || a.Delay.Slowed != 1 || a.Delay.AvgS != 60 || a.Delay.MaxS != 180 {
		t.Fatalf("active: %s %+v", a.Status, a.Delay)
	}
	if a.Progress() < 20 || a.Progress() > 30 || a.When() != "Until 1 Mar 2027 · 3 months left" {
		t.Fatalf("active time: %d%% %q", a.Progress(), a.When())
	}
	if p.Status != "planned" || p.Delay.Known() || p.Clash != "In place during your Out window on Mon 7 Dec" || p.When() != "Starts Mon 7 Dec 2026, 06:00" {
		t.Fatalf("planned: %s %+v %q %q", p.Status, p.Delay, p.Clash, p.When())
	}
	if n.OnRoute() || n.Status != "active" {
		t.Fatalf("nearby: %+v", n)
	}
	// Four trips in all; the one before the roadwork started counts for the trip average with no delay.
	if len(sums) != 1 || sums[0].Trips != 4 || sums[0].AvgS != 45 {
		t.Fatalf("summary %+v", sums)
	}
}
