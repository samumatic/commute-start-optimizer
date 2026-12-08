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
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/samumatic/wannlos/internal/collector"
	"github.com/samumatic/wannlos/internal/config"
	"github.com/samumatic/wannlos/internal/provider"
	"github.com/samumatic/wannlos/internal/roadworks"
	"github.com/samumatic/wannlos/internal/slots"
	"github.com/samumatic/wannlos/internal/store"
)

//go:embed *.tmpl
var tmplFS embed.FS

// static holds the stylesheet, Sakani's design tokens and the Geist font (see static/LICENSES.md).
//
//go:embed static
var staticFS embed.FS

var funcs = template.FuncMap{"icon": icon, "asset": asset, "provider": providerName, "date": func(t time.Time) string { return fmtDate(t, time.Now(), false) }, "last": func(v any) int { return reflect.ValueOf(v).Len() - 1 }}

func parse(name string) *template.Template {
	return template.Must(template.New(name).Funcs(funcs).ParseFS(tmplFS, name, "layout.tmpl", "parts.tmpl"))
}

var (
	page         = parse("page.tmpl")
	roadworksTpl = parse("roadworks.tmpl")
	setupPage    = parse("setup.tmpl")
	settingsPage = parse("settings.tmpl")
	authPage     = parse("auth.tmpl")
	commutePage  = parse("commute.tmpl")
	profilePage  = parse("profile.tmpl")
	usersPage    = parse("users.tmpl")
)

// shell is what the page frame (layout.tmpl) needs: the signed-in user and the active nav item.
type shell struct {
	User     string // sign-in name; empty for an anonymous visitor of a public report
	Sub      string // line under the name in the sidebar: the sign-in name, never an email
	Admin    bool
	Who      string // display name, falls back to the sign-in name (not "Name": pages embed shell and have their own)
	Active   string // report | roadworks | trips | profile | users | settings | setup
	NewWorks int    // roadworks on a route first seen this week, for the nav badge
	Here     string // the report page being shown (path and query), so section links keep it
	Base     string // <base href> of pages below the top level (/c/{id}), so relative links keep working
	Nav      navList
	Routes   int    // rows in the commute list; with one there is no list and no Today page
	Today    bool   // the Today page is shown
	Title    string // the page's name in the top bar
	Clock    string // auto | 24 | 12: how the page script shows times of day
	Units    string // metric | imperial: how it shows distances and speeds
}

// Multi reports whether the sidebar lists the commutes (more than one route).
func (sh shell) Multi() bool { return sh.Routes > 1 }

// ReportHref is the Report link with one route: its page, with the section links.
func (sh shell) ReportHref() string {
	if sh.Here != "" {
		return sh.Here
	}
	return "./"
}

// Icon of the page in the phone's top bar.
func (sh shell) Icon() string {
	switch sh.Active {
	case "roadworks":
		return "barrier-block"
	case "trips":
		return "map-2"
	case "profile":
		return "user"
	case "users":
		return "users"
	case "settings", "setup":
		return "settings"
	}
	return "route"
}

// AccountPage reports whether the page is one of the account menu's (profile, users, settings).
func (sh shell) AccountPage() bool {
	return sh.Active == "profile" || sh.Active == "users" || sh.Active == "settings"
}

// Initials for the avatar: first letters of the first two words of the display name.
func (sh shell) Initials() string { return initials(sh.Who) }

func initials(name string) string {
	var out []rune
	for _, w := range strings.Fields(name) {
		out = append(out, []rune(strings.ToUpper(w))[0])
		if len(out) == 2 {
			break
		}
	}
	return string(out)
}

var titles = map[string]string{"settings": "Settings", "profile": "Profile", "users": "Users", "roadworks": "Roadworks",
	"setup": "Getting started", "commute": "Commute", "report": "Commute report", "trips": "Trips"}

// frame fills the shell for a page.
func (s *Server) frame(r *http.Request, active string) shell { return s.frameFor(r, active, 0) }

