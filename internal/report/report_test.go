package report

import (
	"context"
	"io"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/config"
	"github.com/samumatic/commute-start-optimizer/internal/slots"
	"github.com/samumatic/commute-start-optimizer/internal/store"
)

func TestRecommendRespectsTarget(t *testing.T) {
	c := Curve{Slots: []string{"07:00", "07:30", "08:00"}, Stats: map[string]Stat{
		"07:00": {N: 3, Median: 70, P90: 80},
		"07:30": {N: 3, Median: 50, P90: 58}, // 07:30 + 58 = 08:28, fits
		"08:00": {N: 3, Median: 45, P90: 50}, // fastest but 08:00 + 50 = 08:50 > 08:30
	}}
	target, _ := slots.ParseClock("08:30")
	r, ok := Recommend(c, slots.ToWork, &target)
	if !ok || r.Slot != "07:30" || r.Worst != 70 {
		t.Fatalf("got %+v", r)
	}
	r, _ = Recommend(c, slots.ToHome, &target) // target only applies to the morning
	if r.Slot != "08:00" {
		t.Fatalf("got %+v", r)
	}
}

func TestSummarizeAndSeasons(t *testing.T) {
	s := summarize([]int{600, 1200, 1800, 2400, 3000})
	if s.Median != 30 || s.Mean != 30 || s.N != 5 {
		t.Fatalf("got %+v", s)
	}
	for m, want := range map[string]string{"2026-01-15": "Winter", "2026-12-01": "Winter", "2026-07-01": "Summer", "2026-10-01": "Autumn"} {
		if got := Season(m); got != want {
			t.Fatalf("%s: got %s", m, got)
		}
	}
}

func TestIndexRenders(t *testing.T) {
	cfg, err := config.LoadWith(map[string]string{"PUBLIC_REPORT": "on"})
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := httptest.NewServer((&Server{Live: config.NewLive(cfg), Store: st}).Handler())
	defer srv.Close()

	get := func() string {
		resp, err := srv.Client().Get(srv.URL + "/")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("status %d: %s", resp.StatusCode, b)
		}
		return string(b)
	}
	if body := get(); !strings.Contains(body, "Not enough observed data") {
		t.Fatal("empty state missing")
	}

	ctx := context.Background()
	loc := cfg.Location
	for _, day := range []int{1, 2} { // Tue 1 Dec, Wed 2 Dec 2026
		for i, slot := range []string{"07:00", "07:30", "17:10"} {
			dep, _ := time.ParseInLocation("2006-01-02 15:04", "2026-12-0"+string(rune('0'+day))+" "+slot, loc)
			dir := "to_work"
			if slot == "17:10" {
				dir = "to_home"
			}
			for _, kind := range []string{"observed", "predicted"} {
				if err := st.InsertSample(ctx, store.Sample{FetchedAt: dep, DepartureAt: dep, LocalDate: dep.Format("2006-01-02"),
					Weekday: dep.Weekday(), Slot: slot, Kind: kind, Direction: dir, Provider: "google",
					DurationS: 3600 + i*300 + day*60}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	body := get()
	for _, want := range []string{"Best weekday so far:</strong> Tuesday", "<svg", "2026-12", "Winter", "Provider prediction"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q", want)
		}
	}

	resp, err := srv.Client().Get(srv.URL + "/samples.csv")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if lines := strings.Count(string(b), "\n"); lines != 13 {
		t.Fatalf("csv lines %d", lines)
	}
}
