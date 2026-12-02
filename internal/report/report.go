package report

import (
	"context"
	"embed"
	"encoding/csv"
	"fmt"
	"github.com/alexedwards/scs/v2"
	"html/template"
	"log/slog"
	"net/http"
	"sort"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/config"
	"github.com/samumatic/commute-start-optimizer/internal/provider"
	"github.com/samumatic/commute-start-optimizer/internal/slots"
	"github.com/samumatic/commute-start-optimizer/internal/store"
)

//go:embed *.tmpl
var tmplFS embed.FS

// static holds the stylesheet, Sakani's design tokens and the Geist font (see static/LICENSES.md).
//
//go:embed static
var staticFS embed.FS

var funcs = template.FuncMap{"icon": icon}

func parse(name string) *template.Template {
	return template.Must(template.New(name).Funcs(funcs).ParseFS(tmplFS, name, "layout.tmpl"))
}

var (
	page         = parse("page.tmpl")
	settingsPage = parse("settings.tmpl")
	authPage     = parse("auth.tmpl")
)

// shell is what the page frame (layout.tmpl) needs: the signed-in user and the active nav item.
type shell struct {
	User     string
	Active   string // report | settings
	NewWorks int    // roadworks first seen this week, for the nav badge
}

type Server struct {
	Live      *config.Live
	Store     *store.Store
	Searchers func(*config.Config) []provider.Searcher // address search; nil = from the configured keys

	sm   *scs.SessionManager
	oidc oidcCache
}

func (s *Server) Handler() http.Handler {
	s.sm = newSessions(s.Store)
	mux := http.NewServeMux()
	mux.Handle("GET /{$}", s.viewer(http.HandlerFunc(s.index)))
	mux.Handle("GET /samples.csv", s.viewer(http.HandlerFunc(s.csv)))
	mux.Handle("GET /static/", staticFiles())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	mux.HandleFunc("GET /register", s.registerGet)
	mux.HandleFunc("POST /register", s.registerPost)
	mux.HandleFunc("GET /login", s.loginGet)
	mux.HandleFunc("POST /login", s.loginPost)
	mux.HandleFunc("POST /logout", s.logout)
	mux.HandleFunc("GET /auth/oidc/login", s.oidcStart)
	mux.HandleFunc("GET /auth/oidc/callback", s.oidcCallback)
	mux.Handle("GET /settings", s.admin(http.HandlerFunc(s.settingsGet)))
	mux.Handle("POST /settings", s.admin(http.HandlerFunc(s.settingsPost)))
	mux.Handle("GET /settings/search", s.admin(http.HandlerFunc(s.search)))
	mux.Handle("POST /settings/test", s.admin(http.HandlerFunc(s.testRoute)))
	// Reject cross-origin writes (login CSRF, settings changes from other sites).
	return http.NewCrossOriginProtection().Handler(s.sm.LoadAndSave(mux))
}

type dirView struct {
	Index       int
	Title       string
	Short       string // morning | evening
	Observed    template.HTML
	Heat        *heatmap
	Predicted   template.HTML
	PredictedOn string
	Months      template.HTML
	Recs        []Recommendation
	Best        *Recommendation // fastest recommendation of any day
	Seasons     []seasonRow
	MonthRows   []MonthStat
}

type seasonRow struct {
	Name string
	Stat
}

type legendItem struct{ Name, Class string }

type pageData struct {
	shell
	Generated  string
	Provider   string
	Providers  []string
	Samples    int
	Spark      template.HTML
	Legend     []legendItem
	Dirs       []dirView
	BestDay    string
	BestTotal  string // both ways, at the best departure times
	Roadworks  []rwView
	TargetNote string
	Setup      string // why sampling is paused, if it is
}

type rwView struct {
	store.Roadwork
	New       bool
	FirstSeen string
	DistanceM int
}

// MapURL opens the roadwork's spot on OpenStreetMap.
func (r rwView) MapURL() string {
	return fmt.Sprintf("https://www.openstreetmap.org/?mlat=%.5f&mlon=%.5f#map=14/%.5f/%.5f", r.Lat, r.Lon, r.Lat, r.Lon)
}

var weekdayNames = map[time.Weekday]string{
	time.Monday: "Monday", time.Tuesday: "Tuesday", time.Wednesday: "Wednesday", time.Thursday: "Thursday",
	time.Friday: "Friday", time.Saturday: "Saturday", time.Sunday: "Sunday",
}

func (r Recommendation) Day() string       { return weekdayNames[r.Weekday] }
func (r Recommendation) MedianFmt() string { return fmtMin(r.Median) }
func (r Recommendation) P90Fmt() string    { return fmtMin(r.P90) }
func (r Recommendation) WorstFmt() string  { return fmtMin(r.Worst) }
func (r Recommendation) SavedFmt() string  { return fmtMin(r.Worst - r.Median) }
func (s Stat) MedianFmt() string           { return fmtMin(s.Median) }
func (s Stat) MeanFmt() string             { return fmtMin(s.Mean) }
func (s Stat) P90Fmt() string              { return fmtMin(s.P90) }

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	data, err := s.build(r.Context(), r.URL.Query().Get("provider"))
	if err == nil {
		data.User, data.Active = s.userOf(r), "report"
	}
	if err != nil {
		slog.Error("report", "err", err)
		http.Error(w, "report failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := page.Execute(w, data); err != nil {
		slog.Error("render", "err", err)
	}
}

