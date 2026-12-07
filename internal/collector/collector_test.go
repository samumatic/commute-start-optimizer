package collector

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/config"
	"github.com/samumatic/commute-start-optimizer/internal/provider"
	"github.com/samumatic/commute-start-optimizer/internal/roadworks"
	"github.com/samumatic/commute-start-optimizer/internal/slots"
	"github.com/samumatic/commute-start-optimizer/internal/store"
)

type fake struct {
	calls   []provider.Request
	fail    bool
	limited int // answer this many calls with HTTP 429 first
}

func (f *fake) Name() string { return "google" }
func (f *fake) Route(_ context.Context, r provider.Request) (*provider.Result, error) {
	f.calls = append(f.calls, r)
	if f.limited > 0 {
		f.limited--
		return nil, &provider.HTTPError{Status: 429, Body: "rate limit"}
	}
	if f.fail {
		return nil, errors.New("boom")
	}
	return &provider.Result{DurationS: 3600, DistanceM: 100000, Polyline: "_p~iF~ps|U_ulLnnqC", Raw: []byte(`{}`)}, nil
}

func commute(t *testing.T, id int64, name, from, to, days, win string) store.Commute {
	t.Helper()
	d, err := slots.ParseWeekdays(days)
	if err != nil {
		t.Fatal(err)
	}
	w, err := slots.ParseWindow(win)
	if err != nil {
		t.Fatal(err)
	}
	return store.Commute{ID: id, Name: name, Origin: from, Destination: to, Weekdays: d, Window: w, Enabled: true}
}

// homeWork is the classic pair: to work 05:00-09:00 and back 15:30-19:30, Mon-Fri.
func homeWork(t *testing.T) []store.Commute {
	return []store.Commute{
		commute(t, 1, "To work", "home", "work", "Mon,Tue,Wed,Thu,Fri", "05:00-09:00"),
		commute(t, 2, "Back home", "work", "home", "Mon,Tue,Wed,Thu,Fri", "15:30-19:30"),
	}
}

func setup(t *testing.T, now time.Time) (*Collector, *fake, *store.Store) {
	t.Helper()
	cfg, err := config.LoadWith(map[string]string{"GOOGLE_MAPS_API_KEY": "k", "COMMUTE_TZ": "Europe/Berlin"})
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
	c.MinGap, c.RetryWait = time.Millisecond, time.Millisecond
	return c, f, st
}

func TestRateLimitRetry(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Berlin")
	now := time.Date(2026, 12, 3, 3, 0, 0, 0, loc)
	c, f, st := setup(t, now)
	ctx := context.Background()
	cm := homeWork(t)[:1]
	f.limited = 2 // two 429s, then success: the slot is still stored without an error
	c.Run(ctx, c.DayJobs(now, "predicted", cm)[:1])
	if len(f.calls) != 3 {
		t.Fatalf("calls: %d", len(f.calls))
	}
	var n, errs int
	if err := st.DB().QueryRow("SELECT COUNT(*), SUM(error != '') FROM samples").Scan(&n, &errs); err != nil || n != 1 || errs != 0 {
		t.Fatalf("samples: %d %d %v", n, errs, err)
	}
	f.calls, f.limited = nil, 10 // retries run out: one stored error, no endless loop
	c.Run(ctx, c.DayJobs(now, "predicted", cm)[1:2])
	if len(f.calls) != c.Retries+1 {
		t.Fatalf("calls after give-up: %d", len(f.calls))
	}
}

func TestDue(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Berlin")
	wed := time.Date(2026, 12, 2, 0, 0, 0, 0, loc) // a Wednesday
	c, _, _ := setup(t, wed)
	cs := append(homeWork(t), commute(t, 3, "Football", "home", "pitch", "Wed", "17:00-18:00"))
	paused := commute(t, 4, "Paused", "home", "x", "Wed", "05:00-09:00")
	paused.Enabled = false
	incomplete := commute(t, 5, "No address", "", "x", "Wed", "05:00-09:00")
	cs = append(cs, paused, incomplete)
	at := func(h, m int) []Job {
		return c.Due(wed.Add(time.Duration(h)*time.Hour+time.Duration(m)*time.Minute), cs)
	}

	if j := at(5, 0); len(j) != 1 || j[0].Commute.ID != 1 || j[0].Kind != "observed" {
		t.Fatalf("05:00: %+v", j)
	}
	if j := at(5, 5); len(j) != 0 {
		t.Fatalf("05:05 off-slot: %+v", j)
	}
	if j := at(17, 10); len(j) != 2 || j[0].Commute.ID != 2 || j[1].Commute.ID != 3 {
		t.Fatalf("17:10: %+v", j)
	}
	// predict at 03:00: all 50 + 7 slots of the day are in the future
	c.Now = func() time.Time { return wed.Add(3 * time.Hour) }
	if j := at(3, 0); len(j) != 57 || j[0].Kind != "predicted" {
		t.Fatalf("03:00: %d jobs", len(j))
	}
	thu := wed.AddDate(0, 0, 1) // no football on Thursday
	if j := c.Due(thu.Add(17*time.Hour), cs); len(j) != 1 || j[0].Commute.ID != 2 {
		t.Fatalf("thursday 17:00: %+v", j)
	}
	sat := wed.AddDate(0, 0, 3)
	if j := c.Due(sat.Add(5*time.Hour), cs); len(j) != 0 {
		t.Fatalf("saturday: %+v", j)
	}
}

