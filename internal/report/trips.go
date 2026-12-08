package report

import (
	"context"
	"errors"
	"fmt"
	"html"
	"html/template"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/samumatic/wannlos/internal/collector"
	"github.com/samumatic/wannlos/internal/config"
	"github.com/samumatic/wannlos/internal/holidays"
	"github.com/samumatic/wannlos/internal/slots"
	"github.com/samumatic/wannlos/internal/store"
)

// Trips are one-off drives: planned once, forecast again as the day comes closer, checked live on
// the day (collector/trips.go runs the checks). These pages list them, plan new ones and show one.

var (
	tripsPage = parse("trips.tmpl")
	tripPage  = parse("trip.tmpl")
)

// tripOption is a commute a trip can be planned from.
type tripOption struct {
	ID       int64
	Label    string // "Work · Home"
	From, To string // its departure window, to prefill the form
	Selected bool
}

type tripRow struct {
	ID              int64
	Wd, Date        string // "Sun", "13 Dec"
	Name, Route     string
	Holiday         string
	Leave, Dur      string // the latest forecast's best start and drive time; "" before the first check
	State, StateCls string
	Small           string
}

type tripsView struct {
	shell
	Options        []tripOption
	Day, From, To  string
	MinDay, MaxDay string
	Errors         map[string]string
	Upcoming, Done []tripRow
	Full           bool   // the account has as many upcoming trips as allowed
	NoKey          bool   // no traffic key: nothing can be checked
	Room           string // "Today: 112 of 150 Google requests used."
	Every, Refine  int    // minutes between starts a forecast asks for; starts it adds around the quickest
	MaxTrips       int
	DaysAhead      int
}

// tripsGet shows the user's trips and the form to plan one.
func (s *Server) tripsGet(w http.ResponseWriter, r *http.Request) {
	s.renderTrips(w, r, http.StatusOK, nil)
}

func (s *Server) renderTrips(w http.ResponseWriter, r *http.Request, code int, form *tripsView) {
	ctx := r.Context()
	cfg := s.Live.Get()
	now := s.now().In(cfg.Location)
	v := tripsView{shell: s.frame(r, "trips"), Every: int(collector.TripEvery / time.Minute), Refine: collector.TripRefineMax, MaxTrips: collector.TripsPerUser, DaysAhead: collector.TripDaysAhead,
		MinDay: now.Format("2006-01-02"), MaxDay: now.AddDate(0, 0, collector.TripDaysAhead).Format("2006-01-02"),
		NoKey: cfg.Validate() != nil}
	if form != nil {
		v.Day, v.From, v.To, v.Errors = form.Day, form.From, form.To, form.Errors
	}
	commutes, err := s.Store.CommutesOf(ctx, uid(r))
	if err != nil {
		slog.Error("trips", "err", err)
		http.Error(w, "trips failed", http.StatusInternalServerError)
		return
	}
	picked := int64(0)
	if form != nil && len(form.Options) == 1 {
		picked = form.Options[0].ID
	}
	for _, row := range fold(commutes) {
		for _, c := range row.Trips {
			if !c.Ready() {
				continue
			}
			label := c.Name
			if len(row.Trips) > 1 && row.Name != c.Name {
				label = row.Name + " · " + c.Name
			}
			w := c.Span()
			v.Options = append(v.Options, tripOption{c.ID, label, w.From.String(), w.To.String(), c.ID == picked})
		}
	}
	if v.Day == "" {
		v.Day = now.AddDate(0, 0, 1).Format("2006-01-02")
	}
	if v.From == "" && len(v.Options) > 0 {
		o := v.Options[0]
		for _, x := range v.Options {
			if x.Selected {
				o = x
			}
		}
		v.From, v.To = o.From, o.To
	}
	trips, err := s.Store.TripsOf(ctx, uid(r))
	if err != nil {
		slog.Error("trips", "err", err)
		http.Error(w, "trips failed", http.StatusInternalServerError)
		return
	}
	upcoming := 0
	for _, t := range trips {
		row := s.tripRow(ctx, cfg.Location, t, now)
		if t.Day >= now.Format("2006-01-02") {
			upcoming++
			v.Upcoming = append(v.Upcoming, row)
		} else {
			v.Done = append(v.Done, row)
		}
	}
	for i, j := 0, len(v.Done)-1; i < j; i, j = i+1, j-1 { // newest first
		v.Done[i], v.Done[j] = v.Done[j], v.Done[i]
	}
	v.Full = upcoming >= collector.TripsPerUser
	v.Room = s.roomText(ctx, now)
	render(w, tripsPage, code, v)
}

