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
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/collector"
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

var funcs = template.FuncMap{"icon": icon, "asset": asset, "last": func(v any) int { return reflect.ValueOf(v).Len() - 1 }}

func parse(name string) *template.Template {
	return template.Must(template.New(name).Funcs(funcs).ParseFS(tmplFS, name, "layout.tmpl", "parts.tmpl"))
}

var (
	page         = parse("page.tmpl")
	roadworksTpl = parse("roadworks.tmpl")
	setupPage    = parse("setup.tmpl")
	settingsPage = parse("settings.tmpl")
	authPage     = parse("auth.tmpl")
	commutesPage = parse("commutes.tmpl")
	commutePage  = parse("commute.tmpl")
	profilePage  = parse("profile.tmpl")
	usersPage    = parse("users.tmpl")
)

// shell is what the page frame (layout.tmpl) needs: the signed-in user and the active nav item.
type shell struct {
	User     string // sign-in name; empty for an anonymous visitor of a public report
	Admin    bool
	Who      string // display name, falls back to the sign-in name (not "Name": pages embed shell and have their own)
	Active   string // report | roadworks | commutes | profile | users | settings | setup
	NewWorks int    // roadworks on a route first seen this week, for the nav badge
	Here     string // query of the report page being shown, so section links keep the commute
	Picker   []tab  // the commute picker of the report and roadworks pages; empty with one commute
	PickName string // what the picker shows: a commute's name or "All commutes"
	Clock    string // auto | 24 | 12: how the page script shows times of day
	Units    string // metric | imperial: how it shows distances and speeds
}

// Initials for the avatar: first letters of the first two words of the display name.
func (sh shell) Initials() string {
	var out []rune
	for _, w := range strings.Fields(sh.Who) {
		out = append(out, []rune(strings.ToUpper(w))[0])
		if len(out) == 2 {
			break
		}
	}
	return string(out)
}

// frame fills the shell for a page.
func (s *Server) frame(r *http.Request, active string) shell {
	sh := shell{Active: active}
	if u, ok := me(r); ok {
		sh.User, sh.Who, sh.Admin = u.Username, u.Name(), u.Admin()
		sh.Clock, sh.Units = u.TimeFormat, u.Units
	}
	if id, _ := s.subject(r); id != 0 {
		if n, err := s.Store.NewRoadworks(r.Context(), id, time.Now().Add(-48*time.Hour), time.Now().Add(-7*24*time.Hour)); err == nil {
			sh.NewWorks = n
		}
	}
	return sh
}

type Server struct {
	Live      *config.Live
	Store     *store.Store
	Searchers func(*config.Config) []provider.Searcher // address search; nil = from the configured keys
	Providers func(*config.Config) []provider.Provider // routing; nil = from the configured keys

	sm   *scs.SessionManager
	oidc oidcCache
}

func (s *Server) Handler() http.Handler {
	s.sm = newSessions(s.Store)
	mux := http.NewServeMux()
	mux.Handle("GET /{$}", s.viewer(http.HandlerFunc(s.index)))
	mux.Handle("GET /roadworks", s.viewer(http.HandlerFunc(s.roadworksPage)))
	mux.Handle("GET /profile/export.csv", s.member(http.HandlerFunc(s.csv)))
	mux.Handle("GET /static/", staticFiles())
	mux.Handle("GET /api/v1/status", s.api(http.HandlerFunc(s.apiStatus)))
	mux.Handle("GET /api/v1/report", s.api(http.HandlerFunc(s.apiReport)))
	mux.Handle("GET /api/v1/query", s.api(http.HandlerFunc(s.apiQuery)))
	mux.Handle("POST /api/v1/query", s.api(http.HandlerFunc(s.apiQuery)))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	mux.HandleFunc("GET /register", s.registerGet)
	mux.HandleFunc("POST /register", s.registerPost)
	mux.HandleFunc("GET /login", s.loginGet)
	mux.HandleFunc("POST /login", s.loginPost)
	mux.HandleFunc("POST /logout", s.logout)
	mux.HandleFunc("GET /auth/oidc/login", s.oidcStart)
	mux.HandleFunc("GET /auth/oidc/callback", s.oidcCallback)
	mux.Handle("GET /setup", s.member(http.HandlerFunc(s.setupGet)))
	mux.Handle("POST /setup", s.admin(http.HandlerFunc(s.setupPost)))
	mux.Handle("POST /settings/keycheck", s.admin(http.HandlerFunc(s.keyCheckHandler)))
	mux.Handle("GET /settings", s.admin(http.HandlerFunc(s.settingsGet)))
	mux.Handle("POST /settings", s.admin(http.HandlerFunc(s.settingsPost)))
	mux.Handle("GET /settings/search", s.member(http.HandlerFunc(s.search)))
	mux.Handle("GET /users", s.admin(http.HandlerFunc(s.usersGet)))
	mux.Handle("POST /users", s.admin(http.HandlerFunc(s.usersPost)))
	mux.Handle("GET /profile", s.member(http.HandlerFunc(s.profileGet)))
	mux.Handle("POST /profile", s.member(http.HandlerFunc(s.profilePost)))
	mux.Handle("GET /commutes", s.member(http.HandlerFunc(s.commutesGet)))
	mux.Handle("GET /commute", s.member(http.HandlerFunc(s.commuteGet)))
	mux.Handle("POST /commute", s.member(http.HandlerFunc(s.commutePost)))
	mux.Handle("POST /commute-delete", s.member(http.HandlerFunc(s.commuteDelete)))
	mux.Handle("POST /commute-test", s.member(http.HandlerFunc(s.commuteTest)))
	mux.Handle("POST /profile/tokens", s.member(http.HandlerFunc(s.tokenCreate)))
	mux.Handle("POST /profile/token-delete", s.member(http.HandlerFunc(s.tokenDelete)))
	// Reject cross-origin writes (login CSRF, settings changes from other sites).
	return http.NewCrossOriginProtection().Handler(s.sm.LoadAndSave(s.identify(mux)))
}

