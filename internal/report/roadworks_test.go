package report

import (
	"strconv"
	"testing"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/geo"
	"github.com/samumatic/commute-start-optimizer/internal/roadworks"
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
	if a.Progress() < 20 || a.Progress() > 30 || a.When() != "Until Mon 1 Mar 2027 · 3 months left" {
		t.Fatalf("active time: %d%% %q", a.Progress(), a.When())
	}
	if p.Status != "planned" || p.Delay.Known() || p.Clash != "In place during your Out window on Mon 7 Dec" || p.When() != "Starts Mon 7 Dec, 06:00" {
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

// A queue running past two adjacent roadworks counts once, at the one where it clears.
func TestRoadworkDelayBottleneck(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Berlin")
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, loc)
	raw := func(a, b float64) []byte {
		return []byte(`{"description":["Beginn: 01.11.26 um 00:00 Uhr","Ende: 01.03.27 um 22:00 Uhr"],
		"geometry":{"type":"LineString","coordinates":[[7.0,` + ftoa(a) + `],[7.0,` + ftoa(b) + `]]}}`)
	}
	first := store.Roadwork{Identifier: "1", Road: "A1", Title: "A1 | X - Y", FirstSeen: now, Raw: raw(51.00, 51.01)}
	head := store.Roadwork{Identifier: "2", Road: "A1", Title: "A1 | Y - Z", FirstSeen: now, Raw: raw(51.01, 51.02)}
	win, _ := slots.ParseWindow("06:30-08:00")
	commutes := []store.Commute{{ID: 1, Name: "Out", Weekdays: []time.Weekday{time.Monday}, Window: win}}
	on := map[string][]int64{"1": {1}, "2": {1}}
	jam := geo.Encode([]geo.Point{{Lat: 51.002, Lon: 7.0}, {Lat: 51.018, Lon: 7.0}})
	samples := []store.TrafficSample{
		{ID: 1, CommuteID: 1, DepartureAt: now.Add(-time.Hour), Slowdowns: []store.Slowdown{{DelayS: 600, Polyline: jam}}},
		{ID: 2, CommuteID: 1, DepartureAt: now.Add(-time.Hour)},
	}
	views, sums := analyzeRoadworks([]store.Roadwork{first, head}, on, samples, commutes, now, loc)
	got := map[string]rwDelay{}
	for _, v := range views {
		got[v.Identifier] = v.Delay
	}
	if d := got["2"]; d.Slowed != 1 || d.AvgS != 300 || d.WhenSlowedS() != 600 || d.SlowedPct() != 50 || d.Severity() != "danger" {
		t.Fatalf("bottleneck: %+v", d)
	}
	if d := got["1"]; d.Slowed != 0 || d.AvgS != 0 {
		t.Fatalf("passed-through roadwork: %+v", d)
	}
	if len(sums) != 1 || sums[0].AvgS != 300 {
		t.Fatalf("summary %+v", sums)
	}
}

func ftoa(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// The timeline lists a commute's roadworks in the order the car meets them, with their km.
func TestTimelines(t *testing.T) {
	route := geo.Encode([]geo.Point{{Lat: 51.0, Lon: 7.0}, {Lat: 51.1, Lon: 7.0}})
	at := func(id string, lat float64) rwView {
		return rwView{Roadwork: store.Roadwork{Identifier: id, Lat: lat, Lon: 7.0}, commuteIDs: []int64{1}}
	}
	views := []rwView{at("far", 51.09), at("near", 51.01), {Roadwork: store.Roadwork{Identifier: "other"}, commuteIDs: []int64{2}}}
	commutes := []store.Commute{{ID: 1, Name: "Out", OriginLabel: "Hauptstr. 1, 12345 Northtown", DestinationLabel: "Southtown"}}
	tls := timelines(views, commutes, map[int64]string{1: route}, map[int64]float64{1: 3000}, []rwSummary{{Commute: "Out", AvgS: 240}})
	if len(tls) != 1 {
		t.Fatalf("timelines: %d", len(tls))
	}
	tl := tls[0]
	if tl.From != "Northtown" || tl.To != "Southtown" || tl.Km != "11 km" || tl.Drive != "50 min" || tl.Avg != "+4 min" {
		t.Fatalf("timeline %+v", tl)
	}
	if len(tl.Stops) != 2 || tl.Stops[0].Identifier != "near" || tl.Stops[0].Km() != "km 1" || tl.Stops[1].Km() != "km 10" {
		t.Fatalf("stops %+v", tl.Stops)
	}
}

func TestShortPlace(t *testing.T) {
	for in, want := range map[string]string{"Am Markt 2, 50667 Town, Germany": "Town", "Northtown": "Northtown", "Köln, Germany": "Köln", "": "Start"} {
		if got := shortPlace(in, "Start"); got != want {
			t.Errorf("shortPlace(%q) = %q, want %q", in, got, want)
		}
	}
}

// Roadworks right after each other on the same road show as one stop; planned ones and other roads stay apart.
func TestMergeStops(t *testing.T) {
	end := func(days int) []byte {
		return []byte(`{"description":["Beginn: 01.11.26 um 00:00 Uhr","Ende: ` + time.Date(2026, 12, 2+days, 0, 0, 0, 0, time.UTC).Format("02.01.06") + ` um 22:00 Uhr"]}`)
	}
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	stop := func(id, road, title, status string, from, to int, slowS float64, raw []byte) rwStop {
		v := rwView{Roadwork: store.Roadwork{Identifier: id, Road: road, Title: road + " | " + title}, Details: roadworks.ParseDetails(raw), Status: status, loc: time.UTC, now: now}
		if slowS > 0 {
			v.Delay = rwDelay{Trips: 10, Slowed: 5, AvgS: slowS / 2}
		}
		return rwStop{rwView: v, FromM: from, ToM: to, Placed: true}
	}
	got := merge([]rwStop{
		stop("a", "A1", "X - Y", "active", 1000, 2000, 60, end(10)),
		stop("b", "A1", "Y - Z", "active", 2500, 3000, 400, end(90)),
		stop("c", "A1", "Z - W", "planned", 3100, 3500, 0, end(5)),
		stop("d", "A2", "W - V", "active", 3600, 4000, 0, end(5)),
		stop("e", "A2", "V - U", "active", 6000, 7000, 0, end(5)),
	})
	if len(got) != 4 || len(got[0].Parts) != 2 || got[0].IDs() != "a b" || got[0].Identifier != "b" {
		t.Fatalf("merged: %d stops, first %+v", len(got), got[0].IDs())
	}
	g := got[0]
	if g.Section() != "X – Z" || g.FromM != 1000 || g.ToM != 3000 || g.Sev() != "danger" || g.TimeVal() != "3 mo" {
		t.Fatalf("group: %q %d-%d %s %s", g.Section(), g.FromM, g.ToM, g.Sev(), g.TimeVal())
	}
	if got[1].Parts != nil || got[2].Parts != nil || got[3].Parts != nil {
		t.Fatal("planned, another road or a gap over 1 km must not merge")
	}
}