// roomText says how much of the providers' daily allowance is used today.
func (s *Server) roomText(ctx context.Context, now time.Time) string {
	cfg := s.Live.Get()
	used, err := s.Store.CallsOn(ctx, now.Format("2006-01-02"))
	if err != nil {
		return ""
	}
	var parts []string
	for _, p := range s.providers(cfg) {
		parts = append(parts, fmt.Sprintf("%d of %d %s", used[p.Name()], collector.Cap(cfg, p.Name()), providerName(p.Name())))
	}
	if len(parts) == 0 {
		return ""
	}
	return "Used today: " + strings.Join(parts, ", ") + " requests."
}

// tripRow sums a trip up for the list.
func (s *Server) tripRow(ctx context.Context, loc *time.Location, t store.Trip, now time.Time) tripRow {
	d := t.Date(loc)
	row := tripRow{ID: t.ID, Wd: d.Format("Mon"), Date: d.Format("2 Jan"), Name: t.Name, Route: tripRoute(t),
		Holiday: holidays.Route(t.Origin, t.Destination).Holiday(d)}
	xs, err := s.Store.TripSamples(ctx, t.ID)
	if err != nil {
		return row
	}
	a := analyse(xs)
	past := t.Day < now.Format("2006-01-02")
	switch {
	case a.Latest == nil && past:
		row.State = "Not checked"
	case a.Latest == nil:
		row.State, row.Small = "Waiting", "first check within a minute"
		if t.Note != "" {
			row.State, row.StateCls, row.Small = "Held back", "badge--warning", "waits for tomorrow's requests"
		}
	default:
		best := a.Latest.Best()
		row.Leave, row.Dur = best.String(), fmtMin(a.Latest.Min[best])
		row.State, row.StateCls = "Forecast", "badge--info"
		if a.Changed() != "" {
			row.State, row.StateCls = "Changed", "badge--warning"
		}
		if acc := a.Accuracy(); past && acc != nil {
			row.State, row.StateCls = acc.Badge(), "badge--success"
			if acc.Off() >= 10 {
				row.StateCls = "badge--warning"
			}
			row.Dur = "live " + fmtMin(acc.Live)
		}
		row.Small = fmt.Sprintf("%d requests", len(xs))
		if !past {
			if next := nextCheck(s.Live.Get(), t, now); next != "" {
				row.Small = "next check " + next
			}
		}
	}
	return row
}

func tripRoute(t store.Trip) string {
	from, to := t.OriginLabel, t.DestinationLabel
	if from == "" {
		from = "Start"
	}
	if to == "" {
		to = "Destination"
	}
	return from + " → " + to
}

// nextCheck names when the next check of t runs, "" when none is left.
func nextCheck(cfg *config.Config, t store.Trip, now time.Time) string {
	for _, ch := range collector.PlanTrip(cfg, t) {
		switch {
		case ch.Kind == "forecast" && ch.At.After(now) && ch.At.After(t.LastCheck):
			return checkWhen(ch.At, now)
		case ch.Kind == "live" && ch.End.After(now):
			if ch.At.After(now) {
				return checkWhen(ch.At, now)
			}
			return "live, every 30 min"
		}
	}
	return ""
}

// checkWhen is a check time as seen from now: "today 03:00", "tomorrow 03:00", "Sat 03:00".
func checkWhen(at, now time.Time) string {
	switch daysAhead(at, now) {
	case 0:
		return "today " + at.Format("15:04")
	case 1:
		return "tomorrow " + at.Format("15:04")
	}
	return at.Format("Mon 2 Jan, 15:04")
}