// frameFor fills the shell for a page that shows commute current (0: none), with the commute list.
func (s *Server) frameFor(r *http.Request, active string, current int64) shell {
	sh := shell{Active: active, Title: titles[active]}
	if u, ok := me(r); ok {
		sh.User, sh.Who, sh.Admin = u.Username, u.Name(), u.Admin()
		sh.Sub = u.Username
		if strings.Contains(sh.Sub, "@") { // never an email on screen
			sh.Sub = "single sign-on"
			if u.SSO == "" {
				sh.Sub = "password sign-in"
			}
		}
		sh.Clock, sh.Units = u.TimeFormat, u.Units
	}
	id, _ := s.subject(r)
	if id == 0 {
		return sh
	}
	if n, err := s.Store.NewRoadworks(r.Context(), id, time.Now().Add(-48*time.Hour), time.Now().Add(-7*24*time.Hour)); err == nil {
		sh.NewWorks = n
	}
	commutes, err := s.Store.CommutesOf(r.Context(), id)
	if err != nil {
		slog.Error("commute list", "err", err)
		return sh
	}
	now := time.Now().In(s.Live.Get().Location)
	rows := navRows(commutes, now, s.todayPicks(r.Context(), commutes, now), current)
	sh.Routes = len(rows)
	sh.Nav = newNavList(rows, r.URL.Query().Get("q"))
	return sh
}

type Server struct {
	Live      *config.Live
	Store     *store.Store
	Searchers func(*config.Config) []provider.Searcher // address search; nil = from the configured keys
	Providers func(*config.Config) []provider.Provider // routing; nil = from the configured keys
	Now       func() time.Time                         // the clock for "next trip"; nil = time.Now

	sm    *scs.SessionManager
	oidc  oidcCache
	picks pickCache
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Server) Handler() http.Handler {
	s.sm = newSessions(s.Store)
	mux := http.NewServeMux()
	mux.Handle("GET /{$}", s.viewer(http.HandlerFunc(s.index)))
	mux.Handle("GET /c/{id}", s.viewer(http.HandlerFunc(s.commuteReport)))
	mux.Handle("GET /roadworks", s.viewer(http.HandlerFunc(s.roadworksPage)))
	mux.Handle("GET /profile/export.csv", s.member(http.HandlerFunc(s.csv)))
	mux.Handle("GET /static/", staticFiles())
	mux.Handle("GET /api/v1/status", s.api(http.HandlerFunc(s.apiStatus)))
	mux.Handle("GET /api/v1/report", s.api(http.HandlerFunc(s.apiReport)))
	mux.Handle("GET /api/v1/query", s.api(http.HandlerFunc(s.apiQuery)))
	mux.Handle("POST /api/v1/query", s.api(http.HandlerFunc(s.apiQuery)))
	mux.HandleFunc("GET /robots.txt", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "User-agent: *\nDisallow: /\n") })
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
	mux.Handle("GET /commutes", http.RedirectHandler("/", http.StatusMovedPermanently)) // retired: the list is the sidebar
	mux.Handle("GET /trips", s.member(http.HandlerFunc(s.tripsGet)))
	mux.Handle("POST /trips", s.member(http.HandlerFunc(s.tripsPost)))
	mux.Handle("GET /trips/{id}", s.member(http.HandlerFunc(s.tripGet)))
	mux.Handle("POST /trips/{id}/delete", s.member(http.HandlerFunc(s.tripDelete)))
	mux.Handle("GET /commute", s.member(http.HandlerFunc(s.commuteGet)))
	mux.Handle("POST /commute", s.member(http.HandlerFunc(s.commutePost)))
	mux.Handle("POST /commute-delete", s.member(http.HandlerFunc(s.commuteDelete)))
	mux.Handle("POST /commute-pause", s.member(http.HandlerFunc(s.commutePause)))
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
	Route       string     // "from → to" labels; only shown to signed-in users
	Window      string     // when and which days: "06:30–08:30, Mon–Fri"
	When        []headChip // the same in pieces for the page head: "06:30–08:30", "Mon–Fri"
	Target      string     // arrive-by time, if set
	Observed    template.HTML
	Heat        *heatmap
	Predicted   template.HTML
	PredictedOn string
	Months      template.HTML
	Trend       string           // the monthly chart's heading: how the last month compares
	Recs        []Recommendation // each day's pick (with a target: by on-time chance)
	Fast        []Recommendation // each day's fastest slot
	Next        *nextView        // when to leave on the next trip
	Seasons     []seasonRow
	MonthRows   []MonthStat
	Paused      string // why this commute is not sampled, if it is not
	Enabled     bool
}

