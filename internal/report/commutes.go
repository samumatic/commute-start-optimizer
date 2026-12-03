package report

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/collector"
	"github.com/samumatic/commute-start-optimizer/internal/config"
	"github.com/samumatic/commute-start-optimizer/internal/provider"
	"github.com/samumatic/commute-start-optimizer/internal/slots"
	"github.com/samumatic/commute-start-optimizer/internal/store"
)

// Commute management: the list with the projected request budget (/commutes) and the
// add/edit form (/commute). Pages sit at the top level so relative links keep working.

type addrView struct {
	Name     string // form field prefix: origin | dest
	Title    string
	Query    string // text shown in the search box
	Coords   string // "lat,lon" when the address resolved to a point
	Label    string
	Error    string
	Verified bool
}

// MapURL links the resolved point on OpenStreetMap.
func (a addrView) MapURL() string {
	lat, lon, ok := provider.ParseLatLon(a.Coords)
	if !ok {
		return ""
	}
	return fmt.Sprintf("https://www.openstreetmap.org/?mlat=%f&mlon=%f#map=17/%f/%f", lat, lon, lat, lon)
}

func newAddr(name, title, raw, label string) addrView {
	a := addrView{Name: name, Title: title, Label: label, Query: raw}
	if _, _, ok := provider.ParseLatLon(raw); ok {
		a.Coords, a.Verified = raw, true
		if label != "" {
			a.Query = label
		}
	}
	return a
}

type dayView struct {
	Name    string
	Checked bool
	// own times when the commute has different times per day (prefilled with the shared ones)
	From, To, Target string
	Err              string
}

type providerOption struct {
	Value, Label string
	NoKey        bool
}

type commuteForm struct {
	shell
	ID          int64
	IsNew       bool
	Name        string
	Origin      addrView
	Dest        addrView
	Days        []dayView
	From, To    string
	Target      string
	PerDay      bool // "different times per day" is on
	Provider    string
	Providers   []providerOption
	Enabled     bool
	Errors      map[string]string
	CanSearch   bool
	ReverseOf   string // name of the commute this form was prefilled from, reversed
	StepMin     int
	CallsPerDay int  // requests per provider on a sampled day with the saved window
	FromSetup   bool // the first-run guide sent the user here
}

var dayOrder = []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}

func formOf(cfg *config.Config, c store.Commute) *commuteForm {
	v := &commuteForm{
		ID: c.ID, IsNew: c.ID == 0, Name: c.Name, Enabled: c.Enabled, Provider: c.Provider,
		Origin:    newAddr("origin", "From", c.Origin, c.OriginLabel),
		Dest:      newAddr("dest", "To", c.Destination, c.DestinationLabel),
		From:      c.Window.From.String(),
		To:        c.Window.To.String(),
		Errors:    map[string]string{},
		CanSearch: cfg.GoogleKey != "" || cfg.TomTomKey != "",
		StepMin:   int(cfg.Step / time.Minute),
	}
	if c.HasTarget {
		v.Target = c.Target.String()
	}
	v.PerDay = len(c.PerDay) > 0
	for _, n := range dayOrder {
		d, _ := slots.ParseWeekdays(n)
		t := c.On(d[0])
		dv := dayView{Name: n, Checked: slots.HasDay(c.Weekdays, d[0]), From: t.Window.From.String(), To: t.Window.To.String()}
		if t.HasTarget {
			dv.Target = t.Target.String()
		}
		v.Days = append(v.Days, dv)
	}
	v.Providers = []providerOption{{"", "Every provider with a key", false},
		{"google", "Google only", cfg.GoogleKey == ""}, {"tomtom", "TomTom only", cfg.TomTomKey == ""}}
	if c.Ready() {
		cc := c
		cc.Enabled = true
		for wd := time.Sunday; wd <= time.Saturday; wd++ {
			v.CallsPerDay = max(v.CallsPerDay, collector.Calls(cfg, cc, wd))
		}
	}
	return v
}

// newCommute is what a blank form starts with: weekdays, a morning window, no target.
func newCommute() store.Commute {
	days, _ := slots.ParseWeekdays("Mon,Tue,Wed,Thu,Fri")
	w, _ := slots.ParseWindow("06:00-09:00")
	return store.Commute{Weekdays: days, Window: w, Enabled: true}
}

func (s *Server) renderCommute(w http.ResponseWriter, r *http.Request, code int, v *commuteForm) {
	v.shell = s.frame(r, "commutes")
	v.FromSetup = r.FormValue("guide") == "1"
	render(w, commutePage, code, v)
}