// commuteView is the report body of one commute.
type commuteView struct {
	ID          int64
	Name        string
	Route       string // "from → to" labels; only shown to signed-in users
	Window      string
	Days        string
	Target      string // arrive-by time, if set
	Observed    template.HTML
	Heat        *heatmap
	Predicted   template.HTML
	PredictedOn string
	Months      template.HTML
	Recs        []Recommendation // each day's pick (with a target: by on-time chance)
	Fast        []Recommendation // each day's fastest slot
	Best        *Recommendation  // fastest pick of any day
	Seasons     []seasonRow
	MonthRows   []MonthStat
	Paused      string // why this commute is not sampled, if it is not
}

type seasonRow struct {
	Name string
	Stat
}

type legendItem struct{ Name, Class string }

// tab is one entry of the commute switcher.
type tab struct {
	ID      int64
	Name    string
	Current bool
}

type pageData struct {
	shell
	Generated  string
	Provider   string
	Providers  []string
	Samples    int
	Spark      template.HTML
	Legend     []legendItem
	C          *commuteView   // the picked commute; nil on the overview or without commutes
	All        []overviewCard // the overview of all commutes
	Totals     overviewTotals
	TargetNote string
	Setup      string // why sampling is paused, if it is
	SignedIn   bool
}

// Query keeps the chosen commute and source in links.
func (d *pageData) Query(commute int64, prov string) string {
	q := url.Values{}
	if commute != 0 {
		q.Set("commute", strconv.FormatInt(commute, 10))
	} else if d.C == nil && len(d.All) > 0 {
		q.Set("commute", "all")
	}
	if prov != "" {
		q.Set("provider", prov)
	}
	if len(q) == 0 {
		return "./"
	}
	return "?" + q.Encode()
}