// tripsPost plans a trip from one of the user's commutes.
func (s *Server) tripsPost(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cfg := s.Live.Get()
	now := s.now().In(cfg.Location)
	f := &tripsView{Day: strings.TrimSpace(r.PostFormValue("day")), From: strings.TrimSpace(r.PostFormValue("from")),
		To: strings.TrimSpace(r.PostFormValue("to")), Errors: map[string]string{}}
	id, _ := strconv.ParseInt(r.PostFormValue("commute"), 10, 64)
	f.Options = []tripOption{{ID: id}}
	cm, err := s.Store.CommuteOf(ctx, uid(r), id)
	if err != nil || !cm.Ready() {
		f.Errors["commute"] = "Pick one of your commutes."
	}
	day, err := time.ParseInLocation("2006-01-02", f.Day, cfg.Location)
	today := now.Format("2006-01-02")
	switch {
	case err != nil:
		f.Errors["day"] = "Pick a day."
	case f.Day < today:
		f.Errors["day"] = "Pick today or a day ahead."
	case day.After(now.AddDate(0, 0, collector.TripDaysAhead)):
		f.Errors["day"] = fmt.Sprintf("Pick a day in the next %d days: traffic forecasts don't reach further.", collector.TripDaysAhead)
	}
	w8, err := slots.ParseWindow(f.From + "-" + f.To)
	switch {
	case err != nil || w8.To <= w8.From:
		f.Errors["window"] = "Give a start and a later end, like 12:00 and 21:00."
	case time.Duration(w8.To-w8.From)*time.Minute > collector.TripMaxWindow:
		f.Errors["window"] = fmt.Sprintf("Keep the window to %d hours or less.", int(collector.TripMaxWindow.Hours()))
	case f.Day == today && !w8.To.On(day, cfg.Location).After(now.Add(collector.TripEvery)):
		f.Errors["window"] = "That window is over or about to end today."
	}
	trips, err := s.Store.TripsOf(ctx, uid(r))
	if err != nil {
		http.Error(w, "trips failed", http.StatusInternalServerError)
		return
	}
	n := 0
	for _, t := range trips {
		if t.Day >= today {
			n++
		}
	}
	if n >= collector.TripsPerUser {
		f.Errors["full"] = fmt.Sprintf("You have %d trips coming up, the most at a time. Delete one first.", n)
	}
	if len(f.Errors) > 0 {
		s.renderTrips(w, r, http.StatusUnprocessableEntity, f)
		return
	}
	tid, err := s.Store.CreateTrip(ctx, store.Trip{UserID: uid(r), CommuteID: cm.ID, Name: cm.Name, Origin: cm.Origin,
		OriginLabel: cm.OriginLabel, Destination: cm.Destination, DestinationLabel: cm.DestinationLabel, Day: f.Day,
		Window: w8, Created: s.now()})
	if err != nil {
		slog.Error("create trip", "err", err)
		http.Error(w, "saving the trip failed", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "trips/"+strconv.FormatInt(tid, 10), http.StatusSeeOther)
}

// tripDelete removes one of the user's trips.
func (s *Server) tripDelete(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := s.Store.DeleteTrip(r.Context(), uid(r), id); err != nil {
		if errors.Is(err, store.ErrNoTrip) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "deleting failed", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "../../trips", http.StatusSeeOther)
}

// ---- one trip ----

type tripCheckRow struct {
	When, What string
	Done       bool
}

type tripFact struct {
	Term string
	Text template.HTML // built from clock times and numbers only
}

type tripDetail struct {
	shell
	T         store.Trip
	Heading   string
	Route     string
	Chips     []headChip
	F         *forecast // the latest forecast; nil before the first answer
	AskedAt   string
	Source    string
	Best      string
	Arrive    string
	Lead      template.HTML // built from clock times and numbers only
	Moved     bool
	Facts     []tripFact
	Changed   string
	Chart     template.HTML
	Legend    []legendItem
	Checks    []tripCheckRow
	Note      string
	Waiting   bool // no answer yet, a check is coming
	Past      bool
	Live      int // live answers so far
	CallsUsed int
	CallsPlan int
}

func (s *Server) tripGet(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cfg := s.Live.Get()
	now := s.now().In(cfg.Location)
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	t, err := s.Store.TripOf(ctx, uid(r), id)
	if errors.Is(err, store.ErrNoTrip) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "trip failed", http.StatusInternalServerError)
		return
	}
	xs, err := s.Store.TripSamples(ctx, t.ID)
	if err != nil {
		http.Error(w, "trip failed", http.StatusInternalServerError)
		return
	}
	v := tripDetail{shell: s.frame(r, "trips"), T: t, Route: tripRoute(t), Note: t.Note, CallsUsed: len(xs)}
	v.Base = "../"
	day := t.Date(cfg.Location)
	v.Heading = day.Format("Mon 2 Jan") + " · " + t.Name
	v.Title = "Trips"
	v.Past = t.Day < now.Format("2006-01-02")
	v.Chips = append(v.Chips, headChip{"clock", t.Window.From.String() + "–" + t.Window.To.String()})
	v.Chips = append(v.Chips, headChip{"calendar-stats", day.Format("Monday") + ", " + relDay(day, now)})
	if h := holidays.Route(t.Origin, t.Destination).Holiday(day); h != "" {
		v.Chips = append(v.Chips, headChip{"flag", h + " · public holiday"})
	}
	if t.CommuteID != 0 {
		if wk := s.routeWorks(ctx, t.CommuteID, now); wk != "" && !strings.HasPrefix(wk, "None") {
			v.Chips = append(v.Chips, headChip{"barrier-block", "Roadworks: " + strings.ToLower(wk[:1]) + wk[1:]})
		}
	}
	for _, ch := range collector.PlanTrip(cfg, t) {
		v.CallsPlan += ch.Calls
	}
	a := analyse(xs)
	v.Live = len(a.Live)
	if f := a.Latest; f != nil {
		v.F = f
		best := f.Best()
		bm := f.Min[best]
		v.AskedAt = checkAsked(f.At.In(cfg.Location), now)
		v.Source = providerName(f.Provider)
		v.Best = best.String()
		v.Arrive = best.On(day, cfg.Location).Add(time.Duration(bm * float64(time.Minute))).Format("15:04")
		v.Lead = template.HTML(fmt.Sprintf("Arrive about <b>%s</b>, <b>%s</b> on the road", v.Arrive, fmtMin(bm)))
		if worst := f.Worst(); f.Min[worst]-bm >= 1 {
			v.Lead += template.HTML(fmt.Sprintf(", %s less than at %s", fmtMin(f.Min[worst]-bm), worst))
		}
		if e, ok := f.Earlier(); ok {
			v.Facts = append(v.Facts, tripFact{"Earlier?", template.HTML(fmt.Sprintf("Leave <b>%s</b>, about %s", e, fmtMin(f.Min[e])))})
		}
		if from, to, ok := f.Avoid(); ok {
			v.Facts = append(v.Facts, tripFact{"Avoid", template.HTML(fmt.Sprintf("<b>%s–%s</b>, up to %s", from, to, fmtMin(f.Min[f.Worst()])))})
		}
		if acc := a.Accuracy(); acc != nil {
			v.Facts = append(v.Facts, tripFact{"Live on the day", template.HTML(fmt.Sprintf("At %s: %s, the forecast said %s", acc.Slot, fmtMin(acc.Live), fmtMin(acc.Forecast)))})
		}
		v.Facts = append(v.Facts, tripFact{"Requests so far", template.HTML(fmt.Sprintf("%d of about %d", v.CallsUsed, v.CallsPlan))})
		v.Changed = a.Changed()
		v.Chart = tripChart(t.Window, a)
		v.Legend = []legendItem{{"Best start", "tl-best"}}
		if _, ok := f.Earlier(); ok {
			v.Legend = append(v.Legend, legendItem{"Earlier option", "tl-alt"})
		}
		if _, _, ok := f.Avoid(); ok {
			v.Legend = append(v.Legend, legendItem{"Slow", "tl-slow"})
		}
		v.Moved = a.Moved()
		if v.Moved {
			v.Legend = append(v.Legend, legendItem{"Range over the checks", "tl-range"})
		}
		if len(a.Live) > 0 || t.Day == now.Format("2006-01-02") {
			v.Legend = append(v.Legend, legendItem{"Live, on the day", "tl-live"})
		}
	} else {
		v.Waiting = !v.Past
	}
	for _, ch := range collector.PlanTrip(cfg, t) {
		row := tripCheckRow{}
		switch ch.Kind {
		case "forecast":
			row.Done = !t.LastCheck.IsZero() && !t.LastCheck.Before(ch.At)
			row.When = checkWhen(ch.At, now)
			if ch.At.Equal(t.Created.In(cfg.Location)) {
				row.When = "When planned, " + t.Created.In(cfg.Location).Format("Mon 2 Jan 15:04")
			}
			row.What = fmt.Sprintf("%s · about %d requests", ch.Label, ch.Calls)
		case "live":
			row.Done = !ch.End.After(now)
			row.When = ch.At.Format("Mon ") + ch.At.Format("15:04") + "–" + ch.End.Format("15:04")
			row.What = fmt.Sprintf("Live every 30 min · up to %d requests", ch.Calls)
		}
		v.Checks = append(v.Checks, row)
	}
	render(w, tripPage, http.StatusOK, v)
}

