package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestTrafficSamples(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	id, err := st.SaveCommute(ctx, Commute{Name: "Out", Origin: "a", Destination: "b", Weekdays: []time.Weekday{time.Monday}, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 1, 7, 0, 0, 0, time.UTC)
	base := Sample{FetchedAt: now, DepartureAt: now, LocalDate: "2026-12-01", Slot: "07:00", Kind: "observed", Provider: "tomtom",
		CommuteID: id, Origin: "a", Destination: "b", DurationS: 600, Polyline: "p1"}
	two := base
	two.TrafficKnown = true
	two.Traffic = []Slowdown{{Category: "ROAD_WORK", DelayS: 90, SpeedKmh: 40, Polyline: "x"}, {Category: "JAM", DelayS: 30, Polyline: "y"}}
	clear := base
	clear.TrafficKnown, clear.Polyline = true, "p2"
	old := base // before slowdowns were recorded: left out
	for _, s := range []Sample{two, clear, old, two} {
		if err := st.InsertSample(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.TrafficSamples(ctx, now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || len(got[0].Slowdowns) != 2 || len(got[1].Slowdowns) != 0 || len(got[2].Slowdowns) != 2 ||
		got[0].Slowdowns[0].DelayS != 90 || got[0].Slowdowns[1].SpeedKmh != 0 || got[0].CommuteID != id || !got[0].DepartureAt.Equal(now) {
		t.Fatalf("got %+v", got)
	}
	main, err := st.MainRoutes(ctx, now.Add(-time.Hour))
	if err != nil || main[id] != "p1" {
		t.Fatalf("main route %v %v", main, err)
	}
	if err := st.SetRoadworkRoutes(ctx, "rw", map[int64]float64{id: 500}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRoadworkRoutes(ctx, "rw", map[int64]float64{id: 700}); err != nil { // replaces
		t.Fatal(err)
	}
	on, err := st.RoadworkRoutes(ctx)
	if err != nil || len(on["rw"]) != 1 || on["rw"][0] != id {
		t.Fatalf("routes %v %v", on, err)
	}
}
