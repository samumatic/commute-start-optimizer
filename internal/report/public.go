package report

import (
	"html/template"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/samumatic/wannlos/internal/store"
)

// The public report is what a visitor sees without signing in, when Settings › Access allows it:
// the owner's commutes marked public, as one summary page. It is built from publicPage alone, so a
// field reaches visitors only once it is copied in here on purpose. Never on it: addresses, place
// labels, the map or any coordinates, the first and last junctions, time windows and arrive-by
// times, when the owner last drove, provider, keys, sample counts and setup warnings.

// publicPage is everything the public report shows.
type publicPage struct {
	Base    string        // <base href> below the top level
	Preview bool          // an admin looking at it signed in (?public): links keep the preview
	Routes  []publicRoute // the public routes, for the chips when there is more than one
	Name    string        // the route's name: a pair's place, else the commute's name
	Dirs    []publicDir   // the two directions of a pair
	ByTime  bool          // the commute has an arrive-by time: the days show leave-by and on-time share
	Since   string        // month of the first drive: "Oct 2026"
	Days    []publicDay
	Chart   template.HTML // typical drive by start time, per weekday
	Legend  []legendItem
	Works   []publicWork  // roadworks on the shown direction, in driving order
	Swept   bool          // a route is known, so an empty Works means none
	Trend   string        // "Steady: December about as long as November"
	Months  template.HTML // average and bad-day drive per month
}

type publicRoute struct {
	Name, Href string
	Current    bool
}

type publicDir struct {
	Name, Href string
	Current    bool
}

// publicDay is one weekday's pick: when to leave and what that drive takes.
type publicDay struct {
	Short   string // "Mon"
	Day     string // "Monday"
	Next    bool   // the next trip is on this weekday (the chart's highlighted line)
	Slot    string // "07:20"
	Typical string // "51 min"
	Note    string // "96% on time" or "saves 12 min"
}

// publicWork is a roadwork on the drive. Near either end its junctions would name where the trip
// starts or ends, so there it only says which end it is near; a junction named after the town at
// either end is hidden too.
type publicWork struct {
	Road, Section string
	Sev           string // dot colour: danger | warning | success | unknown | planned
	Delay, Note   string // "+8 min", "on 84% of trips"
	Time, Label   string // "4 mo", "left"
}

// endZone is how far from either end of a route a roadwork's junction names stay hidden.
const endZone = 10000

var publicTpl = template.Must(template.New("public.tmpl").Funcs(funcs).ParseFS(tmplFS, "public.tmpl", "layout.tmpl", "parts.tmpl"))