type seasonRow struct {
	Name string
	Stat
}

type legendItem struct{ Name, Class string }

// tab is one direction of a route in the page header.
type tab struct {
	ID      int64
	Name    string
	Current bool
}

// flash is what the commute form and the delete button report after they send you to a report page.
type flash struct {
	Saved, New bool
	Notes      []string
	Deleted    string
}

type pageData struct {
	shell
	LastDrive string // date of the newest observed drive: "today", "yesterday", "Mon 30 Nov"
	lastDate  string // the same as YYYY-MM-DD
	Provider  string
	Providers []string
	Samples   int
	// HolidayDrives counts the observed drives left out because they fell on a public holiday
	HolidayDrives int
	Legend        []legendItem
	provAsked     string
	C             *commuteView   // the shown commute; nil on the Today page or without commutes
	All           []overviewCard // the overview of all commutes
	Totals        overviewTotals
	TargetNote    string
	Setup         string // why sampling is paused, if it is
	NoKey         bool   // no traffic data key at all: one banner says so, cards don't repeat it
	SignedIn      bool
	Weekday       string // today, on the Today page
	Place         string // the route's name when it is a pair (the header shows the directions under it)
	Dirs          []tab  // the two directions of a pair
	Reverse       bool   // the commute has a return trip
	Works         string // the roadworks on the shown trip: "3 active now, 5 planned"
	RouteKey      int64  // the route's id in the roadworks filter
	Flash         flash
}

// path is the link to the page shown: the commute's or Today.
func (d *pageData) path(id int64) string {
	if id != 0 {
		return "c/" + strconv.FormatInt(id, 10)
	}
	return "./"
}

// Query links to this page with another data source.
func (d *pageData) Query(prov string) string {
	if prov == "" {
		return d.path(d.CommuteID())
	}
	return d.path(d.CommuteID()) + "?" + url.Values{"provider": {prov}}.Encode()
}

// DirHref links to one direction of the pair, keeping the data source.
func (d *pageData) DirHref(id int64) string {
	q := ""
	if p := d.ProvQ(); p != "" {
		q = "?" + p
	}
	return d.path(id) + q
}

// ProvQ is the data source asked for in the link, as a query, or "".
func (d *pageData) ProvQ() string {
	if d.provAsked == "" {
		return ""
	}
	return url.Values{"provider": {d.provAsked}}.Encode()
}

// CommuteID is the shown commute, or 0.
func (d *pageData) CommuteID() int64 {
	if d.C == nil {
		return 0
	}
	return d.C.ID
}

// dayCard is one weekday in the "day by day" row under the next trip.
type dayCard struct {
	Recommendation
	Next bool       // the next trip is on this weekday
	Heat []heatCell // the day's heatmap row, shown when there is no arrival target
}

// Short is the weekday's three-letter name.
func (c dayCard) Short() string { return c.Day()[:3] }

// Days is one card per weekday that has a pick: with an arrival target the leave-by pick,
// otherwise the fastest start.
func (v *commuteView) Days() []dayCard {
	src := v.Fast
	if v.Target != "" {
		src = v.Recs
	}
	var out []dayCard
	for _, r := range src {
		c := dayCard{Recommendation: r, Next: v.Next != nil && v.Next.Day == r.Day()}
		if v.Heat != nil {
			for _, row := range v.Heat.Rows {
				if row.Name == c.Short() {
					c.Heat = row.Cells
				}
			}
		}
		out = append(out, c)
	}
	return out
}

// LastMonth and PrevMonth are the newest two months with drives, for the trend figures.
func (v *commuteView) LastMonth() *MonthStat { return v.month(1) }
func (v *commuteView) PrevMonth() *MonthStat { return v.month(2) }