func TestDayJobsSkipsPast(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Berlin")
	now := time.Date(2026, 12, 2, 8, 55, 0, 0, loc)
	c, _, _ := setup(t, now)
	// morning slots after 08:55: only 09:00; evening: all 25
	if j := c.DayJobs(now, "predicted", homeWork(t)); len(j) != 26 {
		t.Fatalf("got %d", len(j))
	}
}

func TestRunStoresAndCaps(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Berlin")
	now := time.Date(2026, 12, 2, 7, 0, 0, 0, loc)
	c, f, st := setup(t, now)
	c.Cfg.GoogleDailyCap = 2
	ctx := context.Background()
	hw := homeWork(t)
	for i := range hw { // real rows, so the points query can match the route
		hw[i].ID = 0
		id, err := st.SaveCommute(ctx, hw[i])
		if err != nil {
			t.Fatal(err)
		}
		hw[i].ID = id
	}
	toWork, back := hw[0], hw[1]
	c.Run(ctx, []Job{{toWork, now, "observed"}, {back, now, "predicted"}, {toWork, now, "observed"}})
	if len(f.calls) != 2 {
		t.Fatalf("cap not enforced: %d calls", len(f.calls))
	}
	if f.calls[0].Origin != "home" || f.calls[1].Origin != "work" {
		t.Fatalf("directions: %+v", f.calls)
	}
	if !f.calls[0].Departure.IsZero() || f.calls[1].Departure.IsZero() {
		t.Fatalf("observed must be live, predicted must carry departure: %+v", f.calls)
	}
	pts, err := st.Points(ctx, toWork, "google", "observed")
	if err != nil || len(pts) != 1 || pts[0].Slot != "07:00" || pts[0].Weekday != time.Wednesday || pts[0].DurationS != 3600 {
		t.Fatalf("points %+v err %v", pts, err)
	}
	// failures are stored too, but are not report points
	f.fail = true
	c.Cfg.GoogleDailyCap = 10
	c.Run(ctx, []Job{{toWork, now, "observed"}})
	pts, _ = st.Points(ctx, toWork, "google", "observed")
	if len(pts) != 1 {
		t.Fatalf("failed sample leaked into points: %d", len(pts))
	}
	// other commutes and an older address of the same commute stay out
	if pts, _ := st.Points(ctx, back, "google", "observed"); len(pts) != 0 {
		t.Fatalf("back home got to-work samples: %d", len(pts))
	}
	moved := toWork
	moved.Destination = "new work"
	if pts, _ := st.Points(ctx, moved, "google", "observed"); len(pts) != 0 {
		t.Fatalf("samples of the old address counted: %d", len(pts))
	}
	// a commute pinned to a provider without a key makes no calls
	f.fail, f.calls = false, nil
	tt := toWork
	tt.Provider = "tomtom"
	c.Run(ctx, []Job{{tt, now, "observed"}})
	if len(f.calls) != 0 {
		t.Fatalf("pinned provider ignored: %d calls", len(f.calls))
	}
}

func TestBudgets(t *testing.T) {
	cfg, err := config.LoadWith(map[string]string{"GOOGLE_MAPS_API_KEY": "g", "TOMTOM_API_KEY": "t", "GOOGLE_DAILY_CAP": "100"})
	if err != nil {
		t.Fatal(err)
	}
	cs := append(homeWork(t), commute(t, 3, "Football", "home", "pitch", "Wed", "17:00-18:00"))
	cs[2].Provider = "tomtom"
	bs := Budgets(cfg, cs)
	if len(bs) != 2 || bs[0].Provider != "google" || bs[1].Provider != "tomtom" {
		t.Fatalf("got %+v", bs)
	}
	// 10m steps: 25 + 25 live slots and the same again predicted (all after 03:00)
	if g := bs[0]; g.PerDay[time.Monday] != 100 || g.PerDay[time.Saturday] != 0 || g.Over() {
		t.Fatalf("google %+v", g)
	}
	if tt := bs[1]; tt.PerDay[time.Wednesday] != 114 || tt.Peak != 114 || tt.PeakDay != time.Wednesday {
		t.Fatalf("tomtom %+v", tt)
	}
	cfg.GoogleDailyCap = 99
	if !Budgets(cfg, cs)[0].Over() {
		t.Fatal("over cap not flagged")
	}
	// football sampled every 30 minutes instead of 10: 17:00, 17:30, 18:00 live and predicted
	cs[2].EveryMin = 30
	if tt := Budgets(cfg, cs)[1]; tt.PerDay[time.Wednesday] != 100+6 {
		t.Fatalf("tomtom with a 30-minute commute %+v", tt)
	}
}