func (s *Server) commuteGet(w http.ResponseWriter, r *http.Request) {
	ctx, cfg := r.Context(), s.Live.Get()
	q := r.URL.Query()
	if id, err := strconv.ParseInt(q.Get("id"), 10, 64); err == nil {
		c, err := s.Store.CommuteOf(ctx, uid(r), id)
		if errors.Is(err, store.ErrNoCommute) {
			http.Redirect(w, r, "commutes", http.StatusSeeOther)
			return
		}
		if err != nil {
			slog.Error("commute", "err", err)
			http.Error(w, "loading the commute failed", http.StatusInternalServerError)
			return
		}
		s.renderCommute(w, r, http.StatusOK, formOf(cfg, c))
		return
	}
	c := newCommute()
	from := ""
	if id, err := strconv.ParseInt(q.Get("reverse"), 10, 64); err == nil {
		if o, err := s.Store.CommuteOf(ctx, uid(r), id); err == nil {
			c = o
			c.ID, c.HasTarget, c.Name = 0, false, ""
			c.Origin, c.Destination = o.Destination, o.Origin
			c.OriginLabel, c.DestinationLabel = o.DestinationLabel, o.OriginLabel
			c.Window, _ = slots.ParseWindow("15:30-19:30")
			from = o.Name
		}
	}
	v := formOf(cfg, c)
	v.ReverseOf = from
	if from != "" {
		v.Name = "Back from " + strings.TrimPrefix(strings.TrimPrefix(from, "To "), "to ")
		if strings.EqualFold(from, "to work") {
			v.Name = "Back home"
		}
	}
	s.renderCommute(w, r, http.StatusOK, v)
}

func (s *Server) commutePost(w http.ResponseWriter, r *http.Request) {
	ctx, cfg := r.Context(), s.Live.Get()
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	f := func(k string) string { return strings.TrimSpace(r.PostFormValue(k)) }
	cur := store.Commute{UserID: uid(r)}
	if id, err := strconv.ParseInt(f("id"), 10, 64); err == nil && id != 0 {
		c, err := s.Store.CommuteOf(ctx, uid(r), id)
		if err != nil {
			http.Redirect(w, r, "commutes", http.StatusSeeOther)
			return
		}
		cur = c
	}
	next := cur
	errs := map[string]string{}
	next.Name = f("name")
	if next.Name == "" {
		errs["name"] = "Give the commute a name, e.g. To work or Football."
	} else if len([]rune(next.Name)) > 60 {
		errs["name"] = "Keep the name under 60 characters."
	}
	var err error
	if next.Weekdays, err = slots.ParseWeekdays(strings.Join(r.PostForm["weekday"], ",")); err != nil || len(r.PostForm["weekday"]) == 0 {
		errs["weekdays"] = "Pick at least one day."
	}
	if next.Window, err = slots.ParseWindow(f("from") + "-" + f("to")); err != nil {
		errs["window"] = err.Error()
	}
	next.HasTarget = false
	if t := f("target"); t != "" {
		if next.Target, err = slots.ParseClock(t); err != nil {
			errs["target"] = err.Error()
		} else {
			next.HasTarget = true
		}
	}
	next.PerDay = nil
	dayErrs := map[string]string{}
	if r.PostFormValue("per_day") != "" && errs["weekdays"] == "" {
		next.PerDay = map[time.Weekday]store.DayTimes{}
		for _, d := range next.Weekdays {
			n := store.WeekdayList([]time.Weekday{d})
			var t store.DayTimes
			var err error
			if t.Window, err = slots.ParseWindow(f("d_"+n+"_from") + "-" + f("d_"+n+"_to")); err != nil {
				dayErrs[n] = err.Error()
				continue
			}
			if s := f("d_" + n + "_target"); s != "" {
				if t.Target, err = slots.ParseClock(s); err != nil {
					dayErrs[n] = err.Error()
					continue
				}
				t.HasTarget = true
			}
			next.PerDay[d] = t
		}
		if len(dayErrs) > 0 {
			errs["perday"] = "Fix the times marked below."
		}
	}
	switch next.Provider = f("provider"); next.Provider {
	case "", "google", "tomtom":
	default:
		errs["provider"] = "Unknown provider."
	}
	next.Enabled = r.PostFormValue("enabled") != ""

	searchers := s.searchers(cfg)
	var notes []string
	for _, a := range []struct {
		name       string
		dst, label *string
		title      string
	}{{"origin", &next.Origin, &next.OriginLabel, "Start"}, {"dest", &next.Destination, &next.DestinationLabel, "Destination"}} {
		q := f(a.name + "_q")
		if q == "" {
			errs[a.name] = "Enter an address or pick a suggestion."
			continue
		}
		coords, label, note, err := resolveAddress(ctx, searchers, q, f(a.name+"_coords"), f(a.name+"_label"), *a.dst, *a.label)
		if err != nil {
			errs[a.name] = err.Error()
			continue
		}
		*a.dst, *a.label = coords, label
		if note != "" {
			notes = append(notes, a.title+": "+note)
		}
	}
	if errs["origin"] == "" && errs["dest"] == "" && next.Origin == next.Destination {
		errs["dest"] = "Start and destination are the same place."
	}

	if len(errs) > 0 {
		v := formOf(cfg, next)
		v.Errors = errs
		for _, a := range []*addrView{&v.Origin, &v.Dest} { // keep what was typed in a failed box
			if e := errs[a.Name]; e != "" {
				a.Query, a.Coords, a.Label, a.Verified, a.Error = f(a.Name+"_q"), "", "", false, e
			}
		}
		v.PerDay = r.PostFormValue("per_day") != ""
		for i := range v.Days {
			d := &v.Days[i]
			if errs["weekdays"] != "" {
				d.Checked = false
			}
			if v.PerDay {
				d.From, d.To, d.Target, d.Err = f("d_"+d.Name+"_from"), f("d_"+d.Name+"_to"), f("d_"+d.Name+"_target"), dayErrs[d.Name]
			}
		}
		v.From, v.To, v.Target = f("from"), f("to"), f("target")
		s.renderCommute(w, r, http.StatusUnprocessableEntity, v)
		return
	}

	id, err := s.Store.SaveCommute(ctx, next)
	if err != nil {
		slog.Error("save commute", "err", err)
		http.Error(w, "saving failed", http.StatusInternalServerError)
		return
	}
	if cur.ID != 0 && (cur.Origin != next.Origin || cur.Destination != next.Destination) {
		notes = append(notes, "The route changed: earlier samples stay in the database and the CSV export, and the report starts fresh for the new route.")
	}
	slog.Info("commute saved via web UI", "id", id, "name", next.Name)
	q := url.Values{"saved": {strconv.FormatInt(id, 10)}}
	if cur.ID == 0 {
		q.Set("new", "1")
	}
	for _, n := range notes {
		q.Add("note", n)
	}
	if u, _ := me(r); r.PostFormValue("guide") == "1" && s.setupStep(r.Context(), u) == stepDone {
		http.Redirect(w, r, "setup#done", http.StatusSeeOther) // back to the guide's last step
		return
	}
	http.Redirect(w, r, "commutes?"+q.Encode(), http.StatusSeeOther)
}

