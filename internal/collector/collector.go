// Package collector runs the scheduled jobs: live samples at each departure slot,
// a daily predicted curve, and a daily roadworks sweep.
package collector

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/samumatic/wannlos/internal/config"
	"github.com/samumatic/wannlos/internal/geo"
	"github.com/samumatic/wannlos/internal/provider"
	"github.com/samumatic/wannlos/internal/roadworks"
	"github.com/samumatic/wannlos/internal/slots"
	"github.com/samumatic/wannlos/internal/store"
)

type Collector struct {
	Cfg       *config.Config
	Live      *config.Live // when set, Loop picks up saved settings without a restart
	Store     *store.Store
	Providers []provider.Provider
	Roadworks *roadworks.Client
	Now       func() time.Time
	Log       *slog.Logger

	// MinGap spaces calls to the same provider: the predicted curve asks for every
	// slot at once, and TomTom's free tier answers bursts with HTTP 429.
	MinGap time.Duration
	// Retries is how often a rate-limited (429) call is retried, waiting
	// RetryWait, then twice as long, and so on.
	Retries   int
	RetryWait time.Duration

	paceMu   sync.Mutex
	lastCall map[string]time.Time

	tripBusy atomic.Bool // trip forecasts are running in the background
}

// pace waits until MinGap has passed since the last call to provider p.
func (c *Collector) pace(ctx context.Context, p string) error {
	if c.MinGap <= 0 {
		return nil
	}
	c.paceMu.Lock()
	if c.lastCall == nil {
		c.lastCall = map[string]time.Time{}
	}
	now := time.Now()
	next := c.lastCall[p].Add(c.MinGap)
	if next.Before(now) {
		next = now
	}
	c.lastCall[p] = next
	c.paceMu.Unlock()
	return sleep(ctx, time.Until(next))
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// route asks p for one route, pacing calls and retrying rate-limited answers.
func (c *Collector) route(ctx context.Context, p provider.Provider, req provider.Request) (*provider.Result, error) {
	wait := c.RetryWait
	for attempt := 0; ; attempt++ {
		if err := c.pace(ctx, p.Name()); err != nil {
			return nil, err
		}
		cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		res, err := p.Route(cctx, req)
		cancel()
		if err == nil || !provider.RateLimited(err) || attempt >= c.Retries {
			return res, err
		}
		c.Log.Warn("rate limited, retrying", "provider", p.Name(), "wait", wait)
		if err := sleep(ctx, wait); err != nil {
			return nil, err
		}
		wait *= 2
	}
}

func New(cfg *config.Config, st *store.Store) *Collector {
	return &Collector{Cfg: cfg, Store: st, Providers: Providers(cfg), Roadworks: roadworks.NewClient(), Now: time.Now, Log: slog.Default(),
		MinGap: 300 * time.Millisecond, Retries: 3, RetryWait: 2 * time.Second}
}

// Providers builds a routing provider for each configured API key, Google first.
func Providers(cfg *config.Config) []provider.Provider {
	var ps []provider.Provider
	if cfg.GoogleKey != "" {
		ps = append(ps, provider.NewGoogle(cfg.GoogleKey))
	}
	if cfg.TomTomKey != "" {
		ps = append(ps, provider.NewTomTom(cfg.TomTomKey))
	}
	return ps
}

// Searchers builds an address search for each configured API key, TomTom first
// (its search API is free within the same key and does typeahead).
func Searchers(cfg *config.Config) []provider.Searcher {
	var ss []provider.Searcher
	if cfg.TomTomKey != "" {
		ss = append(ss, provider.NewTomTom(cfg.TomTomKey))
	}
	if cfg.GoogleKey != "" {
		ss = append(ss, provider.NewGoogle(cfg.GoogleKey))
	}
	return ss
}

// refresh switches to the latest saved settings, if they changed.
func (c *Collector) refresh() {
	if c.Live == nil {
		return
	}
	if cfg := c.Live.Get(); cfg != c.Cfg {
		c.Cfg = cfg
		c.Providers = Providers(cfg)
		c.Log.Info("settings reloaded", "tz", cfg.Location.String(), "step", cfg.Step)
	}
}

// Cap is the daily request limit of provider p, shared by all commutes.
func (c *Collector) cap(p string) int { return Cap(c.Cfg, p) }

func Cap(cfg *config.Config, p string) int {
	switch p {
	case "google":
		return cfg.GoogleDailyCap
	case "tomtom":
		return cfg.TomTomDailyCap
	}
	return 0
}

// Job is one departure of one commute to query.
type Job struct {
	Commute   store.Commute
	Departure time.Time // local
	Kind      string    // observed | predicted
}

// Active filters the commutes that are switched on and complete.
func Active(cs []store.Commute) []store.Commute {
	var out []store.Commute
	for _, cm := range cs {
		if cm.Enabled && cm.Ready() {
			out = append(out, cm)
		}
	}
	return out
}

// Due returns the jobs that should run at minute t (local time).
func (c *Collector) Due(t time.Time, commutes []store.Commute) []Job {
	t = t.In(c.Cfg.Location).Truncate(time.Minute)
	now := slots.ClockOf(t)
	var jobs []Job
	if now == c.Cfg.PredictAt {
		jobs = append(jobs, c.DayJobs(t, "predicted", commutes)...)
	}
	for _, cm := range Active(commutes) {
		if !cm.Runs(t) {
			continue // not its day, or a public holiday: no trip to learn from
		}
		for _, s := range cm.Slots(t.Weekday(), c.Cfg.Step) {
			if s == now {
				jobs = append(jobs, Job{cm, t, "observed"})
			}
		}
	}
	return jobs
}

// DayJobs lists every slot of day d (all active commutes running that weekday) that is still in the future.
func (c *Collector) DayJobs(d time.Time, kind string, commutes []store.Commute) []Job {
	var jobs []Job
	now := c.Now()
	wd := d.In(c.Cfg.Location).Weekday()
	for _, cm := range Active(commutes) {
		if !cm.Runs(d.In(c.Cfg.Location)) {
			continue
		}
		for _, s := range cm.Slots(wd, c.Cfg.Step) {
			dep := s.On(d, c.Cfg.Location)
			if kind == "predicted" && !dep.After(now) {
				continue // APIs reject past departure times
			}
			jobs = append(jobs, Job{cm, dep, kind})
		}
	}
	return jobs
}

// For returns the configured providers a commute uses: the one it names, or all of them.
func For(ps []provider.Provider, cm store.Commute) []provider.Provider {
	if cm.Provider == "" {
		return ps
	}
	for _, p := range ps {
		if p.Name() == cm.Provider {
			return []provider.Provider{p}
		}
	}
	return nil
}

// Run executes jobs against the commute's providers and stores each response.
func (c *Collector) Run(ctx context.Context, jobs []Job) {
	for _, j := range jobs {
		req := provider.Request{Origin: j.Commute.Origin, Destination: j.Commute.Destination}
		if j.Kind == "predicted" {
			req.Departure = j.Departure
		}
		ps := For(c.Providers, j.Commute)
		if len(ps) == 0 {
			c.Log.Warn("commute's provider has no API key, skipping", "commute", j.Commute.Name, "provider", j.Commute.Provider)
		}
		for _, p := range ps {
			c.runOne(ctx, p, j, req)
		}
	}
}

func (c *Collector) runOne(ctx context.Context, p provider.Provider, j Job, req provider.Request) {
	fetched := c.Now()
	day := fetched.In(c.Cfg.Location).Format("2006-01-02")
	if err := c.Store.TakeCall(ctx, day, p.Name(), c.cap(p.Name())); err != nil {
		if errors.Is(err, store.ErrCapReached) {
			c.Log.Warn("daily cap reached, skipping", "provider", p.Name(), "commute", j.Commute.Name)
		} else {
			c.Log.Error("call accounting failed", "err", err)
		}
		return
	}
	dep := j.Departure.In(c.Cfg.Location)
	s := store.Sample{
		FetchedAt:   fetched,
		DepartureAt: dep,
		LocalDate:   dep.Format("2006-01-02"),
		Weekday:     dep.Weekday(),
		Slot:        dep.Format("15:04"),
		Kind:        j.Kind,
		Provider:    p.Name(),
		CommuteID:   j.Commute.ID,
		Origin:      j.Commute.Origin,
		Destination: j.Commute.Destination,
	}
	res, err := c.route(ctx, p, req)
	if err != nil {
		s.Error = err.Error()
		c.Log.Error("route failed", "provider", p.Name(), "commute", j.Commute.Name, "slot", s.Slot, "err", err)
	} else {
		s.DurationS, s.StaticDurationS, s.DistanceM = res.DurationS, res.StaticDurationS, res.DistanceM
		s.Polyline, s.Raw = res.Polyline, res.Raw
		s.TrafficKnown = res.TrafficKnown
		for _, sd := range res.Traffic {
			s.Traffic = append(s.Traffic, store.Slowdown{Category: sd.Category, DelayS: sd.DelayS, SpeedKmh: sd.SpeedKmh, Polyline: sd.Polyline})
		}
		c.Log.Info("sample", "provider", p.Name(), "kind", j.Kind, "commute", j.Commute.Name, "slot", s.Slot,
			"min", math.Round(float64(res.DurationS)/6)/10)
	}
	if err := c.Store.InsertSample(ctx, s); err != nil {
		c.Log.Error("store sample", "err", err)
	}
}

// onRoute reports whether a roadwork of the given length runs along a route for overlap metres:
// most of it, or a long stretch of a long one.
func onRoute(overlap, length float64) bool {
	return overlap > 0 && (overlap >= 0.8*length || overlap >= 500)
}

// SweepRoadworks fetches roadworks and stores those within the radius of any route seen in the last 14 days,
// and which commutes each one lies on in their driving direction.
func (c *Collector) SweepRoadworks(ctx context.Context) {
	byCommute, err := c.Store.CommuteRoutes(ctx, c.Now().Add(-14*24*time.Hour))
	if err != nil {
		c.Log.Error("roadworks: load commute routes", "err", err)
		c.ran(ctx, "roadworks", false, "couldn't read the routes: "+err.Error())
		return
	}
	commuteRoutes := map[int64][][]geo.Point{}
	for id, ps := range byCommute {
		for _, p := range ps {
			if pts := geo.Decode(p); len(pts) > 1 {
				commuteRoutes[id] = append(commuteRoutes[id], pts)
			}
		}
	}
	polys, err := c.Store.RecentPolylines(ctx, c.Now().Add(-14*24*time.Hour))
	if err != nil {
		c.Log.Error("roadworks: load routes", "err", err)
		c.ran(ctx, "roadworks", false, "couldn't read the routes: "+err.Error())
		return
	}
	var routes [][]geo.Point
	for _, p := range polys {
		if pts := geo.Decode(p); len(pts) > 1 {
			routes = append(routes, pts)
		}
	}
	if len(routes) == 0 {
		c.Log.Info("roadworks: no route known yet, skipping")
		c.ran(ctx, "roadworks", true, "skipped: no route sampled yet")
		return
	}
	roads, err := c.Roadworks.Roads(ctx)
	if err != nil {
		c.Log.Error("roadworks", "err", err)
		c.ran(ctx, "roadworks", false, "couldn't load the list of Autobahns: "+err.Error())
		return
	}
	// Every Autobahn is checked, a few at a time; only roadworks near a route are kept.
	fetched := make([][]roadworks.Item, len(roads))
	errs := make([]bool, len(roads))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, road := range roads {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			items, err := c.Roadworks.Fetch(ctx, road)
			if err != nil {
				c.Log.Warn("roadworks fetch", "road", road, "err", err)
				errs[i] = true
				return
			}
			fetched[i] = items
		}()
	}
	wg.Wait()
	failed := 0
	for _, e := range errs {
		if e {
			failed++
		}
	}
	kept, matched, onRoads := 0, 0, map[string]bool{}
	for _, items := range fetched {
		for _, it := range items {
			d := math.Inf(1)
			for _, r := range routes {
				d = math.Min(d, geo.DistanceToRoute(it.Point, r))
			}
			if d > c.Cfg.RoadworksRadius {
				continue
			}
			kept++
			onRoads[it.Road] = true
			if err := c.Store.UpsertRoadwork(ctx, store.Roadwork{
				Identifier: it.Identifier, Road: it.Road, Title: it.Title, Subtitle: it.Subtitle,
				Description: it.Description, Lat: it.Point.Lat, Lon: it.Point.Lon, StartTS: it.StartTS,
				DistanceM: d, LastSeen: c.Now(), Raw: it.Raw,
			}); err != nil {
				c.Log.Error("roadworks store", "err", err)
				continue
			}
			line := roadworks.ParseDetails(it.Raw).Line
			length := geo.Length(line)
			overlap := map[int64]float64{}
			for id, rs := range commuteRoutes {
				for _, r := range rs {
					if o := geo.Overlap(line, r, 30); onRoute(o, length) && o > overlap[id] {
						overlap[id] = o
					}
				}
			}
			if len(overlap) > 0 {
				matched++
			}
			if err := c.Store.SetRoadworkRoutes(ctx, it.Identifier, overlap); err != nil {
				c.Log.Error("roadworks store", "err", err)
			}
		}
	}
	c.Log.Info("roadworks sweep done", "roads_checked", len(roads), "near_route", kept, "on_route", matched, "on_roads", len(onRoads))
	detail := fmt.Sprintf("%d on commute routes", matched)
	if failed > 0 {
		detail += fmt.Sprintf(", %d of %d Autobahns didn't answer", failed, len(roads))
	}
	c.ran(ctx, "roadworks", failed < len(roads), detail)
}

