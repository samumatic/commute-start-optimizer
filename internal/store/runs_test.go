package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestRunsCallsAndLastSamples(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	t0 := time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)

	if err := st.SetRun(ctx, "roadworks", Run{At: t0, OK: false, Detail: "down"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRun(ctx, "roadworks", Run{At: t0.Add(time.Hour), OK: true, Detail: "3 on commute routes"}); err != nil {
		t.Fatal(err)
	}
	runs, err := st.Runs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if r := runs["roadworks"]; len(runs) != 1 || !r.OK || r.Detail != "3 on commute routes" || !r.At.Equal(t0.Add(time.Hour)) {
		t.Fatalf("runs: %+v", runs)
	}

	for i := 0; i < 3; i++ {
		if err := st.TakeCall(ctx, "2026-12-07", "google", 10); err != nil {
			t.Fatal(err)
		}
	}
	if calls, err := st.CallsOn(ctx, "2026-12-07"); err != nil || calls["google"] != 3 || calls["tomtom"] != 0 {
		t.Fatalf("calls: %v %v", calls, err)
	}

	// the newest sample of a kind decides, with its error
	for _, s := range []Sample{
		{FetchedAt: t0, Kind: "observed", Provider: "google", Error: "HTTP 403"},
		{FetchedAt: t0.Add(10 * time.Minute), Kind: "observed", Provider: "google", DurationS: 60},
		{FetchedAt: t0.Add(20 * time.Minute), Kind: "observed", Provider: "tomtom", Error: "HTTP 429"},
		{FetchedAt: t0.Add(30 * time.Minute), Kind: "predicted", Provider: "google", DurationS: 60},
	} {
		s.DepartureAt, s.LocalDate, s.Slot = s.FetchedAt, "2026-12-07", "05:00"
		if err := st.InsertSample(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	last, err := st.LastSamples(ctx, "observed")
	if err != nil {
		t.Fatal(err)
	}
	if g := last["google"]; !g.OK || !g.At.Equal(t0.Add(10*time.Minute)) {
		t.Fatalf("google: %+v", g)
	}
	if tt := last["tomtom"]; tt.OK || tt.Detail != "HTTP 429" {
		t.Fatalf("tomtom: %+v", tt)
	}
	if p, _ := st.LastSamples(ctx, "predicted"); len(p) != 1 || !p["google"].OK {
		t.Fatalf("predicted: %+v", p)
	}
}
