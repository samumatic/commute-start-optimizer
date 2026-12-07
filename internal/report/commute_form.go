package report

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/collector"
	"github.com/samumatic/commute-start-optimizer/internal/config"
	"github.com/samumatic/commute-start-optimizer/internal/provider"
	"github.com/samumatic/commute-start-optimizer/internal/slots"
	"github.com/samumatic/commute-start-optimizer/internal/store"
)

// The add/edit form's summary beside the fields: the commute in one sentence, what it costs per
// sampled day against each provider's shared cap, and its way back. The page's script keeps it live
// while the form changes; this is what it shows without script and on first paint.

// backWindow is the departure window a new way back starts with.
const backWindow = "15:30-19:30"

type costProv struct {
	Name, Label string
	Cap         int
	Others      [7]int // everyone's other commutes, by time.Weekday
	Asked       bool   // this commute asks the provider
	Mine        int    // this commute's requests on its busiest day
	OthersPeak  int    // the others' requests on that day
	MinePct     float64
	OthersPct   float64
	Level       string // ok | warn | over
}

// OthersJSON feeds the page's script.
func (p costProv) OthersJSON() string { b, _ := json.Marshal(p.Others); return string(b) }

type wayBack struct {
	ID     int64
	Name   string
	Window string
	Days   string
}

type stripView struct {
	Ticks []float64 // left in % of the axis, one per sampled departure
	Left  float64   // window start, %
	Width float64   // window length, %
	Flag  float64   // arrive-by, %; < 0 for none
	Axis  []stripTick
}

type stripTick struct {
	Pct   float64
	Label string
}

// formSummary is everything the summary column shows.
type formSummary struct {
	Sentence   string // plain text; the script rebuilds it
	Departures int    // on the busiest sampled day
	Calls      int    // requests per asked provider on that day
	Providers  []costProv
	Strip      stripView
	Back       *wayBack // the commute running the other way on the same route
	CanAddBack bool     // a new commute: offer to add the way back with it
	AddBack    bool     // that offer is ticked
	BackFrom   string   // the way back's start, for the offer's text
	BackTo     string
	BackWindow string
	PredictAt  int // minute of the day the forecast is fetched
	EveryMin   int // how often the commute is sampled
}

// everyFactors are the sampling intervals offered, as multiples of the app's step.
var everyFactors = []int{1, 2, 3, 6}

type everyOption struct {
	Min     int
	Checked bool
}

// everyOptions are the "Sample every" choices for a commute, the current one ticked.
func everyOptions(step time.Duration, c store.Commute) []everyOption {
	cur := int(c.Every(step) / time.Minute)
	var out []everyOption
	for _, f := range everyFactors {
		m := f * int(step/time.Minute)
		out = append(out, everyOption{m, m == cur})
	}
	return out
}