func (s *Server) commuteDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "bad id", http.StatusBadRequest)
		return
	}
	c, err := s.Store.CommuteOf(r.Context(), uid(r), id)
	if err == nil {
		err = s.Store.DeleteCommute(r.Context(), uid(r), id)
	}
	if err != nil && !errors.Is(err, store.ErrNoCommute) {
		slog.Error("delete commute", "err", err)
		http.Error(w, "deleting failed", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "commutes?"+url.Values{"deleted": {c.Name}}.Encode(), http.StatusSeeOther)
}

type commuteRow struct {
	store.Commute
	Times   string // departure window(s)
	Arrive  string // arrive-by time(s)
	Route   string
	Days    string
	Samples int
	Calls   int // requests per provider on its busiest day
	Paused  string
}

type budgetView struct {
	collector.Budget
	Days []budgetDay
}

type budgetDay struct {
	Name  string
	Calls int
	Over  bool
	Pct   int    // of the cap, capped at 100, for the day's bar
	Level string // ok | warn | over
}

type commutesView struct {
	shell
	Rows       []commuteRow
	Budgets    []budgetView
	Step       int
	NoKey      bool
	Saved      *commuteRow
	SavedNew   bool
	HasReverse bool // the saved commute already has a return trip
	Notes      []string
	Deleted    string
	Shared     bool // other accounts' commutes count against the same caps
}