func (s *Server) build(ctx context.Context, prov string) (*pageData, error) {
	cfg := s.Live.Get()
	provs, err := s.Store.Providers(ctx)
	if err != nil {
		return nil, err
	}
	if prov == "" && len(provs) > 0 {
		prov = provs[0]
		for _, p := range provs {
			if p == "google" { // most accurate source wins by default
				prov = p
			}
		}
	}
	d := &pageData{
		Generated: time.Now().In(cfg.Location).Format("Mon 02 Jan 2006 15:04"),
		Provider:  prov, Providers: provs,
	}
	if n, err := s.Store.UserCount(ctx); err == nil && n == 0 {
		d.Setup = "no account yet"
	} else if err := cfg.Validate(); err != nil {
		d.Setup = err.Error()
	}
	obs, err := s.Store.Points(ctx, prov, "observed")
	if err != nil {
		return nil, err
	}
	pred, err := s.Store.Points(ctx, prov, "predicted")
	if err != nil {
		return nil, err
	}
	d.Samples = len(obs)

	days := append([]time.Weekday(nil), cfg.Weekdays...)
	sort.Slice(days, func(i, j int) bool { return (days[i]+6)%7 < (days[j]+6)%7 }) // Mon first
	for i, wd := range days {
		d.Legend = append(d.Legend, legendItem{weekdayNames[wd], seriesClasses[i%len(seriesClasses)]})
	}
	var target *slots.Clock
	if cfg.HasTarget {
		t := cfg.TargetArrival
		target = &t
		d.TargetNote = "Morning picks only count departures whose bad-day (p90) drive still arrives by " + t.String() + "."
	}

	bestDay, bestTotal := "", 0.0
	var spark []float64
	dayTotals := map[time.Weekday]float64{}
	dayHits := map[time.Weekday]int{}
	for di, dir := range []struct {
		dir          slots.Direction
		title, short string
		win          slots.Window
	}{{slots.ToWork, "Morning · to work", "morning", cfg.Morning}, {slots.ToHome, "Evening · home", "evening", cfg.Evening}} {
		var xs []string
		for _, c := range dir.win.Clocks(cfg.Step) {
			xs = append(xs, c.String())
		}
		v := dirView{Index: di, Title: dir.title, Short: dir.short}

		curves := Curves(obs, dir.dir, days, xs)
		var series []Series
		for i, c := range curves {
			vals := map[string]float64{}
			for k, st := range c.Stats {
				vals[k] = st.Median
			}
			series = append(series, Series{Name: weekdayNames[c.Weekday], Class: seriesClasses[i%len(seriesClasses)], Values: vals})
			if rec, ok := Recommend(c, dir.dir, target); ok {
				v.Recs = append(v.Recs, rec)
				if v.Best == nil || rec.Median < v.Best.Median {
					r := rec
					v.Best = &r
				}
				dayTotals[c.Weekday] += rec.Median
				dayHits[c.Weekday]++
			}
		}
		v.Observed = LineChart(SizeMain, dir.title+": median observed drive time by departure", xs, series)
		v.Heat = newHeatmap(series, xs)
		if dir.dir == slots.ToWork {
			spark = dailyMeans(obs, dir.dir, 30)
		}

		// most recent predicted curve
		latest := ""
		for _, p := range pred {
			if p.Direction == string(dir.dir) && p.LocalDate > latest {
				latest = p.LocalDate
			}
		}
		if latest != "" {
			vals := map[string]float64{}
			for _, p := range pred {
				if p.Direction == string(dir.dir) && p.LocalDate == latest {
					vals[p.Slot] = float64(p.DurationS) / 60
				}
			}
			if t, err := time.Parse("2006-01-02", latest); err == nil {
				v.PredictedOn = t.Format("Mon 02 Jan 2006")
			}
			v.Predicted = LineChart(SizeWide, dir.title+": provider prediction", xs, []Series{{Name: "Predicted", Class: "c1", Values: vals, Area: true}})
		}

		v.MonthRows = Months(obs, dir.dir)
		var cats []string
		var vals []float64
		var tips []string
		for _, m := range v.MonthRows {
			cats = append(cats, m.Month)
			vals = append(vals, m.Mean)
			tips = append(tips, fmt.Sprintf("%s · mean %s · median %s · %d samples", m.Month, fmtMin(m.Mean), fmtMin(m.Median), m.N))
		}
		v.Months = BarChart(SizeHalf, dir.title+": mean drive time per month", cats, vals, tips)
		seas := Seasons(obs, dir.dir)
		for _, name := range []string{"Winter", "Spring", "Summer", "Autumn"} {
			if st, ok := seas[name]; ok {
				v.Seasons = append(v.Seasons, seasonRow{name, st})
			}
		}
		d.Dirs = append(d.Dirs, v)
	}
	for _, wd := range days {
		if dayHits[wd] == 2 && (bestDay == "" || dayTotals[wd] < bestTotal) {
			bestDay, bestTotal = weekdayNames[wd], dayTotals[wd]
		}
	}
	if bestDay != "" {
		d.BestDay, d.BestTotal = bestDay, fmtMin(bestTotal)
	}
	d.Spark = Sparkline(spark)

	rws, err := s.Store.Roadworks(ctx, time.Now().Add(-48*time.Hour))
	if err != nil {
		return nil, err
	}
	for _, rw := range rws {
		d.Roadworks = append(d.Roadworks, rwView{
			Roadwork:  rw,
			New:       time.Since(rw.FirstSeen) < 7*24*time.Hour,
			FirstSeen: rw.FirstSeen.In(cfg.Location).Format("02 Jan 2006"),
			DistanceM: int(rw.DistanceM),
		})
		if d.Roadworks[len(d.Roadworks)-1].New {
			d.NewWorks++
		}
	}
	return d, nil
}

func (s *Server) csv(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="samples.csv"`)
	cw := csv.NewWriter(w)
	if err := s.Store.ExportRows(r.Context(), cw.Write); err != nil {
		slog.Error("csv export", "err", err)
	}
	cw.Flush()
}
