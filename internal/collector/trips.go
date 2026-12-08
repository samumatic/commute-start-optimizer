package collector

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/samumatic/wannlos/internal/config"
	"github.com/samumatic/wannlos/internal/provider"
	"github.com/samumatic/wannlos/internal/slots"
	"github.com/samumatic/wannlos/internal/store"
)

// A trip (Trips page) is one drive on one day. It is forecast when it is planned, again a week
// before (when that is still ahead), the day before and early on the day, each time for every start
// in its window, and checked live every half hour on the day.
const (
	TripEvery      = 30 * time.Minute // starts a forecast asks for, and the live checks on the day
	TripRefine     = 10 * time.Minute // then the starts this close to the two quickest
	TripDaysAhead  = 60               // furthest day a trip may be planned for
	TripMaxWindow  = 12 * time.Hour   // longest departure window of a trip
	TripsPerUser   = 5                // upcoming trips one account may have
	TripRefineMax  = 4                // refined starts per forecast: two either side of the two quickest
	tripCheckGap   = time.Hour        // a planned check this soon after the trip was planned is skipped
	tripWeekBefore = 7                // days: a long-planned trip is forecast again a week before
)

// TripCheck is one planned check of a trip.
type TripCheck struct {
	Kind  string    // forecast | live
	Label string    // "Forecast", "Forecast again", …
	At    time.Time // when it runs; live: the first check
	End   time.Time // live: the last check
	Calls int       // the most requests it takes
}

// TripStarts are the starts a forecast asks for first: every half hour across the window.
func TripStarts(w slots.Window) []slots.Clock { return w.Clocks(TripEvery) }

// starts after at: departures in the past are refused by the providers.
func futureStarts(t store.Trip, loc *time.Location, at time.Time) []slots.Clock {
	day := t.Date(loc)
	var out []slots.Clock
	for _, s := range TripStarts(t.Window) {
		if s.On(day, loc).After(at) {
			out = append(out, s)
		}
	}
	return out
}

func forecastCalls(n int) int {
	if n == 0 {
		return 0
	}
	return n + min(TripRefineMax, 2*n)
}

