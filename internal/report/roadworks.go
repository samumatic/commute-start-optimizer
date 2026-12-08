package report

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/samumatic/wannlos/internal/geo"
	"github.com/samumatic/wannlos/internal/roadworks"
	"github.com/samumatic/wannlos/internal/store"
)

// delayDays is how far back slowdowns are averaged.
const delayDays = 28

type rwView struct {
	store.Roadwork
	roadworks.Details
	New        bool
	FirstSeen  string
	DistanceM  int
	Commutes   []string // names of the commutes it lies on, in their driving direction
	commuteIDs []int64
	Status     string // active | planned | paused | ended
	Delay      rwDelay
	Clash      string // a coming window that falls into a commute's departure window, as text
	loc        *time.Location
	now        time.Time
}

// rwDelay is what TomTom's slowdowns at a roadwork added to the trips that passed it while it was in place.
type rwDelay struct {
	Trips, Slowed int
	AvgS, MaxS    float64
}

func (d rwDelay) Known() bool { return d.Trips > 0 }
func (d rwDelay) Avg() string { return fmtDelay(d.AvgS) }
func (d rwDelay) Max() string { return fmtDelay(d.MaxS) }

// WhenSlowedS is the average delay of the trips it slowed: what a jam there costs, where Avg
// spreads it over every trip, clear ones included.
func (d rwDelay) WhenSlowedS() float64 {
	if d.Slowed == 0 {
		return 0
	}
	return d.AvgS * float64(d.Trips) / float64(d.Slowed)
}
func (d rwDelay) WhenSlowed() string { return fmtDelay(d.WhenSlowedS()) }

// SlowedPct is the share of trips it slowed, in percent.
func (d rwDelay) SlowedPct() int {
	if d.Trips == 0 {
		return 0
	}
	return int(math.Round(float64(d.Slowed) * 100 / float64(d.Trips)))
}

// Severity is the badge colour for the delay of a slowed trip.
func (d rwDelay) Severity() string {
	switch {
	case d.WhenSlowedS() >= 180:
		return "danger"
	case d.WhenSlowedS() >= 30:
		return "warning"
	}
	return "success"
}

func fmtDelay(s float64) string {
	if s < 30 {
		return "< 1 min"
	}
	return "+" + fmtMin(s/60)
}

func (r rwView) OnRoute() bool { return len(r.Commutes) > 0 }

// Sev is the colour of the roadwork's dot on the timeline: its delay severity, "planned" before
// it starts, or "unknown" when no trip has passed it yet.
func (r rwView) Sev() string {
	switch {
	case r.Status == "planned":
		return "planned"
	case r.Delay.Known():
		return r.Delay.Severity()
	}
	return "unknown"
}

// MapURL opens the roadwork's spot on OpenStreetMap.
func (r rwView) MapURL() string {
	return fmt.Sprintf("https://www.openstreetmap.org/?mlat=%.5f&mlon=%.5f#map=15/%.5f/%.5f", r.Lat, r.Lon, r.Lat, r.Lon)
}

func (r rwView) date(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return fmtDate(t.In(r.loc), r.now.In(r.loc), false)
}

func (r rwView) StartFmt() string    { return r.date(r.Start()) }
func (r rwView) EndFmt() string      { return r.date(r.End()) }
func (r rwView) TotalEndFmt() string { return r.date(r.TotalEnd) }

// EndShort is the end date without the year when it is this year or within the next months.
func (r rwView) EndShort() string {
	e := r.End()
	if e.IsZero() {
		return ""
	}
	if e.Sub(r.now) < 300*24*time.Hour {
		return e.In(r.loc).Format("2 Jan")
	}
	return r.date(e)
}

// TotalLater reports whether the whole project runs past the current phase.
func (r rwView) TotalLater() bool {
	return !r.TotalEnd.IsZero() && r.TotalEnd.Sub(r.End()) > 24*time.Hour
}

// Daily reports a roadwork made of separate short windows (nights, single days) rather than one phase.
func (r rwView) Daily() bool {
	return len(r.Windows) > 1 || (len(r.Windows) == 1 && r.End().Sub(r.Start()) < 48*time.Hour)
}

