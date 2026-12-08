package collector

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samumatic/wannlos/internal/provider"
	"github.com/samumatic/wannlos/internal/slots"
	"github.com/samumatic/wannlos/internal/store"
)

// tripFake answers with a drive time that depends on the start: quickest at 19:40.
type tripFake struct {
	name  string
	fail  bool
	mu    sync.Mutex
	calls []provider.Request
}

func (f *tripFake) n() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *tripFake) Name() string { return f.name }
func (f *tripFake) Route(_ context.Context, r provider.Request) (*provider.Result, error) {
	f.mu.Lock()
	f.calls = append(f.calls, r)
	f.mu.Unlock()
	if f.fail {
		return nil, &provider.HTTPError{Status: 400, Body: "departure too far ahead"}
	}
	d := 3600
	if !r.Departure.IsZero() {
		m := r.Departure.Hour()*60 + r.Departure.Minute()
		d = 3000 + 10*abs(m-(19*60+40))
	}
	return &provider.Result{DurationS: d, DistanceM: 100000}, nil
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func trip(t *testing.T, c *Collector, st *store.Store, created time.Time) store.Trip {
	t.Helper()
	w, _ := slots.ParseWindow("12:00-21:00")
	tr := store.Trip{UserID: 1, Name: "Way home", Origin: "a", Destination: "b", Day: "2026-12-13", Window: w, Created: created}
	id, err := st.CreateTrip(context.Background(), tr)
	if err != nil {
		t.Fatal(err)
	}
	tr, err = st.TripOf(context.Background(), 1, id)
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func TestPlanTrip(t *testing.T) {
	created := time.Date(2026, 12, 7, 22, 10, 0, 0, berlin(t))
	c, _, st := setup(t, created)
	plan := PlanTrip(c.Cfg, trip(t, c, st, created))
	var got []string
	for _, ch := range plan {
		got = append(got, ch.Label+" "+ch.At.Format("Mon 15:04")+" "+strconv.Itoa(ch.Calls))
	}
	want := []string{"Forecast Mon 22:10 23", "Forecast again Sat 03:00 23", "Forecast on the day Sun 03:00 23", "Live every 30 min Sun 12:00 19"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("plan:\n got %q\nwant %q", got, want)
	}
	// planned three weeks ahead: one more forecast a week before
	early := time.Date(2026, 11, 20, 9, 0, 0, 0, berlin(t))
	if p := PlanTrip(c.Cfg, trip(t, c, st, early)); len(p) != 5 || p[1].Label != "Forecast a week before" || p[1].At.Format("Mon 2 Jan") != "Sun 6 Dec" {
		t.Fatalf("week before: %+v", p)
	}
}

func TestTripForecastRunsOnce(t *testing.T) {
	created := time.Date(2026, 12, 7, 22, 10, 0, 0, berlin(t))
	c, _, st := setup(t, created)
	f := &tripFake{name: "google"}
	c.Providers = []provider.Provider{f}
	ctx := context.Background()
	tr := trip(t, c, st, created)
	if _, ok := DueForecast(c.Cfg, tr, created.Add(time.Minute)); !ok {
		t.Fatal("first forecast not due")
	}
	c.TripForecast(ctx, tr, created.Add(time.Minute))
	// 19 half-hour starts, then 19:20 and 19:40 around the quickest (19:30), 19:50 and 20:10 around 20:00
	if len(f.calls) != 23 {
		t.Fatalf("calls = %d, want 23", len(f.calls))
	}
	xs, err := st.TripSamples(ctx, tr.ID)
	if err != nil || len(xs) != 23 || xs[0].Kind != "predicted" || xs[0].Provider != "google" {
		t.Fatalf("samples %d %+v %v", len(xs), xs, err)
	}
	tr, _ = st.TripOf(ctx, 1, tr.ID)
	for _, at := range []time.Time{created.Add(2 * time.Minute), created.Add(5 * time.Hour)} {
		if _, ok := DueForecast(c.Cfg, tr, at); ok {
			t.Fatalf("forecast due again at %v after it ran", at)
		}
	}
	// a restart in between changes nothing: the check is stored; the next one comes Saturday
	sat := time.Date(2026, 12, 12, 3, 0, 0, 0, berlin(t))
	if ch, ok := DueForecast(c.Cfg, tr, sat.Add(4*time.Hour)); !ok || ch.Label != "Forecast again" {
		t.Fatalf("Saturday check: %+v %v", ch, ok)
	}
	// missed both Saturday's and Sunday's check: one run, not two
	sun := time.Date(2026, 12, 13, 11, 0, 0, 0, berlin(t))
	if ch, ok := DueForecast(c.Cfg, tr, sun); !ok || ch.Label != "Forecast on the day" {
		t.Fatalf("folded check: %+v %v", ch, ok)
	}
}

func TestTripProviderChoice(t *testing.T) {
	now := time.Date(2026, 12, 7, 6, 0, 0, 0, berlin(t)) // a Monday, during the morning window
	c, _, st := setup(t, now)
	ctx := context.Background()
	g, tt := &tripFake{name: "google"}, &tripFake{name: "tomtom"}
	c.Providers = []provider.Provider{g, tt}
	c.Cfg.TomTomKey, c.Cfg.GoogleDailyCap, c.Cfg.TomTomDailyCap = "k", 150, 600
	// the commutes still need 18 + 25 Google requests today; 100 are used: 7 left, a forecast needs 23
	for _, cm := range homeWork(t) {
		cm.ID, cm.Provider = 0, "google"
		if _, err := st.SaveCommute(ctx, cm); err != nil {
			t.Fatal(err)
		}
	}
	for range 100 {
		if err := st.TakeCall(ctx, "2026-12-07", "google", 150); err != nil {
			t.Fatal(err)
		}
	}
	tr := trip(t, c, st, now)
	c.TripForecast(ctx, tr, now)
	if len(g.calls) != 0 || len(tt.calls) != 23 {
		t.Fatalf("google %d, tomtom %d: want the forecast on TomTom", len(g.calls), len(tt.calls))
	}
	// no room anywhere: held back, nothing asked, still due
	c.Cfg.TomTomDailyCap = 30
	tr2 := trip(t, c, st, now)
	tt.calls = nil
	c.TripForecast(ctx, tr2, now)
	tr2, _ = st.TripOf(ctx, 1, tr2.ID)
	if len(tt.calls) != 0 || !strings.HasPrefix(tr2.Note, "Held back") {
		t.Fatalf("held back: calls %d note %q", len(tt.calls), tr2.Note)
	}
	if _, ok := DueForecast(c.Cfg, tr2, now.Add(time.Minute)); !ok {
		t.Fatal("a held-back forecast must stay due")
	}
}

func TestTripLive(t *testing.T) {
	at := time.Date(2026, 12, 13, 19, 30, 0, 0, berlin(t))
	c, _, st := setup(t, at)
	f := &tripFake{name: "google"}
	c.Providers = []provider.Provider{f}
	ctx := context.Background()
	tr := trip(t, c, st, at.Add(-6*24*time.Hour))
	if err := st.SetTripCheck(ctx, tr.ID, at.Add(-time.Hour), ""); err != nil { // forecasts done
		t.Fatal(err)
	}
	c.TripTick(ctx, at)
	c.TripTick(ctx, at.Add(10*time.Minute)) // not a half hour: nothing
	xs, _ := st.TripSamples(ctx, tr.ID)
	if len(f.calls) != 1 || !f.calls[0].Departure.IsZero() || len(xs) != 1 || xs[0].Kind != "observed" || xs[0].Slot.String() != "19:30" {
		t.Fatalf("live: calls %+v samples %+v", f.calls, xs)
	}
}

func berlin(t *testing.T) *time.Location {
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func TestTripForecastFallsBack(t *testing.T) {
	created := time.Date(2026, 12, 7, 22, 10, 0, 0, berlin(t))
	c, _, st := setup(t, created)
	g, tt := &tripFake{name: "google", fail: true}, &tripFake{name: "tomtom"}
	c.Providers = []provider.Provider{g, tt}
	c.Cfg.TomTomKey = "k"
	ctx := context.Background()
	tr := trip(t, c, st, created)
	c.TripForecast(ctx, tr, created)
	if g.n() != tripGiveUp || tt.n() != 23 {
		t.Fatalf("google %d calls, tomtom %d: want %d and 23", g.n(), tt.n(), tripGiveUp)
	}
	tr, _ = st.TripOf(ctx, 1, tr.ID)
	if tr.Note != "" || tr.LastCheck.IsZero() {
		t.Fatalf("after fallback: note %q, last %v", tr.Note, tr.LastCheck)
	}
	// both fail: a few requests each, the error on the trip, no retry before the next check
	tt.fail = true
	tr2 := trip(t, c, st, created)
	c.TripForecast(ctx, tr2, created)
	tr2, _ = st.TripOf(ctx, 1, tr2.ID)
	if !strings.Contains(tr2.Note, "Google answered no start (HTTP 400: departure too far ahead).") || !strings.Contains(tr2.Note, "TomTom answered no start") {
		t.Fatalf("note %q", tr2.Note)
	}
	if _, ok := DueForecast(c.Cfg, tr2, created.Add(time.Minute)); ok {
		t.Fatal("a failed forecast must not retry every minute")
	}
}

// TestTripTick goes the way the loop does: the forecast runs in the background, once.
func TestTripTick(t *testing.T) {
	created := time.Date(2026, 12, 7, 22, 10, 0, 0, berlin(t))
	c, _, st := setup(t, created)
	f := &tripFake{name: "google"}
	c.Providers = []provider.Provider{f}
	ctx := context.Background()
	tr := trip(t, c, st, created)
	wait := func() {
		for deadline := time.Now().Add(5 * time.Second); c.tripBusy.Load(); {
			if time.Now().After(deadline) {
				t.Fatal("background forecast did not finish")
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	c.TripTick(ctx, created.Add(time.Minute))
	wait()
	if xs, _ := st.TripSamples(ctx, tr.ID); f.n() != 23 || len(xs) != 23 {
		t.Fatalf("calls %d, samples %d", f.n(), len(xs))
	}
	c.TripTick(ctx, created.Add(2*time.Minute))
	wait()
	if f.n() != 23 {
		t.Fatalf("second tick asked again: %d calls", f.n())
	}
}