// publicReport serves / and /c/{id} to visitors of the public report.
func (s *Server) publicReport(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	fail := func(err error) {
		slog.Error("public report", "err", err)
		http.Error(w, "report failed", http.StatusInternalServerError)
	}
	p := publicPage{}
	if r.PathValue("id") != "" {
		p.Base = "../"
	}
	q := ""
	if _, ok := me(r); ok {
		p.Preview, q = true, "?public"
	}
	var shared []store.Commute
	if owner, err := s.Store.Owner(ctx); err == nil {
		all, err := s.Store.CommutesOf(ctx, owner.ID)
		if err != nil {
			fail(err)
			return
		}
		for _, c := range all {
			if c.Public {
				shared = append(shared, c)
			}
		}
	}
	rows := fold(shared)
	now := time.Now().In(s.Live.Get().Location)
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var row *navRow
	for i := range rows {
		if rows[i].Has(id) {
			row = &rows[i]
		}
	}
	switch {
	case len(rows) == 0:
		if id != 0 {
			http.Redirect(w, r, "../"+q, http.StatusFound)
			return
		}
		render(w, publicTpl, http.StatusOK, p)
		return
	case row == nil && id != 0: // hidden, deleted or someone else's
		http.Redirect(w, r, "../"+q, http.StatusFound)
		return
	case row == nil:
		row = &rows[0]
		id = nextTrip(*row, now).ID
	}
	for _, rw := range rows {
		p.Routes = append(p.Routes, publicRoute{Name: rw.Name, Href: "c/" + strconv.FormatInt(nextTrip(rw, now).ID, 10) + q, Current: rw.Key() == row.Key()})
	}
	if len(p.Routes) < 2 {
		p.Routes = nil
	}
	p.Name = row.Name
	if len(row.Trips) > 1 {
		for _, c := range row.Trips {
			p.Dirs = append(p.Dirs, publicDir{Name: c.Name, Href: "c/" + strconv.FormatInt(c.ID, 10) + q, Current: c.ID == id})
		}
	} else {
		p.Name = row.Trips[0].Name
	}

	d, err := s.build(ctx, shared, id, "", false)
	if err != nil {
		fail(err)
		return
	}
	if v := d.C; v != nil && d.Samples > 0 {
		p.ByTime = v.Target != ""
		p.Chart, p.Legend = v.Observed, d.Legend
		p.Trend = v.Trend
		if len(v.MonthRows) > 0 {
			p.Since = monthName(v.MonthRows[0].Month)
		}
		for _, c := range v.Days() {
			day := publicDay{Short: c.Short(), Day: c.Day(), Next: c.Next, Slot: c.Slot, Typical: c.MedianFmt()}
			if c.ArrivalLimit != "" {
				day.Note = strconv.Itoa(c.Pct()) + "% on time"
			} else {
				day.Note = "saves " + c.SavedFmt()
			}
			p.Days = append(p.Days, day)
		}
		if len(v.MonthRows) > 1 {
			p.Months = v.Months
		}
	}
	// the chart's gradients are referenced by url(#id), which <base> would point at the top level
	if p.Base != "" {
		here := template.HTMLEscapeString("c/" + strconv.FormatInt(id, 10))
		for _, h := range []*template.HTML{&p.Chart, &p.Months} {
			*h = template.HTML(strings.ReplaceAll(string(*h), `url(#`, `url(`+here+`#`))
		}
	}

	var cm []store.Commute
	for _, c := range shared {
		if c.ID == id {
			cm = append(cm, c)
		}
	}
	if rd, err := s.loadRoadworks(ctx, cm, time.Now()); err != nil {
		slog.Error("public report: roadworks", "err", err)
	} else {
		for _, t := range timelines(rd.views, cm, rd.routes, rd.durs, rd.sums) {
			if t.id == id {
				p.Swept = t.lengthM > 0
				p.Works = publicWorks(t)
			}
		}
	}
	render(w, publicTpl, http.StatusOK, p)
}

// names reports whether a junction section mentions place, the town at one end of the route.
func names(section, place string) bool {
	return len([]rune(place)) >= 3 && place != "Start" && place != "Destination" && strings.Contains(strings.ToLower(section), strings.ToLower(place))
}

// publicWorks turns a timeline's stops into the public list, junctions near either end hidden.
func publicWorks(t rwTimeline) []publicWork {
	var out []publicWork
	for _, st := range t.Stops {
		pw := publicWork{Road: st.Road, Section: st.Section(), Sev: st.Sev(), Time: st.TimeVal(), Label: st.TimeLabel()}
		switch {
		case !st.Placed || t.lengthM == 0:
			pw.Section = "On the way"
		case float64(st.FromM) < endZone && float64(st.ToM) > t.lengthM-endZone:
			pw.Section = "On the way"
		case float64(st.FromM) < endZone:
			pw.Section = "Near the start"
		case float64(st.ToM) > t.lengthM-endZone:
			pw.Section = "Near the destination"
		case names(pw.Section, t.From) || names(pw.Section, t.To): // "Hometown-Nord" names where you live
			pw.Section = "On the way"
		}
		switch {
		case st.Delay.Slowed > 0:
			pw.Delay, pw.Note = st.Delay.WhenSlowed(), "on "+strconv.Itoa(st.Delay.SlowedPct())+"% of trips"
		case st.Delay.Known():
			pw.Delay, pw.Note = "0 min", "no jams"
		case st.Status == "planned":
			pw.Delay, pw.Note = "–", "not started"
		default:
			pw.Delay, pw.Note = "–", "no trips yet"
		}
		out = append(out, pw)
	}
	return out
}