// Next lists the windows still to come (at most 6), for roadworks made of separate windows.
func (r rwView) Next() []string {
	var out []string
	for _, w := range r.Windows {
		if w.To.After(r.now) && len(out) < 6 {
			out = append(out, r.window(w))
		}
	}
	return out
}

// MoreWindows is how many coming windows Next leaves out.
func (r rwView) MoreWindows() int {
	n := 0
	for _, w := range r.Windows {
		if w.To.After(r.now) {
			n++
		}
	}
	return max(0, n-6)
}

func (r rwView) window(w roadworks.Window) string {
	from, to := w.From.In(r.loc), w.To.In(r.loc)
	if to.Sub(from) < 24*time.Hour {
		return from.Format("Mon 2 Jan, 15:04") + "–" + to.Format("15:04")
	}
	return from.Format("Mon 2 Jan, 15:04") + " – " + to.Format("Mon 2 Jan, 15:04")
}

// When is the one-line time summary shown in the list.
func (r rwView) When() string {
	switch r.Status {
	case "planned":
		if next := r.nextWindow(); next != nil {
			return "Starts " + fmtDate(next.From.In(r.loc), r.now.In(r.loc), true)
		}
		return "Planned, start not published"
	case "paused":
		if next := r.nextWindow(); next != nil {
			return "Next: " + r.window(*next)
		}
	case "ended":
		return "Ended " + r.date(r.End())
	}
	if end := r.End(); !end.IsZero() {
		if r.Daily() {
			return "Until " + end.In(r.loc).Format("Mon 2 Jan, 15:04")
		}
		return "Until " + r.date(end) + " · " + left(end.Sub(r.now))
	}
	return "End not published"
}

func (r rwView) nextWindow() *roadworks.Window {
	for i, w := range r.Windows {
		if w.To.After(r.now) {
			return &r.Windows[i]
		}
	}
	return nil
}

// TimeNum is the roadwork's time as one short number and its label, for the list row: "6 wk" "left",
// "12 Jan" "starts", "today" "ends". Empty when nothing is published.
func (r rwView) TimeNum() (num, label string) {
	switch r.Status {
	case "planned":
		if next := r.nextWindow(); next != nil {
			return next.From.In(r.loc).Format("2 Jan"), "starts"
		}
		return "", ""
	case "paused":
		if next := r.nextWindow(); next != nil {
			return next.From.In(r.loc).Format("2 Jan"), "next"
		}
		return "", ""
	case "ended":
		return "ended", ""
	}
	end := r.End()
	if end.IsZero() {
		return "", ""
	}
	days := int(end.Sub(r.now).Hours() / 24)
	switch {
	case days < 1:
		return "today", "ends"
	case days < 14:
		return fmt.Sprintf("%d\u00a0d", days), "left"
	case days < 61:
		return fmt.Sprintf("%d\u00a0wk", days/7), "left"
	case days < 730:
		return fmt.Sprintf("%d\u00a0mo", int(math.Round(float64(days)/30.4))), "left"
	}
	return fmt.Sprintf("%.0f\u00a0yr", float64(days)/365), "left"
}

// TimeVal and TimeLabel are TimeNum's parts, for templates.
func (r rwView) TimeVal() string   { n, _ := r.TimeNum(); return n }
func (r rwView) TimeLabel() string { _, l := r.TimeNum(); return l }