func (v *commuteView) month(back int) *MonthStat {
	if len(v.MonthRows) < back {
		return nil
	}
	return &v.MonthRows[len(v.MonthRows)-back]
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

// withQuery appends the request's query, without the keys in drop, to a relative link.
func withQuery(link string, q url.Values, drop ...string) string {
	q2 := url.Values{}
	for k, v := range q {
		q2[k] = v
	}
	for _, k := range drop {
		q2.Del(k)
	}
	if len(q2) == 0 {
		return link
	}
	return link + "?" + q2.Encode()
}

// index is the Today page: every commute with today's departure. Old links (?commute=ID, ?commute=all)
// move to the commute's own page, and with a single route the page is that route's report.
func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	if u, ok := me(r); !ok || (u.Admin() && r.URL.Query().Has("public")) { // visitors (only with the public report on), or an admin's preview
		s.publicReport(w, r)
		return
	}
	ctx := r.Context()
	q := r.URL.Query()
	owner, signedIn := s.subject(r)
	commutes, err := s.Store.CommutesOf(ctx, owner)
	if err != nil {
		slog.Error("report", "err", err)
		http.Error(w, "report failed", http.StatusInternalServerError)
		return
	}
	if old := q.Get("commute"); old != "" {
		to := "./"
		if id, err := strconv.ParseInt(old, 10, 64); err == nil {
			for _, c := range commutes {
				if c.ID == id {
					to = "c/" + old
				}
			}
		}
		http.Redirect(w, r, withQuery(to, q, "commute"), http.StatusMovedPermanently)
		return
	}
	now := time.Now().In(s.Live.Get().Location)
	if rows := fold(commutes); len(rows) == 1 {
		next := nextTrip(rows[0], now)
		http.Redirect(w, r, withQuery("c/"+strconv.FormatInt(next.ID, 10), q), http.StatusFound)
		return
	}
	data, err := s.build(ctx, commutes, 0, q.Get("provider"), signedIn)
	if err != nil {
		slog.Error("report", "err", err)
		http.Error(w, "report failed", http.StatusInternalServerError)
		return
	}
	data.provAsked = q.Get("provider")
	data.shell = s.frame(r, "report")
	data.Today, data.Title = data.Routes > 1, "Today"
	if data.Routes == 0 {
		data.Title = titles["report"]
	}
	data.Flash.Deleted = q.Get("deleted")
	picks := s.todayPicks(ctx, commutes, now)
	for i := range data.All {
		c := &data.All[i]
		for _, cm := range commutes {
			if cm.ID == c.ID {
				c.Leave = todayLeave(cm, now, picks)
			}
		}
	}
	sort.SliceStable(data.All, func(i, j int) bool {
		a, b := data.All[i].Leave, data.All[j].Leave
		if (a == "") != (b == "") {
			return b == ""
		}
		return a < b
	})
	data.Weekday = weekdayNames[now.Weekday()]
	if p := q.Get("provider"); p != "" {
		data.Here = "./?" + url.Values{"provider": {p}}.Encode()
	}
	render(w, page, http.StatusOK, data)
}