// CommuteID is the shown commute, or 0.
func (d *pageData) CommuteID() int64 {
	if d.C == nil {
		return 0
	}
	return d.C.ID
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

// pick is the commute the report and roadworks pages show: ?commute=ID or ?commute=all, else the
// last one picked in this browser session; 0 means all of them. One commute is always picked.
func (s *Server) pick(r *http.Request, commutes []store.Commute) int64 {
	ctx := r.Context()
	var id int64
	if q := r.URL.Query().Get("commute"); q != "" {
		id, _ = strconv.ParseInt(q, 10, 64) // "all" parses as 0
		s.sm.Put(ctx, "pick", id)
	} else {
		id = s.sm.GetInt64(ctx, "pick")
	}
	if len(commutes) == 1 {
		return commutes[0].ID
	}
	for _, c := range commutes {
		if c.ID == id {
			return id
		}
	}
	return 0
}

// picker fills the commute picker of the frame.
func picker(sh *shell, commutes []store.Commute, picked int64) {
	sh.PickName = "All commutes"
	if len(commutes) < 2 {
		return
	}
	sh.Picker = append(sh.Picker, tab{0, "All commutes", picked == 0})
	for _, c := range commutes {
		sh.Picker = append(sh.Picker, tab{c.ID, c.Name, c.ID == picked})
		if c.ID == picked {
			sh.PickName = c.Name
		}
	}
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	owner, signedIn := s.subject(r)
	commutes, err := s.Store.CommutesOf(ctx, owner)
	if err != nil {
		slog.Error("report", "err", err)
		http.Error(w, "report failed", http.StatusInternalServerError)
		return
	}
	picked := s.pick(r, commutes)
	data, err := s.build(ctx, commutes, picked, r.URL.Query().Get("provider"), signedIn)
	if err != nil {
		slog.Error("report", "err", err)
		http.Error(w, "report failed", http.StatusInternalServerError)
		return
	}
	data.shell = s.frame(r, "report")
	picker(&data.shell, commutes, picked)
	if r.URL.RawQuery != "" {
		data.Here = data.Query(data.CommuteID(), r.URL.Query().Get("provider"))
	}
	render(w, page, http.StatusOK, data)
}

// targetOn is the arrive-by time on weekday d, or nil.
func targetOn(cm store.Commute, d time.Weekday) *slots.Clock {
	if t := cm.On(d); t.HasTarget {
		return &t.Target
	}
	return nil
}

// byDays groups the commute's days (Monday first) by a per-day text: "07:00–08:00" when every day
// has the same, else "07:00–08:00 Mon–Thu, 06:30–07:30 Fri". Days without a value are left out.
func byDays(cm store.Commute, text func(store.DayTimes) string) string {
	var order []string
	group := map[string][]time.Weekday{}
	for _, d := range []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday, time.Saturday, time.Sunday} {
		if !slots.HasDay(cm.Weekdays, d) {
			continue
		}
		t := text(cm.On(d))
		if t == "" {
			continue
		}
		if _, ok := group[t]; !ok {
			order = append(order, t)
		}
		group[t] = append(group[t], d)
	}
	if len(order) == 1 && len(group[order[0]]) == len(cm.Weekdays) {
		return order[0]
	}
	var parts []string
	for _, t := range order {
		parts = append(parts, t+" "+daysText(group[t]))
	}
	return strings.Join(parts, ", ")
}

func windowText(cm store.Commute) string {
	return byDays(cm, func(t store.DayTimes) string { return t.Window.From.String() + "–" + t.Window.To.String() })
}

func targetText(cm store.Commute) string {
	return byDays(cm, func(t store.DayTimes) string {
		if !t.HasTarget {
			return ""
		}
		return t.Target.String()
	})
}

// daysText is a compact weekday list: "Mon–Fri", "Wed", "Mon, Wed, Fri".
func daysText(days []time.Weekday) string {
	list := store.WeekdayList(days)
	switch list {
	case "Mon,Tue,Wed,Thu,Fri":
		return "Mon–Fri"
	case "Mon,Tue,Wed,Thu,Fri,Sat,Sun":
		return "every day"
	case "Sat,Sun":
		return "weekends"
	}
	return strings.ReplaceAll(list, ",", ", ")
}

func routeText(c store.Commute) string {
	from, to := c.OriginLabel, c.DestinationLabel
	if from == "" {
		from = c.Origin
	}
	if to == "" {
		to = c.Destination
	}
	return from + " → " + to
}

// pausedReason says why a commute is not sampled, or "".
func pausedReason(cfg *config.Config, c store.Commute) string {
	switch {
	case !c.Ready():
		return "start or destination missing"
	case !c.Enabled:
		return "paused"
	case c.Provider != "" && len(collector.For(collector.Providers(cfg), c)) == 0:
		return "no " + c.Provider + " API key"
	}
	return ""
}

// pickProvider is the asked-for provider, else google when it has data (most accurate), else the one with most samples.
func pickProvider(provs []string, prov string) string {
	if prov == "" && len(provs) > 0 {
		prov = provs[0]
		for _, p := range provs {
			if p == "google" {
				prov = p
			}
		}
	}
	return prov
}