// left phrases a remaining duration roughly: "3 days left", "5 months left", "2.4 years left".
func left(d time.Duration) string {
	days := int(d.Hours() / 24)
	switch {
	case days < 1:
		return "ends today"
	case days < 14:
		return plural(days, "day") + " left"
	case days < 61:
		return plural(days/7, "week") + " left"
	case days < 730:
		return plural(int(math.Round(float64(days)/30.4)), "month") + " left"
	}
	return fmt.Sprintf("%.1f years left", float64(days)/365)
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

// Progress is how far through its current phase the roadwork is, in percent; -1 when unknown.
func (r rwView) Progress() int {
	s, e := r.Start(), r.End()
	if s.IsZero() || !e.After(s) || r.Daily() || r.Status == "planned" {
		return -1
	}
	p := float64(r.now.Sub(s)) / float64(e.Sub(s)) * 100
	return int(math.Max(0, math.Min(100, p)))
}

func (r rwView) LengthFmt() string {
	if r.LengthM == 0 {
		return ""
	}
	if r.LengthM >= 1000 {
		return fmt.Sprintf("%.1f km", r.LengthM/1000)
	}
	return fmt.Sprintf("%.0f m", r.LengthM)
}

func (r rwView) WidthFmt() string {
	if r.WidthM == 0 {
		return ""
	}
	return strings.TrimSuffix(strings.TrimSuffix(fmt.Sprintf("%.2f", r.WidthM), "0"), ".0") + " m"
}

// LaneFmt summarises the lane symbols: lanes per direction and closures.
func (r rwView) LaneFmt() string {
	if r.Blocked {
		return "Road closed"
	}
	var a, b, closed int
	side := 0
	for _, s := range r.Lanes {
		switch s {
		case "SEPARATE":
			side = 1
		case "CLOSED":
			closed++
		case "ARROW_DOWN", "ARROW_UP", "ARROW_LEFT", "ARROW_RIGHT":
			if side == 0 {
				a++
			} else {
				b++
			}
		}
	}
	if a+b == 0 {
		return ""
	}
	out := fmt.Sprintf("%d + %d lanes", a, b)
	if side == 0 {
		out = plural(a, "lane")
	}
	if closed > 0 {
		out += ", " + plural(closed, "lane") + " closed"
	}
	return out
}

// Direction is the API's "From -> To" subtitle with a proper arrow.
func (r rwView) Direction() string {
	return strings.ReplaceAll(strings.TrimSpace(r.Subtitle), "->", "→")
}

// Section is the title without the road prefix, with an en dash between places ("A1 | A - B" → "A – B").
func (r rwView) Section() string {
	t := r.Title
	if _, rest, ok := strings.Cut(t, "|"); ok {
		t = strings.TrimSpace(rest)
	}
	return strings.ReplaceAll(t, " - ", " – ")
}

// rwSummary is what roadworks added to one commute's trips on average.
type rwSummary struct {
	Commute string
	Trips   int
	AvgS    float64
}

func (s rwSummary) Avg() string { return fmtDelay(s.AvgS) }

type roadworksData struct {
	shell
	OnRoute, Planned, Nearby []rwView
	Summaries                []rwSummary
	Radius                   int
	Swept                    bool   // a route is known, so the daily sweep has something to match against
	Measured                 bool   // some trips carry slowdown data
	CheckAt                  string // the daily roadworks check, "03:00"
	DelayDays                int
	Map                      template.JS
	Tiles                    string
	Timelines                []rwTimeline
	Chips                    []rwChip
}

// rwTimeline is one commute's drive from start to destination with the roadworks on it, in the
// order the car meets them.
type rwTimeline struct {
	id             int64
	lengthM        float64 // route length in metres; 0 when no route is known
	Name, From, To string
	Km             string // route length, "92 km"; empty when no route is known
	Drive          string // the usual drive time, "49 min"
	Avg            string // what roadworks add per trip on average; empty when unmeasured
	Stops          []rwStop
	Count          int // roadworks on the drive; a merged stop counts each of its parts
}

// rwStop is a roadwork on a timeline: where along the route it starts and ends, in metres.
type rwStop struct {
	rwView
	FromM, ToM int
	Placed     bool     // the route is known, so FromM and ToM mean something
	Parts      []rwStop // roadworks next to each other on the same road, shown as one stop; rwView is the one that slows trips most
}

// mergeGap is how close (metres along the route) roadworks on the same road must follow each other
// to show as one stop: a long site is often published as several pieces that start and end together.
const mergeGap = 1000

// merge joins neighbouring stops on the same road into one, keeping planned ones apart from the rest.
func merge(stops []rwStop) []rwStop {
	var out []rwStop
	for _, s := range stops {
		if n := len(out); n > 0 && s.Placed {
			last := &out[n-1]
			if last.Placed && last.Road == s.Road && (last.Status == "planned") == (s.Status == "planned") && s.FromM-last.ToM <= mergeGap {
				if last.Parts == nil {
					last.Parts = []rwStop{*last}
				}
				last.Parts = append(last.Parts, s)
				last.ToM = max(last.ToM, s.ToM)
				if s.Delay.WhenSlowedS() > last.Delay.WhenSlowedS() || (!last.Delay.Known() && s.Delay.Known()) {
					last.rwView = s.rwView
				}
				continue
			}
		}
		out = append(out, s)
	}
	return out
}

// View is the stop's roadwork, for templates that show one.
func (s rwStop) View() rwView { return s.rwView }

// IDs are the roadworks a stop shows, space separated.
func (s rwStop) IDs() string {
	if len(s.Parts) == 0 {
		return s.Identifier
	}
	ids := make([]string, len(s.Parts))
	for i, p := range s.Parts {
		ids[i] = p.Identifier
	}
	return strings.Join(ids, " ")
}

// Section of a merged stop runs from the first part's start to the last part's end ("A – B" and
// "B – C" read "A – C"), else it is the first part's with a count.
func (s rwStop) Section() string {
	if len(s.Parts) == 0 {
		return s.rwView.Section()
	}
	first, last := s.Parts[0].rwView.Section(), s.Parts[len(s.Parts)-1].rwView.Section()
	a, _, ok1 := strings.Cut(first, " – ")
	_, b, ok2 := strings.Cut(last, " – ")
	if ok1 && ok2 && a != b {
		return a + " – " + b
	}
	return fmt.Sprintf("%s +%d", first, len(s.Parts)-1)
}

// timeView is the part whose time a merged stop shows: the one that ends last, as the site is clear
// only when all of it is; for planned ones, the one that starts first.
func (s rwStop) timeView() rwView {
	v := s.rwView
	for _, p := range s.Parts {
		if s.Status == "planned" {
			if !p.Start().IsZero() && (v.Start().IsZero() || p.Start().Before(v.Start())) {
				v = p.rwView
			}
		} else if p.End().After(v.End()) {
			v = p.rwView
		}
	}
	return v
}

func (s rwStop) TimeVal() string   { return s.timeView().TimeVal() }
func (s rwStop) TimeLabel() string { return s.timeView().TimeLabel() }

// Sev is the worst of the parts' colours.
func (s rwStop) Sev() string {
	if len(s.Parts) == 0 {
		return s.rwView.Sev()
	}
	rank := map[string]int{"danger": 4, "warning": 3, "success": 2, "unknown": 1, "planned": 0}
	best := s.Parts[0].rwView.Sev()
	for _, p := range s.Parts[1:] {
		if v := p.rwView.Sev(); rank[v] > rank[best] {
			best = v
		}
	}
	return best
}

// IsNew reports whether any part is new.
func (s rwStop) IsNew() bool {
	for _, p := range s.Parts {
		if p.New {
			return true
		}
	}
	return s.New
}

// Km is where the roadwork starts along the route, "km 23".
func (s rwStop) Km() string {
	if !s.Placed {
		return ""
	}
	return fmt.Sprintf("km\u00a0%d", int(math.Round(float64(s.FromM)/1000)))
}

// timelines lays each commute's on-route roadworks out along its main route.
func timelines(views []rwView, commutes []store.Commute, routes map[int64]string, durs map[int64]float64, sums []rwSummary) []rwTimeline {
	avg := map[string]string{}
	for _, s := range sums {
		avg[s.Commute] = s.Avg()
	}
	var out []rwTimeline
	for _, c := range commutes {
		var line []geo.Point
		if p, ok := routes[c.ID]; ok {
			line = geo.Decode(p)
		}
		var stops []rwStop
		for _, v := range views {
			if !slices.Contains(v.commuteIDs, c.ID) {
				continue
			}
			st := rwStop{rwView: v}
			if len(line) > 1 {
				pts := v.Line
				if len(pts) == 0 {
					pts = []geo.Point{{Lat: v.Lat, Lon: v.Lon}}
				}
				a, _ := geo.Along(pts[0], line)
				b, _ := geo.Along(pts[len(pts)-1], line)
				st.FromM, st.ToM, st.Placed = int(math.Min(a, b)), int(math.Max(a, b)), true
			}
			stops = append(stops, st)
		}
		if len(line) < 2 && len(stops) == 0 {
			continue
		}
		sort.SliceStable(stops, func(i, j int) bool { return stops[i].FromM < stops[j].FromM })
		t := rwTimeline{id: c.ID, Name: c.Name, From: shortPlace(c.OriginLabel, "Start"), To: shortPlace(c.DestinationLabel, "Destination"), Avg: avg[c.Name], Stops: merge(stops), Count: len(stops)}
		if len(line) > 1 {
			t.lengthM = geo.Length(line)
			t.Km = fmt.Sprintf("%.0f\u00a0km", t.lengthM/1000)
		}
		if d := durs[c.ID]; d > 0 {
			t.Drive = fmtMin(d / 60)
		}
		out = append(out, t)
	}
	return out
}

// shortPlace is the town of an address label ("Street 1, 12345 Town" → "Town"), else the label's
// first part, else fallback.
func shortPlace(label, fallback string) string {
	parts := strings.Split(label, ",")
	for _, p := range parts[1:] {
		f := strings.Fields(p)
		if len(f) > 1 && len(f[0]) >= 4 && strings.Trim(f[0], "0123456789") == "" {
			return strings.Join(f[1:], " ")
		}
	}
	if p := strings.TrimSpace(parts[0]); p != "" {
		return p
	}
	return fallback
}

// rwChip filters the roadworks page to one route (chips: All · each route).
type rwChip struct {
	Name, Href string
	Current    bool
}

// roadworksPage shows the roadworks on the commutes' routes: when they run, how much they slow
// the trips that pass them, and a map.
func (s *Server) roadworksPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := me(r); !ok { // a visitor of the public report: the map would show where the routes start
		http.Redirect(w, r, "./", http.StatusFound)
		return
	}
	ctx := r.Context()
	cfg := s.Live.Get()
	now := time.Now()
	fail := func(err error) {
		slog.Error("roadworks", "err", err)
		http.Error(w, "roadworks failed", http.StatusInternalServerError)
	}
	owner, _ := s.subject(r)
	mineAll, err := s.Store.CommutesOf(ctx, owner)
	if err != nil {
		fail(err)
		return
	}
	// the page's own filter: one route (both directions of a pair) or all of them
	commutes := mineAll
	rows := fold(mineAll)
	var chips []rwChip
	picked, _ := strconv.ParseInt(r.URL.Query().Get("route"), 10, 64)
	if len(rows) > 1 {
		chips = append(chips, rwChip{Name: "All", Href: "roadworks"})
		for _, row := range rows {
			on := row.Has(picked)
			chips = append(chips, rwChip{Name: row.Name, Href: "roadworks?route=" + strconv.FormatInt(row.Key(), 10), Current: on})
			if on {
				commutes = row.Trips
			}
		}
		if len(commutes) == len(mineAll) {
			chips[0].Current = true
		}
	}
	rd, err := s.loadRoadworks(ctx, commutes, now)
	if err != nil {
		fail(err)
		return
	}
	views, sums, routes, durs := rd.views, rd.sums, rd.routes, rd.durs
	d := roadworksData{shell: s.frame(r, "roadworks"), Chips: chips, Radius: int(cfg.RoadworksRadius), Swept: len(routes) > 0,
		Measured: rd.measured, DelayDays: delayDays, Tiles: cfg.MapTiles, CheckAt: cfg.RoadworksAt.String()}
	d.Summaries = sums
	for _, v := range views {
		switch {
		case !v.OnRoute():
			d.Nearby = append(d.Nearby, v)
		case v.Status == "planned":
			d.Planned = append(d.Planned, v)
		default:
			d.OnRoute = append(d.OnRoute, v)
		}
	}
	d.Timelines = timelines(views, commutes, routes, durs, sums)
	d.Map = mapData(d, commutes, routes, durs)
	render(w, roadworksTpl, http.StatusOK, d)
}