func relDay(d, now time.Time) string {
	switch n := daysAhead(d, now); {
	case n == 0:
		return "today"
	case n == 1:
		return "tomorrow"
	case n > 1:
		return fmt.Sprintf("in %d days", n)
	case n == -1:
		return "yesterday"
	default:
		return fmt.Sprintf("%d days ago", -n)
	}
}

func checkAsked(at, now time.Time) string {
	switch daysAhead(at, now) {
	case 0:
		return "asked today " + at.Format("15:04")
	case -1:
		return "asked yesterday " + at.Format("15:04")
	}
	return "asked " + at.Format("Mon 2 Jan 15:04")
}

// ---- reading the answers ----

// forecast is one check's answers: minutes per start.
type forecast struct {
	At       time.Time
	Provider string
	Min      map[slots.Clock]float64
}

// Starts are the starts answered, in time order.
func (f *forecast) Starts() []slots.Clock {
	out := make([]slots.Clock, 0, len(f.Min))
	for s := range f.Min {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// Best is the quickest start, the earliest of equals.
func (f *forecast) Best() slots.Clock {
	ss := f.Starts()
	best := ss[0]
	for _, s := range ss {
		if f.Min[s] < f.Min[best] {
			best = s
		}
	}
	return best
}

// Worst is the slowest start.
func (f *forecast) Worst() slots.Clock {
	ss := f.Starts()
	worst := ss[0]
	for _, s := range ss {
		if f.Min[s] > f.Min[worst] {
			worst = s
		}
	}
	return worst
}

// Earlier is the earliest start at least an hour before the best that is about as quick: within
// 3 minutes or 5 %.
func (f *forecast) Earlier() (slots.Clock, bool) {
	best := f.Best()
	bm := f.Min[best]
	for _, s := range f.Starts() {
		if s <= best-60 && f.Min[s] <= bm+math.Max(3, bm*0.05) {
			return s, true
		}
	}
	return 0, false
}

// Avoid is the run of starts around the slowest that take more than halfway from the best to the
// worst; only when the worst is at least 10 minutes slower.
func (f *forecast) Avoid() (slots.Clock, slots.Clock, bool) {
	best, worst := f.Best(), f.Worst()
	if f.Min[worst]-f.Min[best] < 10 {
		return 0, 0, false
	}
	limit := f.Min[best] + (f.Min[worst]-f.Min[best])/2
	ss := f.Starts()
	i := sort.Search(len(ss), func(i int) bool { return ss[i] >= worst })
	from, to := i, i
	for from > 0 && f.Min[ss[from-1]] >= limit {
		from--
	}
	for to < len(ss)-1 && f.Min[ss[to+1]] >= limit {
		to++
	}
	return ss[from], ss[to], true
}

func (f *forecast) slow(s slots.Clock) bool {
	from, to, ok := f.Avoid()
	return ok && s >= from && s <= to
}

// accuracy compares the live drive time at the best start with what the last forecast said.
type accuracy struct {
	Slot           slots.Clock
	Live, Forecast float64
}

func (a accuracy) Off() float64 { return math.Abs(a.Live - a.Forecast) }

// Badge is the list's short verdict: "3 min over the forecast", "on the forecast".
func (a accuracy) Badge() string {
	d := a.Live - a.Forecast
	switch {
	case math.Abs(d) < 1:
		return "On the forecast"
	case d > 0:
		return fmtMin(d) + " over the forecast"
	}
	return fmtMin(-d) + " under the forecast"
}

// answers is everything a trip has learned so far.
type answers struct {
	Checks []*forecast // forecasts with at least one answer, oldest first
	Latest *forecast
	Live   map[slots.Clock]float64
}

func analyse(xs []store.TripSample) answers {
	a := answers{Live: map[slots.Clock]float64{}}
	byAt := map[time.Time]*forecast{}
	for _, x := range xs {
		if x.DurationS <= 0 {
			continue
		}
		m := float64(x.DurationS) / 60
		if x.Kind == "observed" {
			a.Live[x.Slot] = m
			continue
		}
		f := byAt[x.CheckAt]
		if f == nil {
			f = &forecast{At: x.CheckAt, Provider: x.Provider, Min: map[slots.Clock]float64{}}
			byAt[x.CheckAt] = f
			a.Checks = append(a.Checks, f)
		}
		f.Min[x.Slot] = m
	}
	sort.SliceStable(a.Checks, func(i, j int) bool { return a.Checks[i].At.Before(a.Checks[j].At) })
	if n := len(a.Checks); n > 0 {
		a.Latest = a.Checks[n-1]
	}
	return a
}

// Changed says how the best start moved since the check before, when by 15 minutes or more.
func (a answers) Changed() string {
	n := len(a.Checks)
	if n < 2 {
		return ""
	}
	last := a.Checks[n-1]
	was, is := a.Checks[n-2].Best(), last.Best()
	d := int(is) - int(was)
	if d > -15 && d < 15 {
		return ""
	}
	// on a flat curve the pick wanders by noise: only a move that costs something counts
	if m, ok := last.Min[was]; ok && m-last.Min[is] < 2 {
		return ""
	}
	return fmt.Sprintf("The best start moved from %s to %s since the check before.", was, is)
}

// Moved reports whether more than one check answered a start, so the chart has ranges to show.
func (a answers) Moved() bool { return len(a.Checks) > 1 }

// Accuracy pairs the latest forecast's best start with the live answer closest to it (within 15
// minutes), nil while there is none.
func (a answers) Accuracy() *accuracy {
	if a.Latest == nil || len(a.Live) == 0 {
		return nil
	}
	best := a.Latest.Best()
	var pick slots.Clock
	found := false
	for s := range a.Live {
		d := int(s) - int(best)
		if d < 0 {
			d = -d
		}
		if d <= 15 && (!found || d < int(math.Abs(float64(int(pick)-int(best))))) {
			pick, found = s, true
		}
	}
	if !found {
		return nil
	}
	fm := a.Latest.Min[best]
	if v, ok := a.Latest.Min[pick]; ok {
		fm = v
	}
	return &accuracy{Slot: pick, Live: a.Live[pick], Forecast: fm}
}

// tripChart draws the latest forecast as bars by start, on a time axis across the window: the best
// start, an earlier option and the slow run stand out; thin lines show how far the checks ranged;
// dots are the live answers on the day.
func tripChart(w slots.Window, a answers) template.HTML {
	f := a.Latest
	const W, H = 640, 250 // narrower than SizeWide: on a phone the bars and labels must stay readable
	lo, hi := math.Inf(1), math.Inf(-1)
	span := func(s slots.Clock) (float64, float64) {
		l, h := math.Inf(1), math.Inf(-1)
		for _, c := range a.Checks {
			if v, ok := c.Min[s]; ok {
				l, h = math.Min(l, v), math.Max(h, v)
			}
		}
		return l, h
	}
	for _, s := range f.Starts() {
		l, h := span(s)
		lo, hi = math.Min(lo, l), math.Max(hi, h)
	}
	for _, v := range a.Live {
		lo, hi = math.Min(lo, v), math.Max(hi, v)
	}
	ymin, ymax, ystep := niceRange(lo, hi)
	if ymin > 0 && ymin > lo-ystep/2 {
		ymin = math.Max(0, ymin-ystep)
	}
	pw, ph := float64(W-padL-padR), float64(H-padT-padB)
	unit := 10.0 // minutes a bar slot stands for
	slotsN := float64(int(w.To-w.From))/unit + 1
	slotW := pw / slotsN
	x := func(c slots.Clock) float64 { return padL + slotW*(float64(int(c-w.From))/unit+0.5) }
	y := func(v float64) float64 { return padT + ph*(1-(v-ymin)/(ymax-ymin)) }
	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="chart tchart" viewBox="0 0 %d %d" role="img" aria-label="Drive time by start">`, W, H)
	if from, to, ok := f.Avoid(); ok {
		x0, x1 := x(from)-slotW/2, x(to)+slotW/2
		fmt.Fprintf(&b, `<rect class="tl-band" x="%.1f" y="%d" width="%.1f" height="%.1f" rx="4"/>`, x0, padT, x1-x0, ph)
		fmt.Fprintf(&b, `<text class="tick tl-band__label" x="%.1f" y="%d" text-anchor="middle">slow</text>`, (x0+x1)/2, padT+13)
	}
	for v := ymin; v <= ymax+1e-9; v += ystep {
		fmt.Fprintf(&b, `<line class="grid" x1="%d" x2="%d" y1="%.1f" y2="%.1f"/>`, padL, W-padR, y(v), y(v))
		fmt.Fprintf(&b, `<text class="tick" x="%d" y="%.1f" text-anchor="end" dy="0.32em">%s</text>`, padL-6, y(v), fmtMin(v))
	}
	n := 0
	for c := (w.From + 59) / 60 * 60; c <= w.To; c += 60 {
		cls := "tick"
		if n%2 == 1 {
			cls += " tick--alt"
		}
		n++
		fmt.Fprintf(&b, `<text class="%s" x="%.1f" y="%d" text-anchor="middle">%s</text>`, cls, x(c), H-padB+18, c)
	}
	best := f.Best()
	early, hasEarly := f.Earlier()
	bw := math.Min(slotW*2.2, math.Max(4, slotW*0.8))
	for _, s := range f.Starts() {
		v := f.Min[s]
		cls := "tl-bar"
		switch {
		case s == best:
			cls += " tl-best"
		case hasEarly && s == early:
			cls += " tl-alt"
		case f.slow(s):
			cls += " tl-slow"
		}
		rows := [][3]string{{strings.TrimPrefix(cls, "tl-bar "), "Forecast", fmtMin(v)}}
		var extra strings.Builder
		if l, h := span(s); h-l >= 1 {
			fmt.Fprintf(&extra, `<line class="tl-range" x1="%.1f" x2="%.1f" y1="%.1f" y2="%.1f"/>`, x(s), x(s), y(h), y(l))
			rows = append(rows, [3]string{"tl-range", "Checks ranged", fmtMin(l) + "–" + fmtMin(h)})
		}
		if lv, ok := a.Live[s]; ok {
			fmt.Fprintf(&extra, `<circle class="tl-live" cx="%.1f" cy="%.1f" r="4.5"/>`, x(s), y(lv))
			rows = append(rows, [3]string{"tl-live", "Live", fmtMin(lv)})
		}
		head := "Leave " + s.String()
		fmt.Fprintf(&b, `<g class="col" data-x="%s" data-rows="%s"><rect class="hit" x="%.1f" y="%d" width="%.1f" height="%.1f"/><rect class="%s" x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="3"/>%s<title>%s: %s</title></g>`,
			html.EscapeString(head), html.EscapeString(tipRows(rows)), x(s)-slotW/2, padT, slotW, ph,
			cls, x(s)-bw/2, y(v), bw, y(ymin)-y(v), extra.String(), html.EscapeString(head), fmtMin(v))
	}
	// live answers at starts the forecast did not ask for
	for s, lv := range a.Live {
		if _, ok := f.Min[s]; !ok && w.Contains(s) {
			fmt.Fprintf(&b, `<circle class="tl-live" cx="%.1f" cy="%.1f" r="4.5"><title>Live %s: %s</title></circle>`, x(s), y(lv), s, fmtMin(lv))
		}
	}
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}