// ran records a job's outcome for the Settings overview.
func (c *Collector) ran(ctx context.Context, name string, ok bool, detail string) {
	if err := c.Store.SetRun(ctx, name, store.Run{At: c.Now(), OK: ok, Detail: detail}); err != nil {
		c.Log.Error("record run", "job", name, "err", err)
	}
}

var errNoCommute = errors.New("no active commute set up")

// Loop ticks once per minute until ctx is done. Route queries are skipped while
// no API key is set or no commute is ready; the roadworks sweep still runs, daily
// and once at start when the last one is missing.
func (c *Collector) Loop(ctx context.Context) {
	// Catch up on a missed sweep (the app was down at sweep time, or was just upgraded).
	if stale, err := c.Store.RoadworksStale(ctx, c.Now()); err == nil && stale {
		go c.SweepRoadworks(ctx)
	}
	last := time.Time{}
	lastWarn := ""
	for {
		c.refresh()
		now := c.Now().In(c.Cfg.Location).Truncate(time.Minute)
		if now.After(last) {
			last = now
			commutes, cerr := c.Store.Commutes(ctx)
			if cerr != nil {
				c.Log.Error("load commutes", "err", cerr)
			}
			err := c.Cfg.Validate()
			if err == nil && len(Active(commutes)) == 0 {
				err = errNoCommute
			}
			if err != nil {
				if err.Error() != lastWarn {
					c.Log.Warn("route sampling paused until settings are complete", "reason", err)
					lastWarn = err.Error()
				}
			} else {
				if lastWarn != "" {
					c.Log.Info("route sampling active")
					lastWarn = ""
				}
				if jobs := c.Due(now, commutes); len(jobs) > 0 {
					c.Run(ctx, jobs)
				}
			}
			if c.Cfg.Validate() == nil { // trips need a key, not a commute
				c.TripTick(ctx, now)
			}
			if slots.ClockOf(now) == c.Cfg.RoadworksAt {
				c.SweepRoadworks(ctx)
			}
		}
		wait := time.Until(now.Add(time.Minute)) + time.Second
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}