// rwData is what the roadworks on some commutes' routes come to: each one with its delay, what they
// add per commute, and the routes and usual drive times they were placed on.
type rwData struct {
	views    []rwView
	sums     []rwSummary
	routes   map[int64]string
	durs     map[int64]float64
	measured bool // traffic samples exist, so delays mean something
}

// loadRoadworks gathers the roadworks on or near the commutes' routes and what they cost.
func (s *Server) loadRoadworks(ctx context.Context, commutes []store.Commute, now time.Time) (rwData, error) {
	cfg := s.Live.Get()
	rws, err := s.Store.Roadworks(ctx, now.Add(-48*time.Hour))
	if err != nil {
		return rwData{}, err
	}
	on, err := s.Store.RoadworkRoutes(ctx)
	if err != nil {
		return rwData{}, err
	}
	samples, err := s.Store.TrafficSamples(ctx, now.Add(-delayDays*24*time.Hour))
	if err != nil {
		return rwData{}, err
	}
	all, err := s.Store.CommuteRoutes(ctx, now.Add(-14*24*time.Hour))
	if err != nil {
		return rwData{}, err
	}
	routes, err := s.Store.MainRoutes(ctx, now.Add(-14*24*time.Hour))
	if err != nil {
		return rwData{}, err
	}
	durs, err := s.Store.RouteDurations(ctx, now.Add(-14*24*time.Hour))
	if err != nil {
		return rwData{}, err
	}
	rws, routes = mine(rws, on, commutes, all, routes, cfg.RoadworksRadius)
	views, sums := analyzeRoadworks(rws, on, samples, commutes, now, cfg.Location)
	return rwData{views: views, sums: sums, routes: routes, durs: durs, measured: len(samples) > 0}, nil
}