func TestDueSampledLessOften(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Berlin")
	wed := time.Date(2026, 12, 2, 0, 0, 0, 0, loc)
	c, _, _ := setup(t, wed)
	ball := commute(t, 3, "Football", "home", "pitch", "Wed", "17:00-18:00")
	ball.EveryMin = 20
	for m, want := range map[int]int{0: 1, 10: 0, 20: 1, 40: 1, 50: 0} {
		if j := c.Due(wed.Add(17*time.Hour+time.Duration(m)*time.Minute), []store.Commute{ball}); len(j) != want {
			t.Fatalf("17:%02d: %d jobs, want %d", m, len(j), want)
		}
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

// The sweep needs no list of Autobahns: it asks the API for all of them and keeps what is near a route.
func TestSweepChecksAllAutobahns(t *testing.T) {
	now := time.Date(2026, 12, 2, 4, 0, 0, 0, time.UTC)
	c, _, st := setup(t, now)
	ctx := context.Background()
	id, err := st.SaveCommute(ctx, store.Commute{Name: "Out", Origin: "o", Destination: "d", Weekdays: []time.Weekday{time.Monday}, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	// The route runs from 38.5,-120.2 north-west to 40.7,-120.95.
	if err := st.InsertSample(ctx, store.Sample{FetchedAt: now, DepartureAt: now, LocalDate: "2026-12-02", Slot: "07:00", Kind: "observed",
		CommuteID: id, Origin: "o", Destination: "d", Provider: "google", DurationS: 60, Polyline: "_p~iF~ps|U_ulLnnqC"}); err != nil {
		t.Fatal(err)
	}
	asked := map[string]bool{}
	var mu sync.Mutex
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked[r.URL.Path] = true
		mu.Unlock()
		switch r.URL.Path {
		case "/":
			fmt.Fprint(w, `{"roads":["A1","A2 ","A99"]}`)
		case "/A1/services/roadworks": // on the route in its direction, and the same stretch driven the other way
			fmt.Fprint(w, `{"roadworks":[
				{"identifier":"near","title":"near","coordinate":{"lat":"38.5","long":"-120.2"},
				 "geometry":{"type":"LineString","coordinates":[[-120.2,38.5],[-120.20341,38.51]]}},
				{"identifier":"back","title":"back","coordinate":{"lat":"38.51","long":"-120.20341"},
				 "geometry":{"type":"LineString","coordinates":[[-120.20341,38.51],[-120.2,38.5]]}}]}`)
		case "/A2/services/roadworks": // far away
			fmt.Fprint(w, `{"roadworks":[{"identifier":"far","title":"far","coordinate":{"lat":"51.0","long":"7.0"}}]}`)
		default:
			http.Error(w, "nope", 500) // one broken road doesn't stop the others
		}
	}))
	defer api.Close()
	c.Roadworks = &roadworks.Client{BaseURL: api.URL, HTTP: api.Client()}
	c.SweepRoadworks(ctx)
	got, err := st.Roadworks(ctx, now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Road != "A1" {
		t.Fatalf("got %+v", got)
	}
	on, err := st.RoadworkRoutes(ctx)
	if err != nil || len(on) != 1 || len(on["near"]) != 1 || on["near"][0] != id {
		t.Fatalf("on route: %v %v", on, err)
	}
	for _, p := range []string{"/", "/A1/services/roadworks", "/A2/services/roadworks", "/A99/services/roadworks"} {
		if !asked[p] {
			t.Errorf("%s not asked", p)
		}
	}
	// the Settings overview reads the outcome
	runs, err := st.Runs(ctx)
	if r := runs["roadworks"]; err != nil || !r.OK || r.Detail != "1 on commute routes, 1 of 3 Autobahns didn't answer" || !r.At.Equal(now) {
		t.Fatalf("run: %+v %v", r, err)
	}
}

func TestDueSkipsPublicHolidays(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Berlin")
	xmas := time.Date(2026, 12, 25, 0, 0, 0, 0, loc) // a Friday, Christmas Day
	c, _, _ := setup(t, xmas)
	german := commute(t, 1, "To work", "51.614,7.197", "50.938,6.960", "Mon,Tue,Wed,Thu,Fri", "05:00-09:00")
	abroad := commute(t, 2, "Abroad", "52.370,4.895", "52.090,5.120", "Mon,Tue,Wed,Thu,Fri", "05:00-09:00")
	cs := []store.Commute{german, abroad}
	if j := c.Due(xmas.Add(5*time.Hour), cs); len(j) != 1 || j[0].Commute.ID != 2 {
		t.Fatalf("Christmas Day 05:00: %+v", j)
	}
	c.Now = func() time.Time { return xmas.Add(3 * time.Hour) }
	if j := c.DayJobs(xmas, "predicted", cs); len(j) != 25 {
		t.Fatalf("Christmas Day forecast: %d jobs, want only the Dutch commute's 25", len(j))
	}
	if j := c.Due(xmas.AddDate(0, 0, -1).Add(5*time.Hour), cs); len(j) != 2 {
		t.Fatalf("Christmas Eve is a workday: %+v", j)
	}
}