func (s *Server) build(ctx context.Context, commutes []store.Commute, picked int64, prov string, signedIn bool) (*pageData, error) {
	cfg := s.Live.Get()
	provs, err := s.Store.Providers(ctx)
	if err != nil {
		return nil, err
	}
	prov = pickProvider(provs, prov)
	d := &pageData{
		Generated: time.Now().In(cfg.Location).Format("Mon 02 Jan 2006 15:04"),
		Provider:  prov, Providers: provs, SignedIn: signedIn,
	}
	if n, err := s.Store.UserCount(ctx); err == nil && n == 0 {
		d.Setup = "no account yet"
	} else if err := cfg.Validate(); err != nil {
		d.Setup = err.Error()
	} else if len(collector.Active(commutes)) == 0 {
		d.Setup = "no active commute yet"
	}
	if len(commutes) == 0 {
		return d, nil
	}
	if picked == 0 {
		return d, s.overview(ctx, d, commutes, prov, signedIn)
	}
	cm := commutes[0]
	for _, c := range commutes {
		if c.ID == picked {
			cm = c
		}
	}

	obs, err := s.Store.Points(ctx, cm, prov, "observed")
	if err != nil {
		return nil, err
	}
	pred, err := s.Store.Points(ctx, cm, prov, "predicted")
	if err != nil {
		return nil, err
	}
	d.Samples = len(obs)
	v := &commuteView{ID: cm.ID, Name: cm.Name, Window: windowText(cm), Target: targetText(cm),
		Days: daysText(cm.Weekdays), Paused: pausedReason(cfg, cm)}
	if signedIn {
		v.Route = routeText(cm)
	}
	d.C = v

	days := append([]time.Weekday(nil), cm.Weekdays...)
	sort.Slice(days, func(i, j int) bool { return (days[i]+6)%7 < (days[j]+6)%7 }) // Mon first
	for i, wd := range days {
		d.Legend = append(d.Legend, legendItem{weekdayNames[wd], seriesClasses[i%len(seriesClasses)]})
	}
	if v.Target != "" {
		d.TargetNote = "Picks are the latest departures that still arrive by " + v.Target + " on 9 of 10 trips."
	}

	var xs []string
	for _, c := range cm.Span().Clocks(cfg.Step) {
		xs = append(xs, c.String())
	}
	var series []Series
	for i, c := range Curves(obs, days, xs) {
		vals := map[string]float64{}
		for k, st := range c.Stats {
			vals[k] = st.Median
		}
		series = append(series, Series{Name: weekdayNames[c.Weekday], Class: seriesClasses[i%len(seriesClasses)], Values: vals})
		if rec, ok := Recommend(c, nil); ok {
			v.Fast = append(v.Fast, rec)
		}
		if rec, ok := Recommend(c, targetOn(cm, c.Weekday)); ok {
			v.Recs = append(v.Recs, rec)
			if v.Best == nil || rec.Median < v.Best.Median {
				r := rec
				v.Best = &r
			}
		}
	}
	v.Observed = LineChart(SizeMain, cm.Name+": median observed drive time by departure", xs, series)
	v.Heat = newHeatmap(series, xs)
	d.Spark = Sparkline(dailyMeans(obs, 30))

	// most recent predicted curve
	latest := ""
	for _, p := range pred {
		if p.LocalDate > latest {
			latest = p.LocalDate
		}
	}
	if latest != "" {
		vals := map[string]float64{}
		for _, p := range pred {
			if p.LocalDate == latest {
				vals[p.Slot] = float64(p.DurationS) / 60
			}
		}
		if t, err := time.Parse("2006-01-02", latest); err == nil {
			v.PredictedOn = t.Format("Mon 02 Jan 2006")
		}
		v.Predicted = LineChart(SizeWide, cm.Name+": provider prediction", xs, []Series{{Name: "Predicted", Class: "c1", Values: vals, Area: true}})
	}

	v.MonthRows = Months(obs)
	var cats []string
	var vals []float64
	var tips []string
	for _, m := range v.MonthRows {
		cats = append(cats, m.Month)
		vals = append(vals, m.Mean)
		tips = append(tips, fmt.Sprintf("%s · mean %s · median %s · %d samples", m.Month, fmtMin(m.Mean), fmtMin(m.Median), m.N))
	}
	v.Months = BarChart(SizeWide, cm.Name+": mean drive time per month", cats, vals, tips)
	seas := Seasons(obs)
	for _, name := range []string{"Winter", "Spring", "Summer", "Autumn"} {
		if st, ok := seas[name]; ok {
			v.Seasons = append(v.Seasons, seasonRow{name, st})
		}
	}
	return d, nil
}

func (s *Server) csv(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="commute-samples.csv"`)
	cw := csv.NewWriter(w)
	if err := s.Store.ExportRows(r.Context(), uid(r), cw.Write); err != nil {
		slog.Error("csv export", "err", err)
	}
	cw.Flush()
}