// mine keeps what concerns the given commutes: the roadworks on or near their routes (the sweep
// stores those near anyone's route) and their main routes.
func mine(rws []store.Roadwork, on map[string][]int64, commutes []store.Commute, all map[int64][]string,
	main map[int64]string, radius float64) ([]store.Roadwork, map[int64]string) {
	own := map[int64]bool{}
	var lines [][]geo.Point
	for _, c := range commutes {
		own[c.ID] = true
		for _, p := range all[c.ID] {
			lines = append(lines, geo.Decode(p))
		}
	}
	keep := rws[:0:0]
	for _, rw := range rws {
		ok := false
		for _, id := range on[rw.Identifier] {
			ok = ok || own[id]
		}
		d := math.Inf(1)
		for _, l := range lines {
			if ok {
				break
			}
			d = math.Min(d, geo.DistanceToRoute(geo.Point{Lat: rw.Lat, Lon: rw.Lon}, l))
		}
		if ok || d <= radius {
			if !ok {
				rw.DistanceM = d
			}
			keep = append(keep, rw)
		}
	}
	routes := map[int64]string{}
	for id, p := range main {
		if own[id] {
			routes[id] = p
		}
	}
	return keep, routes
}

// analyzeRoadworks builds the views, sorted by status and delay, and one delay summary per commute.
func analyzeRoadworks(rws []store.Roadwork, on map[string][]int64, samples []store.TrafficSample,
	commutes []store.Commute, now time.Time, loc *time.Location) ([]rwView, []rwSummary) {
	names := map[int64]string{}
	for _, c := range commutes {
		names[c.ID] = c.Name
	}
	// Everything the first sweep found was there before the app looked, so it isn't new.
	var first time.Time
	for _, rw := range rws {
		if first.IsZero() || rw.FirstSeen.Before(first) {
			first = rw.FirstSeen
		}
	}
	views := make([]rwView, 0, len(rws))
	onCommute := map[int64][]int{} // commute id -> indexes into views
	for _, rw := range rws {
		v := rwView{Roadwork: rw, Details: roadworks.ParseDetails(rw.Raw), loc: loc, now: now,
			New: now.Sub(rw.FirstSeen) < 7*24*time.Hour && rw.FirstSeen.Sub(first) >= 24*time.Hour, FirstSeen: fmtDate(rw.FirstSeen.In(loc), now.In(loc), false),
			DistanceM: int(rw.DistanceM)}
		v.Status = status(v.Details, now)
		for _, id := range on[rw.Identifier] {
			if n, ok := names[id]; ok {
				v.Commutes = append(v.Commutes, n)
				v.commuteIDs = append(v.commuteIDs, id)
				onCommute[id] = append(onCommute[id], len(views))
			}
		}
		views = append(views, v)
	}
	for _, c := range commutes {
		for _, i := range onCommute[c.ID] {
			if views[i].Clash == "" {
				views[i].Clash = clash(views[i], c, now, loc)
			}
		}
	}

	// Slowdowns are matched to the roadworks in place at the time of each trip. A trip's total counts
	// each slowdown once, even where it touches several adjacent roadworks.
	type acc struct {
		trips, slowed int
		sum, max      float64
	}
	per := make([]acc, len(views))
	tot := map[int64]*rwSummary{}
	for _, smp := range samples {
		idx := onCommute[smp.CommuteID]
		if len(idx) == 0 {
			continue
		}
		var active []int
		for _, i := range idx {
			if views[i].ActiveAt(smp.DepartureAt) && len(views[i].Line) > 1 {
				active = append(active, i)
			}
		}
		sum := tot[smp.CommuteID]
		if sum == nil {
			sum = &rwSummary{Commute: names[smp.CommuteID]}
			tot[smp.CommuteID] = sum
		}
		sum.Trips++
		if len(active) == 0 {
			continue
		}
		got := make([]float64, len(active))
		var trip float64
		for _, sd := range smp.Slowdowns {
			pts := geo.Decode(sd.Polyline)
			// A queue often runs past several adjacent roadworks. Its delay goes to one: the
			// bottleneck, where the queue clears (nearest its end).
			best, bestD := -1, math.Inf(1)
			for k, i := range active {
				if slowdownAt(pts, views[i].Line) {
					if d := geo.DistanceToRoute(pts[len(pts)-1], views[i].Line); d < bestD {
						best, bestD = k, d
					}
				}
			}
			if best >= 0 {
				got[best] += float64(sd.DelayS)
				trip += float64(sd.DelayS)
			}
		}
		sum.AvgS += trip
		for k, i := range active {
			a := &per[i]
			a.trips++
			a.sum += got[k]
			a.max = math.Max(a.max, got[k])
			if got[k] > 0 {
				a.slowed++
			}
		}
	}
	for i, a := range per {
		if a.trips > 0 {
			views[i].Delay = rwDelay{Trips: a.trips, Slowed: a.slowed, AvgS: a.sum / float64(a.trips), MaxS: a.max}
		}
	}
	var sums []rwSummary
	for _, c := range commutes {
		if s := tot[c.ID]; s != nil && s.Trips > 0 {
			s.AvgS /= float64(s.Trips)
			sums = append(sums, *s)
		}
	}
	rank := map[string]int{"active": 0, "paused": 1, "planned": 2, "ended": 3}
	sort.SliceStable(views, func(i, j int) bool {
		a, b := views[i], views[j]
		if rank[a.Status] != rank[b.Status] {
			return rank[a.Status] < rank[b.Status]
		}
		if a.Delay.AvgS != b.Delay.AvgS {
			return a.Delay.AvgS > b.Delay.AvgS
		}
		return a.Start().Before(b.Start())
	})
	return views, sums
}