func (s *Server) commutesGet(w http.ResponseWriter, r *http.Request) {
	ctx, cfg := r.Context(), s.Live.Get()
	cs, err := s.Store.CommutesOf(ctx, uid(r))
	if err != nil {
		slog.Error("commutes", "err", err)
		http.Error(w, "loading commutes failed", http.StatusInternalServerError)
		return
	}
	all, err := s.Store.Commutes(ctx) // the request caps are shared by everyone's commutes
	if err != nil {
		slog.Error("commutes", "err", err)
		http.Error(w, "loading commutes failed", http.StatusInternalServerError)
		return
	}
	counts, err := s.Store.SampleCounts(ctx)
	if err != nil {
		slog.Error("sample counts", "err", err)
	}
	q := r.URL.Query()
	v := &commutesView{Step: int(cfg.Step / time.Minute), NoKey: cfg.Validate() != nil, Notes: q["note"], Deleted: q.Get("deleted")}
	v.shell = s.frame(r, "commutes")
	savedID, _ := strconv.ParseInt(q.Get("saved"), 10, 64)
	for _, c := range cs {
		row := commuteRow{Commute: c, Times: windowText(c), Arrive: targetText(c), Route: routeText(c), Days: daysText(c.Weekdays), Samples: counts[c.ID], Paused: pausedReason(cfg, c)}
		for wd := time.Sunday; wd <= time.Saturday; wd++ {
			row.Calls = max(row.Calls, collector.Calls(cfg, c, wd))
		}
		v.Rows = append(v.Rows, row)
	}
	for i := range v.Rows {
		if v.Rows[i].ID == savedID {
			v.Saved, v.SavedNew = &v.Rows[i], q.Get("new") != ""
			for _, o := range v.Rows {
				if o.Origin == v.Saved.Destination && o.Destination == v.Saved.Origin {
					v.HasReverse = true
				}
			}
		}
	}
	v.Shared = len(all) > len(cs)
	for _, b := range collector.Budgets(cfg, all) {
		bv := budgetView{Budget: b}
		for wd := time.Monday; wd <= time.Saturday+1; wd++ {
			d := wd % 7
			bd := budgetDay{Name: dayOrder[(d+6)%7], Calls: b.PerDay[d], Over: b.PerDay[d] > b.Cap, Level: "ok"}
			if b.Cap > 0 {
				bd.Pct = min(100, b.PerDay[d]*100/b.Cap)
			} else if b.PerDay[d] > 0 {
				bd.Pct = 100
			}
			if bd.Over {
				bd.Level = "over"
			} else if bd.Pct >= 80 {
				bd.Level = "warn"
			}
			bv.Days = append(bv.Days, bd)
		}
		v.Budgets = append(v.Budgets, bv)
	}
	render(w, commutesPage, http.StatusOK, v)
}

type testResult struct {
	Provider string  `json:"provider"`
	Minutes  float64 `json:"minutes,omitempty"`
	Km       float64 `json:"km,omitempty"`
	Error    string  `json:"error,omitempty"`
}

// commuteTest asks the form's providers for one live route between the addresses in the form,
// so a commute can be checked before it is saved. Each call counts against that provider's daily cap.
func (s *Server) commuteTest(w http.ResponseWriter, r *http.Request) {
	cfg := s.Live.Get()
	if err := cfg.Validate(); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"error": err.Error()})
		return
	}
	pick := func(name string) string {
		if c := strings.TrimSpace(r.PostFormValue(name + "_coords")); c != "" {
			return c
		}
		return strings.TrimSpace(r.PostFormValue(name + "_q"))
	}
	c := store.Commute{Origin: pick("origin"), Destination: pick("dest"), Provider: r.PostFormValue("provider")}
	if c.Origin == "" || c.Destination == "" {
		writeJSON(w, http.StatusOK, map[string]any{"error": "enter a start and a destination first"})
		return
	}
	ps := collector.For(collector.Providers(cfg), c)
	if len(ps) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"error": "no API key for " + c.Provider})
		return
	}
	day := time.Now().In(cfg.Location).Format("2006-01-02")
	var out []testResult
	for _, p := range ps {
		res := testResult{Provider: p.Name()}
		if err := s.Store.TakeCall(r.Context(), day, p.Name(), collector.Cap(cfg, p.Name())); err != nil {
			if errors.Is(err, store.ErrCapReached) {
				res.Error = "daily cap reached"
			} else {
				res.Error = err.Error()
			}
			out = append(out, res)
			continue
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		rt, err := p.Route(ctx, provider.Request{Origin: c.Origin, Destination: c.Destination})
		cancel()
		if err != nil {
			res.Error = err.Error()
		} else {
			res.Minutes = math.Round(float64(rt.DurationS)/6) / 10
			res.Km = math.Round(float64(rt.DistanceM)/100) / 10
		}
		out = append(out, res)
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": out})
}