// parseEvery reads the form's interval: a multiple of the step it offers, stored as 0 for the step itself.
func parseEvery(step time.Duration, s string) (int, bool) {
	if s == "" {
		return 0, true
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	for _, f := range everyFactors {
		if m := f * int(step/time.Minute); m == n {
			if f == 1 {
				return 0, true
			}
			return n, true
		}
	}
	return 0, false
}

// callsOn is the requests one commute needs per asked provider on weekday wd, sampled or not:
// one live request per departure, plus the forecast for departures after the daily forecast run.
// Unlike collector.Calls it counts a paused or half-filled commute too, so the form can show it.
func callsOn(cfg *config.Config, c store.Commute, wd time.Weekday) (deps, calls int) {
	if !slots.HasDay(c.Weekdays, wd) {
		return 0, 0
	}
	for _, s := range c.Slots(wd, cfg.Step) {
		deps++
		calls++
		if s > cfg.PredictAt {
			calls++
		}
	}
	return deps, calls
}

// placeLabel is a short name for one end of the route: the picked label up to its first comma.
func placeLabel(a addrView) string {
	s := strings.TrimSpace(a.Label)
	if s == "" {
		s = strings.TrimSpace(a.Query)
	}
	if _, _, ok := provider.ParseLatLon(s); ok {
		return ""
	}
	if i := strings.Index(s, ","); i > 0 {
		s = s[:i]
	}
	return s
}

func sentence(v *commuteForm, c store.Commute) string {
	var b strings.Builder
	b.WriteString("Leave")
	if o := placeLabel(v.Origin); o != "" {
		b.WriteString(" " + o)
	}
	if d := placeLabel(v.Dest); d != "" {
		b.WriteString(" for " + d)
	}
	fmt.Fprintf(&b, " between %s and %s", v.From, v.To)
	if len(c.Weekdays) > 0 {
		b.WriteString(" on " + daysText(c.Weekdays))
	}
	if v.Target != "" {
		b.WriteString(", to arrive by " + v.Target)
	}
	if v.PerDay {
		b.WriteString(" (some days differ)")
	}
	return b.String() + "."
}

// newStrip draws a window on an axis from the hour before it to the hour after it (or after arrive-by).
func newStrip(c store.Commute, step time.Duration) stripView {
	w, target, hasTarget := c.Window, c.Target, c.HasTarget
	end := w.To
	if hasTarget && target > end {
		end = target
	}
	a := max(0, int(w.From)/60-1) * 60
	b := min(24*60, (int(end)+59)/60*60+60)
	if b-a < 4*60 { // at least four hours, so a short window still reads as part of a morning
		b = min(24*60, a+4*60)
	}
	pct := func(c int) float64 { return float64(c-a) * 100 / float64(b-a) }
	s := stripView{Left: pct(int(w.From)), Width: pct(int(w.To)) - pct(int(w.From)), Flag: -1}
	shared := store.Commute{Window: c.Window, EveryMin: c.EveryMin, Weekdays: []time.Weekday{time.Monday}}
	for _, t := range shared.Slots(time.Monday, step) {
		s.Ticks = append(s.Ticks, pct(int(t)))
	}
	if hasTarget {
		s.Flag = pct(int(target))
	}
	for h := a; h <= b; h += 60 {
		s.Axis = append(s.Axis, stripTick{pct(h), slots.Clock(h).String()})
	}
	return s
}

// summarizeForm fills the form's summary for commute c (as saved, or as typed when the form failed).
// all is every commute of every user (the caps are shared); mine is the signed-in user's.
func summarizeForm(cfg *config.Config, v *commuteForm, c store.Commute, all, mine []store.Commute) {
	sm := &v.Summary
	sm.PredictAt = int(cfg.PredictAt)
	sm.Sentence = sentence(v, c)
	peak := time.Monday
	for wd := time.Sunday; wd <= time.Saturday; wd++ {
		d, n := callsOn(cfg, c, wd)
		if n > sm.Calls {
			sm.Departures, sm.Calls, peak = d, n, wd
		}
	}
	var others []store.Commute
	for _, o := range all {
		if o.ID != c.ID || c.ID == 0 {
			others = append(others, o)
		}
	}
	for _, b := range collector.Budgets(cfg, others) {
		p := costProv{Name: b.Provider, Label: providerName(b.Provider), Cap: b.Cap, Others: b.PerDay,
			Asked: c.Provider == "" || c.Provider == b.Provider}
		if p.Asked && c.Enabled {
			p.Mine = sm.Calls
		}
		p.OthersPeak = b.PerDay[peak]
		if p.Cap > 0 {
			p.MinePct = min(100, float64(p.Mine)*100/float64(p.Cap))
			p.OthersPct = min(100-p.MinePct, float64(p.OthersPeak)*100/float64(p.Cap))
		}
		p.Level = "ok"
		if t := p.Mine + p.OthersPeak; t > p.Cap {
			p.Level = "over"
		} else if t*100 >= p.Cap*80 {
			p.Level = "warn"
		}
		sm.Providers = append(sm.Providers, p)
	}
	sm.Strip = newStrip(c, cfg.Step)
	sm.EveryMin = int(c.Every(cfg.Step) / time.Minute)

	if c.ID == 0 {
		sm.CanAddBack = v.ReverseOf == ""
		sm.BackFrom, sm.BackTo = placeLabel(v.Dest), placeLabel(v.Origin)
		w, _ := slots.ParseWindow(backWindow)
		sm.BackWindow = w.From.String() + "–" + w.To.String()
		return
	}
	for _, row := range fold(mine) {
		if !row.Has(c.ID) || len(row.Trips) < 2 {
			continue
		}
		for _, t := range row.Trips {
			if t.ID != c.ID {
				sm.Back = &wayBack{ID: t.ID, Name: t.Name, Window: t.Window.From.String() + "–" + t.Window.To.String(), Days: daysText(t.Weekdays)}
			}
		}
	}
}

// formData loads what the summary needs besides the commute itself.
func (s *Server) formData(ctx context.Context, uid int64) (all, mine []store.Commute) {
	all, _ = s.Store.Commutes(ctx) // a failed load only leaves the others out of the meters
	for _, c := range all {
		if c.UserID == uid {
			mine = append(mine, c)
		}
	}
	return all, mine
}

// reverseName is what the way back of a commute is called: "To work" → "Back home",
// "To football" → "Back from football".
func reverseName(from string) string {
	if strings.EqualFold(strings.TrimSpace(from), "to work") {
		return "Back home"
	}
	return "Back from " + strings.TrimPrefix(strings.TrimPrefix(from, "To "), "to ")
}

// wayBackOf is the commute running back from c: start and destination swapped, the default
// evening window, the same days and source, no arrive-by and no own times per day.
func wayBackOf(c store.Commute) store.Commute {
	b := c
	b.ID, b.Name, b.Place, b.HasTarget, b.PerDay = 0, reverseName(c.Name), "", false, nil
	b.Origin, b.Destination = c.Destination, c.Origin
	b.OriginLabel, b.DestinationLabel = c.DestinationLabel, c.OriginLabel
	b.Window, _ = slots.ParseWindow(backWindow)
	return b
}