func status(d roadworks.Details, now time.Time) string {
	switch {
	case d.ActiveAt(now):
		return "active"
	case len(d.Windows) > 0 && !d.End().After(now):
		return "ended"
	case len(d.Windows) > 0 && d.Start().Before(now):
		return "paused" // between two windows
	}
	return "planned"
}

// slowdownAt reports whether a slowdown belongs to a roadwork: it runs along it, or its queue
// ends within a kilometre before the roadwork starts, heading the same way.
func slowdownAt(sd, work []geo.Point) bool {
	if len(sd) < 2 || len(work) < 2 {
		return false
	}
	if geo.Overlap(sd, work, 50) > 0 {
		return true
	}
	end := sd[len(sd)-1]
	return geo.DistanceToRoute(end, work[:1]) <= 1000 && geo.Overlap(sd[len(sd)-2:], work[:2], 1000) > 0
}

// clash describes the first coming window of a roadwork that overlaps the commute's departure window
// on one of its days, for roadworks made of short windows (nights, single days) or not started yet.
func clash(v rwView, c store.Commute, now time.Time, loc *time.Location) string {
	if !v.Daily() && v.Status != "planned" {
		return ""
	}
	for _, w := range v.Windows {
		if !w.To.After(now) {
			continue
		}
		start := w.From.In(loc)
		for d := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, loc); d.Before(w.To); d = d.AddDate(0, 0, 1) {
			if !c.Runs(d) {
				continue
			}
			win := c.On(d.Weekday()).Window
			from, to := win.From.On(d, loc), win.To.On(d, loc)
			if w.From.Before(to) && w.To.After(from) && to.After(now) {
				return fmt.Sprintf("In place during your %s window on %s", c.Name, d.Format("Mon 2 Jan"))
			}
		}
	}
	return ""
}

