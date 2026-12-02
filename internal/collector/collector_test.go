package collector

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/config"
	"github.com/samumatic/commute-start-optimizer/internal/provider"
	"github.com/samumatic/commute-start-optimizer/internal/slots"
	"github.com/samumatic/commute-start-optimizer/internal/store"
)

type fake struct {
	calls []provider.Request
	fail  bool
}

func (f *fake) Name() string { return "google" }
func (f *fake) Route(_ context.Context, r provider.Request) (*provider.Result, error) {
	f.calls = append(f.calls, r)
	if f.fail {
		return nil, errors.New("boom")
	}
	return &provider.Result{DurationS: 3600, DistanceM: 100000, Polyline: "_p~iF~ps|U_ulLnnqC", Raw: []byte(`{}`)}, nil
}

func setup(t *testing.T, now time.Time) (*Collector, *fake, *store.Store) {
	t.Helper()
	cfg, err := config.LoadWith(map[string]string{"COMMUTE_HOME": "home", "COMMUTE_WORK": "work", "GOOGLE_MAPS_API_KEY": "k"})
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	f := &fake{}
	c := New(cfg, st)
	c.Providers = []provider.Provider{f}
	c.Now = func() time.Time { return now }
	return c, f, st
}

func TestDue(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Berlin")
	wed := time.Date(2026, 12, 2, 0, 0, 0, 0, loc) // a Wednesday
	c, _, _ := setup(t, wed)
	at := func(h, m int) []Job { return c.Due(wed.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute)) }

	if j := at(5, 0); len(j) != 1 || j[0].Direction != slots.ToWork || j[0].Kind != "observed" {
		t.Fatalf("05:00: %+v", j)
	}
	if j := at(5, 5); len(j) != 0 {
		t.Fatalf("05:05 off-slot: %+v", j)
	}
	if j := at(17, 10); len(j) != 1 || j[0].Direction != slots.ToHome {
		t.Fatalf("17:10: %+v", j)
	}
	// predict at 03:00: all 50 slots of the day are in the future
	c.Now = func() time.Time { return wed.Add(3 * time.Hour) }
	if j := at(3, 0); len(j) != 50 || j[0].Kind != "predicted" {
		t.Fatalf("03:00: %d jobs", len(j))
	}
	sat := wed.AddDate(0, 0, 3)
	if j := c.Due(sat.Add(5 * time.Hour)); len(j) != 0 {
		t.Fatalf("saturday: %+v", j)
	}
}

func TestDayJobsSkipsPast(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Berlin")
	now := time.Date(2026, 12, 2, 8, 55, 0, 0, loc)
	c, _, _ := setup(t, now)
	// morning slots after 08:55: only 09:00; evening: all 25
	if j := c.DayJobs(now, "predicted"); len(j) != 26 {
		t.Fatalf("got %d", len(j))
	}
}

func TestRunStoresAndCaps(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Berlin")
	now := time.Date(2026, 12, 2, 7, 0, 0, 0, loc)
	c, f, st := setup(t, now)
	c.Cfg.GoogleDailyCap = 2
	ctx := context.Background()
	c.Run(ctx, []Job{{slots.ToWork, now, "observed"}, {slots.ToHome, now, "predicted"}, {slots.ToWork, now, "observed"}})
	if len(f.calls) != 2 {
		t.Fatalf("cap not enforced: %d calls", len(f.calls))
	}
	if f.calls[0].Origin != "home" || f.calls[1].Origin != "work" {
		t.Fatalf("directions: %+v", f.calls)
	}
	if !f.calls[0].Departure.IsZero() || f.calls[1].Departure.IsZero() {
		t.Fatalf("observed must be live, predicted must carry departure: %+v", f.calls)
	}
	pts, err := st.Points(ctx, "google", "observed")
	if err != nil || len(pts) != 1 || pts[0].Slot != "07:00" || pts[0].Weekday != time.Wednesday || pts[0].DurationS != 3600 {
		t.Fatalf("points %+v err %v", pts, err)
	}
	// failures are stored too, but are not report points
	f.fail = true
	c.Cfg.GoogleDailyCap = 10
	c.Run(ctx, []Job{{slots.ToWork, now, "observed"}})
	pts, _ = st.Points(ctx, "google", "observed")
	if len(pts) != 1 {
		t.Fatalf("failed sample leaked into points: %d", len(pts))
	}
}

func TestRefreshPicksUpNewSettings(t *testing.T) {
	c, _, _ := setup(t, time.Now())
	live := config.NewLive(c.Cfg)
	c.Live = live
	c.refresh()
	if len(c.Providers) != 1 { // fake still in place: nothing changed
		t.Fatal("providers rebuilt without a change")
	}
	next, err := config.LoadWith(map[string]string{"GOOGLE_MAPS_API_KEY": "k", "TOMTOM_API_KEY": "t", "COMMUTE_STEP": "20m"})
	if err != nil {
		t.Fatal(err)
	}
	live.Set(next)
	c.refresh()
	if c.Cfg.Step != 20*time.Minute || len(c.Providers) != 2 || c.Providers[1].Name() != "tomtom" {
		t.Fatalf("got step %v, %d providers", c.Cfg.Step, len(c.Providers))
	}
}
