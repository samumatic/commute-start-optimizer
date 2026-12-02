// Package collector runs the scheduled jobs: live samples at each departure slot,
// a daily predicted curve, and a daily roadworks sweep.
package collector

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/config"
	"github.com/samumatic/commute-start-optimizer/internal/geo"
	"github.com/samumatic/commute-start-optimizer/internal/provider"
	"github.com/samumatic/commute-start-optimizer/internal/roadworks"
	"github.com/samumatic/commute-start-optimizer/internal/slots"
	"github.com/samumatic/commute-start-optimizer/internal/store"
)

type Collector struct {
	Cfg       *config.Config
	Live      *config.Live // when set, Loop picks up saved settings without a restart
	Store     *store.Store
	Providers []provider.Provider
	Roadworks *roadworks.Client
	Now       func() time.Time
	Log       *slog.Logger
}

func New(cfg *config.Config, st *store.Store) *Collector {
	return &Collector{Cfg: cfg, Store: st, Providers: Providers(cfg), Roadworks: roadworks.NewClient(), Now: time.Now, Log: slog.Default()}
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
		c.Log.Info("settings reloaded", "tz", cfg.Location.String(),
			"morning", cfg.Morning.From.String()+"-"+cfg.Morning.To.String(),
			"evening", cfg.Evening.From.String()+"-"+cfg.Evening.To.String(), "step", cfg.Step)
	}
}

func (c *Collector) cap(p string) int {
	switch p {
	case "google":
		return c.Cfg.GoogleDailyCap
	case "tomtom":
		return c.Cfg.TomTomDailyCap
	}
	return 0
}

// Job is one departure to query.
type Job struct {
	Direction slots.Direction
	Departure time.Time // local
	Kind      string    // observed | predicted
}

// Due returns the jobs that should run at minute t (local time).
func (c *Collector) Due(t time.Time) []Job {
	t = t.In(c.Cfg.Location).Truncate(time.Minute)
	if !slots.HasDay(c.Cfg.Weekdays, t.Weekday()) {
		return nil
	}
	now := slots.ClockOf(t)
	var jobs []Job
	if now == c.Cfg.PredictAt {
		jobs = append(jobs, c.DayJobs(t, "predicted")...)
	}
	for _, w := range []struct {
		dir slots.Direction
		win slots.Window
	}{{slots.ToWork, c.Cfg.Morning}, {slots.ToHome, c.Cfg.Evening}} {
		for _, s := range w.win.Clocks(c.Cfg.Step) {
			if s == now {
				jobs = append(jobs, Job{w.dir, t, "observed"})
			}
		}
	}
	return jobs
}

// DayJobs lists every slot of day d (both directions) that is still in the future.
func (c *Collector) DayJobs(d time.Time, kind string) []Job {
	var jobs []Job
	now := c.Now()
	for _, w := range []struct {
		dir slots.Direction
		win slots.Window
	}{{slots.ToWork, c.Cfg.Morning}, {slots.ToHome, c.Cfg.Evening}} {
		for _, s := range w.win.Clocks(c.Cfg.Step) {
			dep := s.On(d, c.Cfg.Location)
			if kind == "predicted" && !dep.After(now) {
				continue // APIs reject past departure times
			}
			jobs = append(jobs, Job{w.dir, dep, kind})
		}
	}
	return jobs
}

// Run executes jobs against every configured provider and stores each response.
func (c *Collector) Run(ctx context.Context, jobs []Job) {
	for _, j := range jobs {
		origin, dest := c.Cfg.Home, c.Cfg.Work
		if j.Direction == slots.ToHome {
			origin, dest = dest, origin
		}
		req := provider.Request{Origin: origin, Destination: dest}
		if j.Kind == "predicted" {
			req.Departure = j.Departure
		}
		for _, p := range c.Providers {
			c.runOne(ctx, p, j, req)
		}
	}
}

func (c *Collector) runOne(ctx context.Context, p provider.Provider, j Job, req provider.Request) {
	fetched := c.Now()
	day := fetched.In(c.Cfg.Location).Format("2006-01-02")
	if err := c.Store.TakeCall(ctx, day, p.Name(), c.cap(p.Name())); err != nil {
		if errors.Is(err, store.ErrCapReached) {
			c.Log.Warn("daily cap reached, skipping", "provider", p.Name())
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
		Direction:   string(j.Direction),
		Provider:    p.Name(),
	}
	cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	res, err := p.Route(cctx, req)
	cancel()
	if err != nil {
		s.Error = err.Error()
		c.Log.Error("route failed", "provider", p.Name(), "dir", j.Direction, "slot", s.Slot, "err", err)
	} else {
		s.DurationS, s.StaticDurationS, s.DistanceM = res.DurationS, res.StaticDurationS, res.DistanceM
		s.Polyline, s.Raw = res.Polyline, res.Raw
		c.Log.Info("sample", "provider", p.Name(), "kind", j.Kind, "dir", j.Direction, "slot", s.Slot,
			"min", math.Round(float64(res.DurationS)/6)/10)
	}
	if err := c.Store.InsertSample(ctx, s); err != nil {
		c.Log.Error("store sample", "err", err)
	}
}

// SweepRoadworks fetches roadworks and stores those within the radius of any route seen in the last 14 days.
func (c *Collector) SweepRoadworks(ctx context.Context) {
	polys, err := c.Store.RecentPolylines(ctx, c.Now().Add(-14*24*time.Hour))
	if err != nil {
		c.Log.Error("roadworks: load routes", "err", err)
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
		return
	}
	kept := 0
	for _, road := range c.Cfg.AutobahnRoads {
		items, err := c.Roadworks.Fetch(ctx, road)
		if err != nil {
			c.Log.Warn("roadworks fetch", "road", road, "err", err)
			continue
		}
		for _, it := range items {
			d := math.Inf(1)
			for _, r := range routes {
				d = math.Min(d, geo.DistanceToRoute(it.Point, r))
			}
			if d > c.Cfg.RoadworksRadius {
				continue
			}
			kept++
			if err := c.Store.UpsertRoadwork(ctx, store.Roadwork{
				Identifier: it.Identifier, Road: it.Road, Title: it.Title, Subtitle: it.Subtitle,
				Description: it.Description, Lat: it.Point.Lat, Lon: it.Point.Lon, StartTS: it.StartTS,
				DistanceM: d, LastSeen: c.Now(), Raw: it.Raw,
			}); err != nil {
				c.Log.Error("roadworks store", "err", err)
			}
		}
	}
	c.Log.Info("roadworks sweep done", "near_route", kept)
}

// Loop ticks once per minute until ctx is done. Route queries are skipped while
// the config is incomplete (no addresses or keys yet); the roadworks sweep still runs.
func (c *Collector) Loop(ctx context.Context) {
	last := time.Time{}
	lastWarn := ""
	for {
		c.refresh()
		now := c.Now().In(c.Cfg.Location).Truncate(time.Minute)
		if now.After(last) {
			last = now
			if err := c.Cfg.Validate(); err != nil {
				if err.Error() != lastWarn {
					c.Log.Warn("route sampling paused until settings are complete", "reason", err)
					lastWarn = err.Error()
				}
			} else {
				if lastWarn != "" {
					c.Log.Info("route sampling active")
					lastWarn = ""
				}
				if jobs := c.Due(now); len(jobs) > 0 {
					c.Run(ctx, jobs)
				}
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