// mapData is the JSON the page's map script draws: routes, then roadworks with their state.
func mapData(d roadworksData, commutes []store.Commute, routes map[int64]string, durs map[int64]float64) template.JS {
	type line = [][2]float64
	conv := func(pts []geo.Point) line {
		out := make(line, len(pts))
		for i, p := range pts {
			out[i] = [2]float64{math.Round(p.Lat*1e5) / 1e5, math.Round(p.Lon*1e5) / 1e5}
		}
		return out
	}
	type route struct {
		Name      string  `json:"name"`
		Line      line    `json:"line"`
		DurationS float64 `json:"duration_s,omitempty"` // average drive, for the playback
	}
	type work struct {
		ID     string   `json:"id"`
		Title  string   `json:"title"`
		Status string   `json:"status"`
		Sev    string   `json:"sev,omitempty"`
		Delay  string   `json:"delay,omitempty"`
		When   string   `json:"when"`
		Line   line     `json:"line"`
		Near   bool     `json:"near,omitempty"`
		On     []string `json:"on,omitempty"` // commutes it lies on, in their driving direction
	}
	out := struct {
		Routes []route `json:"routes"`
		Works  []work  `json:"works"`
	}{Routes: []route{}, Works: []work{}}
	for _, c := range commutes {
		if p, ok := routes[c.ID]; ok {
			out.Routes = append(out.Routes, route{Name: c.Name, Line: conv(geo.Decode(p)), DurationS: math.Round(durs[c.ID])})
		}
	}
	add := func(vs []rwView, near bool) {
		for _, v := range vs {
			pts := v.Line
			if len(pts) == 0 {
				pts = []geo.Point{{Lat: v.Lat, Lon: v.Lon}}
			}
			wk := work{ID: v.Identifier, Title: v.Road + " · " + v.Section(), Status: v.Status, When: v.When(), Line: conv(pts), Near: near, On: v.Commutes}
			if v.Delay.Known() {
				wk.Sev = v.Delay.Severity()
				if v.Delay.Slowed > 0 {
					wk.Delay = fmt.Sprintf("%s when slowed (%d of %d trips)", v.Delay.WhenSlowed(), v.Delay.Slowed, v.Delay.Trips)
				}
			}
			out.Works = append(out.Works, wk)
		}
	}
	add(d.Nearby, true)
	add(d.Planned, false)
	add(d.OnRoute, false)
	b, err := json.Marshal(out)
	if err != nil {
		return "{}"
	}
	return template.JS(b)
}