// commuteReport is one commute's report at /c/{id}. A trip with a return trip shows both
// directions in the header.
func (s *Server) commuteReport(w http.ResponseWriter, r *http.Request) {
	if u, ok := me(r); !ok || (u.Admin() && r.URL.Query().Has("public")) { // visitors (only with the public report on), or an admin's preview
		s.publicReport(w, r)
		return
	}
	ctx := r.Context()
	q := r.URL.Query()
	owner, signedIn := s.subject(r)
	commutes, err := s.Store.CommutesOf(ctx, owner)
	if err != nil {
		slog.Error("report", "err", err)
		http.Error(w, "report failed", http.StatusInternalServerError)
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var row *navRow
	rows := fold(commutes)
	for i := range rows {
		if rows[i].Has(id) {
			row = &rows[i]
		}
	}
	if row == nil { // deleted, or someone else's
		http.Redirect(w, r, "../", http.StatusFound)
		return
	}
	data, err := s.build(ctx, commutes, id, q.Get("provider"), signedIn)
	if err != nil {
		slog.Error("report", "err", err)
		http.Error(w, "report failed", http.StatusInternalServerError)
		return
	}
	data.provAsked = q.Get("provider")
	data.shell = s.frameFor(r, "report", id)
	data.Base = "../"
	data.Here = data.Query(data.provAsked)
	data.RouteKey = row.Key()
	data.Reverse = len(row.Trips) > 1
	data.Title = data.C.Name
	if len(row.Trips) > 1 { // a pair is named after the place; the header names the directions
		data.Place = row.Name
		data.Title = data.Place
		for _, c := range row.Trips {
			data.Dirs = append(data.Dirs, tab{c.ID, c.Name, c.ID == id})
		}
	}
	// chart gradients are referenced by url(#id); under <base> some browsers resolve that against the
	// base, so the charts name this page in full
	here := "c/" + strconv.FormatInt(id, 10)
	if r.URL.RawQuery != "" {
		here += "?" + r.URL.RawQuery
	}
	for _, h := range []*template.HTML{&data.C.Observed, &data.C.Predicted, &data.C.Months} {
		*h = template.HTML(strings.ReplaceAll(string(*h), `url(#`, `url(`+template.HTMLEscapeString(here)+`#`))
	}
	data.Works = s.routeWorks(ctx, id, time.Now())
	data.Flash = flash{Saved: q.Get("saved") != "", New: q.Get("new") != "", Notes: q["note"], Deleted: q.Get("deleted")}
	render(w, page, http.StatusOK, data)
}

// routeWorks sums up the roadworks on commute id's route in its driving direction, as the roadworks page
// lists them: "3 active now, 5 planned". Ended ones and those only near the route don't count.
func (s *Server) routeWorks(ctx context.Context, id int64, now time.Time) string {
	rws, err := s.Store.Roadworks(ctx, now.Add(-48*time.Hour))
	if err != nil {
		return ""
	}
	on, err := s.Store.RoadworkRoutes(ctx)
	if err != nil {
		return ""
	}
	return worksText(rws, on, id, now)
}

// worksText counts the roadworks on commute id by status.
func worksText(rws []store.Roadwork, on map[string][]int64, id int64, now time.Time) string {
	var active, later int
	for _, rw := range rws {
		if !slices.Contains(on[rw.Identifier], id) {
			continue
		}
		switch status(roadworks.ParseDetails(rw.Raw), now) {
		case "active":
			active++
		case "planned", "paused":
			later++
		}
	}
	switch {
	case active == 0 && later == 0:
		return "None active or planned"
	case later == 0:
		return fmt.Sprintf("%d active now", active)
	case active == 0:
		return fmt.Sprintf("None active now, %d planned", later)
	}
	return fmt.Sprintf("%d active now, %d planned", active, later)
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

// scheduleText is the window with its days: "06:30–08:30, Mon–Fri", or when days differ just the
// grouped form "15:30–18:30 Mon–Thu, 13:00–16:00 Fri", which already names every day.
func scheduleText(cm store.Commute) string {
	w := windowText(cm)
	if strings.Contains(w, " ") {
		return w
	}
	return w + ", " + daysText(cm.Weekdays)
}

// scheduleParts splits the schedule for the page head: the window and its days, or one piece per
// group when days differ ("15:30–18:30 Mon–Thu", "13:00–16:00 Fri").
func scheduleParts(cm store.Commute) []headChip {
	w := windowText(cm)
	if !strings.Contains(w, " ") {
		return []headChip{{"clock", w}, {"calendar-stats", daysText(cm.Weekdays)}}
	}
	var out []headChip
	for _, p := range strings.Split(w, ", ") {
		out = append(out, headChip{"clock", p})
	}
	return out
}

// headChip is one fact in the page head, with its icon.
type headChip struct{ Icon, Text string }

func targetText(cm store.Commute) string {
	return byDays(cm, func(t store.DayTimes) string {
		if !t.HasTarget {
			return ""
		}
		return t.Target.String()
	})
}

// daysText is a compact weekday list: "Mon–Fri", "Wed", "Mon, Wed, Fri", "Mon–Thu".
func daysText(days []time.Weekday) string {
	list := store.WeekdayList(days)
	switch list {
	case "Mon,Tue,Wed,Thu,Fri,Sat,Sun":
		return "every day"
	case "Sat,Sun":
		return "weekends"
	}
	// runs of three or more days in a row (Monday first) become "Mon–Thu"
	names := strings.Split(list, ",")
	idx := func(n string) int { return strings.Index("MonTueWedThuFriSatSun", n) / 3 }
	var parts []string
	for i := 0; i < len(names); {
		j := i
		for j+1 < len(names) && idx(names[j+1]) == idx(names[j])+1 {
			j++
		}
		if j-i >= 2 {
			parts = append(parts, names[i]+"–"+names[j])
		} else {
			parts = append(parts, names[i:j+1]...)
		}
		i = j + 1
	}
	return strings.Join(parts, ", ")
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
		return "no " + providerName(c.Provider) + " key"
	}
	return ""
}

// providerName is how a data source is written on pages.
func providerName(p string) string {
	switch p {
	case "google":
		return "Google"
	case "tomtom":
		return "TomTom"
	}
	return p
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
		Provider: prov, Providers: provs, SignedIn: signedIn,
	}
	if n, err := s.Store.UserCount(ctx); err == nil && n == 0 {
		d.Setup = "no account yet"
	} else if err := cfg.Validate(); err != nil {
		d.Setup, d.NoKey = err.Error(), cfg.GoogleKey == "" && cfg.TomTomKey == ""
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
	obs, d.HolidayDrives = cm.Workdays(obs)
	pred, err := s.Store.Points(ctx, cm, prov, "predicted")
	if err != nil {
		return nil, err
	}
	d.Samples = len(obs)
	d.noteDrives(obs, s.now().In(cfg.Location))
	v := &commuteView{ID: cm.ID, Name: cm.Name, Window: scheduleText(cm), When: scheduleParts(cm), Target: targetText(cm),
		Paused: pausedReason(cfg, cm), Enabled: cm.Enabled}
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
	for _, c := range cm.SpanSlots(cfg.Step) {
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
		}
	}
	// Colour for meaning: the day the next-trip card is about stays in full colour, the others step
	// back, so five weekday lines don't need the legend to be read.
	if n := newNext(cm, v.Recs, nil, s.now().In(cfg.Location)); n != nil {
		focus := weekdayNames[n.Rec.Weekday]
		shown := 0
		for _, sr := range series {
			if len(sr.Values) > 0 {
				shown++
			}
		}
		if shown > 1 {
			for i := range series {
				if series[i].Name != focus {
					series[i].Class += " is-muted"
				}
			}
			for i := range d.Legend {
				if d.Legend[i].Name != focus {
					d.Legend[i].Class += " is-muted"
				}
			}
			// draw the focus line last, on top of the others
			sort.SliceStable(series, func(i, j int) bool { return series[i].Name != focus && series[j].Name == focus })
		}
	}
	v.Observed = LineChart(SizeMain, cm.Name+": median observed drive time by departure", xs, series)
	var dayNames []string
	for _, wd := range days {
		dayNames = append(dayNames, weekdayNames[wd])
	}
	v.Heat = newHeatmap(series, xs, dayNames)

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
			v.PredictedOn = fmtDate(t, time.Now().In(cfg.Location), false)
		}
		v.Predicted = LineChart(SizeWide, cm.Name+": provider prediction", xs, []Series{{Name: "Predicted", Class: "c1", Values: vals, Area: true}})
	}

	v.MonthRows = Months(obs)
	v.Next = newNext(cm, v.Recs, v.MonthRows, s.now().In(cfg.Location))
	var months []string
	avg, bad := map[string]float64{}, map[string]float64{}
	for _, m := range v.MonthRows {
		months = append(months, m.MonthFmt())
		avg[m.MonthFmt()], bad[m.MonthFmt()] = m.Mean, m.P90
	}
	v.Months = LineChart(SizeWide, cm.Name+": average and bad-day drive per month", months,
		[]Series{{Name: "Average", Class: "c1", Values: avg}, {Name: "Bad day", Class: "c2", Values: bad}})
	v.Trend = trendText(v.MonthRows)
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