// PlanTrip lists the checks of trip t, in time order. The Trips form shows their cost, the
// collector runs them, the trip page shows them as a timeline.
func PlanTrip(cfg *config.Config, t store.Trip) []TripCheck {
	loc := cfg.Location
	day := t.Date(loc)
	created := t.Created.In(loc)
	out := []TripCheck{{Kind: "forecast", Label: "Forecast", At: created}}
	add := func(label string, d time.Time) {
		at := cfg.PredictAt.On(d, loc)
		if at.After(created.Add(tripCheckGap)) {
			out = append(out, TripCheck{Kind: "forecast", Label: label, At: at})
		}
	}
	if day.Sub(created) > tripWeekBefore*24*time.Hour+24*time.Hour {
		add("Forecast a week before", day.AddDate(0, 0, -tripWeekBefore))
	}
	add("Forecast again", day.AddDate(0, 0, -1))
	add("Forecast on the day", day)
	for i := range out {
		out[i].Calls = forecastCalls(len(futureStarts(t, loc, out[i].At)))
	}
	live := TripStarts(t.Window)
	if len(live) > 0 {
		out = append(out, TripCheck{Kind: "live", Label: "Live every 30 min", At: live[0].On(day, loc),
			End: live[len(live)-1].On(day, loc), Calls: len(live)})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out
}

// DueForecast is the forecast check of t to run at now: the latest planned one that has come and
// has not run yet. Checks missed while the app was down fold into one; a check that already ran is
// never repeated (LastCheck is stored), not even after a restart.
func DueForecast(cfg *config.Config, t store.Trip, now time.Time) (TripCheck, bool) {
	var due TripCheck
	found := false
	for _, c := range PlanTrip(cfg, t) {
		if c.Kind == "forecast" && !c.At.After(now) {
			due, found = c, true
		}
	}
	if !found || !t.LastCheck.Before(due.At) || len(futureStarts(t, cfg.Location, now)) == 0 {
		return TripCheck{}, false
	}
	return due, true
}

// PendingCommuteCalls is how many requests the commutes still make on provider p today after now:
// their live samples and, before the predict time, the day's predicted curve. A trip leaves these
// free, so planning a trip never starves a commute.
func PendingCommuteCalls(cfg *config.Config, commutes []store.Commute, p string, now time.Time) int {
	now = now.In(cfg.Location)
	cur := slots.ClockOf(now)
	n := 0
	for _, cm := range Active(commutes) {
		if (cm.Provider != "" && cm.Provider != p) || !cm.Runs(now) {
			continue
		}
		for _, s := range cm.Slots(now.Weekday(), cfg.Step) {
			if s > cur {
				n++
			}
			if s > cfg.PredictAt && cfg.PredictAt >= cur {
				n++
			}
		}
	}
	return n
}

// TripRoom is how many requests each provider can still give a trip today: its cap, less what was
// used today and what the commutes still need.
func TripRoom(cfg *config.Config, ps []provider.Provider, commutes []store.Commute, used map[string]int, now time.Time) map[string]int {
	out := map[string]int{}
	for _, p := range ps {
		out[p.Name()] = max(0, Cap(cfg, p.Name())-used[p.Name()]-PendingCommuteCalls(cfg, commutes, p.Name(), now))
	}
	return out
}

// tripProviders are the providers (Google first, or prefer first) with room for need requests
// today. One check uses one provider, so its starts compare like with like.
func (c *Collector) tripProviders(ctx context.Context, need int, now time.Time, prefer string) ([]provider.Provider, error) {
	used, err := c.Store.CallsOn(ctx, now.In(c.Cfg.Location).Format("2006-01-02"))
	if err != nil {
		return nil, err
	}
	commutes, err := c.Store.Commutes(ctx)
	if err != nil {
		return nil, err
	}
	room := TripRoom(c.Cfg, c.Providers, commutes, used, now)
	var out []provider.Provider
	for _, p := range c.Providers {
		if room[p.Name()] >= need {
			if p.Name() == prefer {
				out = append([]provider.Provider{p}, out...)
			} else {
				out = append(out, p)
			}
		}
	}
	if len(out) == 0 {
		return nil, errNoRoom
	}
	return out, nil
}

var errNoRoom = errors.New("not enough requests left today")

// TripTick runs what the trips need at minute now: live checks inline (one request each), due
// forecasts in the background, one batch at a time, so a long forecast never delays a commute's
// samples on the next minute.
func (c *Collector) TripTick(ctx context.Context, now time.Time) {
	loc := c.Cfg.Location
	now = now.In(loc)
	trips, err := c.Store.UpcomingTrips(ctx, now.Format("2006-01-02"))
	if err != nil {
		c.Log.Error("load trips", "err", err)
		return
	}
	var due []store.Trip
	for _, t := range trips {
		if _, ok := DueForecast(c.Cfg, t, now); ok {
			due = append(due, t)
		}
		if t.Day == now.Format("2006-01-02") {
			for _, s := range TripStarts(t.Window) {
				if s == slots.ClockOf(now) {
					c.tripLive(ctx, t, now)
				}
			}
		}
	}
	if len(due) > 0 && c.tripBusy.CompareAndSwap(false, true) {
		// a copy with today's settings: the loop may swap c.Cfg and c.Providers meanwhile
		bg := &Collector{Cfg: c.Cfg, Store: c.Store, Providers: c.Providers, Now: c.Now, Log: c.Log,
			MinGap: c.MinGap, Retries: c.Retries, RetryWait: c.RetryWait}
		go func() {
			defer c.tripBusy.Store(false)
			for _, t := range due {
				bg.TripForecast(ctx, t, bg.Now())
			}
		}()
	}
}

// TripForecast asks one provider for every start of t still ahead, then for the starts next to the
// two quickest, and records the check. A provider that fails its first tripGiveUp starts is left
// for the next one with room. Without room in any provider's cap the check records why and tries
// again on a later minute (in practice after midnight, when the caps reset).
func (c *Collector) TripForecast(ctx context.Context, t store.Trip, now time.Time) {
	starts := futureStarts(t, c.Cfg.Location, now.Add(time.Minute))
	if len(starts) == 0 {
		c.setTripCheck(ctx, t, now, "")
		return
	}
	ps, err := c.tripProviders(ctx, forecastCalls(len(starts)), now, "")
	if err != nil {
		note := "Held back: " + err.Error()
		if errors.Is(err, errNoRoom) {
			note += ", so the forecast waits for tomorrow's allowance."
		}
		c.setTripCheck(ctx, t, time.Time{}, note)
		return
	}
	var notes []string
	for _, p := range ps {
		note, ok := c.tripForecastWith(ctx, p, t, starts, now)
		if ok {
			c.setTripCheck(ctx, t, now, note)
			return
		}
		notes = append(notes, note)
	}
	c.setTripCheck(ctx, t, now, strings.Join(notes, " ")+" It tries again at the next check.")
}

// tripGiveUp is how many failed answers in a row, before any good one, make a forecast give up on a
// provider instead of spending its requests on every start.
const tripGiveUp = 3

// tripForecastWith runs one forecast on p. ok is false when p answered nothing; note says why.
func (c *Collector) tripForecastWith(ctx context.Context, p provider.Provider, t store.Trip, starts []slots.Clock, now time.Time) (note string, ok bool) {
	loc := c.Cfg.Location
	day := t.Date(loc)
	asked := map[slots.Clock]int{} // start -> seconds, 0 = failed
	good, failed := 0, 0
	firstErr := ""
	capped := false
	ask := func(s slots.Clock) {
		if _, done := asked[s]; done || capped || (good == 0 && failed >= tripGiveUp) {
			return
		}
		dur, errText, err := c.tripAsk(ctx, p, t, now, "predicted", s, s.On(day, loc))
		if errors.Is(err, store.ErrCapReached) {
			capped = true
			return
		}
		asked[s] = dur
		if dur == 0 {
			failed++
			if firstErr == "" {
				firstErr = errText
			}
		} else {
			good++
		}
	}
	for _, s := range starts {
		ask(s)
	}
	if good == 0 {
		if capped {
			return fmt.Sprintf("The %s daily cap ran out.", providerLabel(p.Name())), false
		}
		return fmt.Sprintf("%s answered no start (%s).", providerLabel(p.Name()), shorten(firstErr, 160)), false
	}
	var fine []slots.Clock
	for s, d := range asked {
		if d > 0 {
			fine = append(fine, s)
		}
	}
	sort.Slice(fine, func(i, j int) bool {
		return asked[fine[i]] < asked[fine[j]] || asked[fine[i]] == asked[fine[j]] && fine[i] < fine[j]
	})
	step := slots.Clock(TripRefine / time.Minute)
	for _, best := range fine[:min(2, len(fine))] {
		for _, s := range []slots.Clock{best - step, best + step} {
			if t.Window.Contains(s) && s.On(day, loc).After(now.Add(time.Minute)) {
				ask(s)
			}
		}
	}
	if capped {
		return fmt.Sprintf("The %s daily cap ran out during this check, so some starts are missing.", providerLabel(p.Name())), true
	}
	return "", true
}

func shorten(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// tripLive asks for the drive time when leaving now, at one of the trip's starts on the day.
func (c *Collector) tripLive(ctx context.Context, t store.Trip, now time.Time) {
	prefer := "" // the provider of the latest forecast, so live and forecast compare like with like
	if xs, err := c.Store.TripSamples(ctx, t.ID); err == nil {
		for _, x := range xs {
			if x.Kind == "predicted" && x.DurationS > 0 {
				prefer = x.Provider
			}
		}
	}
	ps, err := c.tripProviders(ctx, 1, now, prefer)
	if err != nil {
		c.Log.Warn("trip live check held back", "trip", t.ID, "err", err)
		return
	}
	c.tripAsk(ctx, ps[0], t, now, "observed", slots.ClockOf(now.In(c.Cfg.Location)), time.Time{})
}

// tripAsk takes one request from p's cap, asks for one start and stores the answer. It returns the
// drive time in seconds, 0 when the provider failed, and then its error.
func (c *Collector) tripAsk(ctx context.Context, p provider.Provider, t store.Trip, at time.Time, kind string, s slots.Clock, dep time.Time) (int, string, error) {
	day := at.In(c.Cfg.Location).Format("2006-01-02")
	if err := c.Store.TakeCall(ctx, day, p.Name(), c.cap(p.Name())); err != nil {
		c.Log.Warn("trip check: no request left", "provider", p.Name(), "trip", t.ID, "err", err)
		return 0, "", err
	}
	x := store.TripSample{TripID: t.ID, CheckAt: at, Kind: kind, Provider: p.Name(), Slot: s}
	res, err := c.route(ctx, p, provider.Request{Origin: t.Origin, Destination: t.Destination, Departure: dep})
	if err != nil {
		x.Error = err.Error()
		c.Log.Error("trip route failed", "provider", p.Name(), "trip", t.ID, "start", s, "err", err)
	} else {
		x.DurationS, x.DistanceM, x.Polyline = res.DurationS, res.DistanceM, res.Polyline
	}
	if err := c.Store.InsertTripSample(ctx, x); err != nil {
		c.Log.Error("store trip sample", "err", err)
	}
	return x.DurationS, x.Error, nil
}

func (c *Collector) setTripCheck(ctx context.Context, t store.Trip, at time.Time, note string) {
	if err := c.Store.SetTripCheck(ctx, t.ID, at, note); err != nil {
		c.Log.Error("record trip check", "trip", t.ID, "err", err)
	}
}

func providerLabel(p string) string {
	switch p {
	case "google":
		return "Google"
	case "tomtom":
		return "TomTom"
	}
	return p
}
