package report

import (
	"context"
	"html/template"
	"sort"
	"strconv"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/store"
)

// overviewCard is one commute on the Today page.
type overviewCard struct {
	ID         int64
	Name       string
	Route      string // only for signed-in users
	Times      string
	Days       string
	Paused     string
	N          int
	Typical    float64 // median observed drive, minutes
	Best       *Recommendation
	Today      *Recommendation // today's pick, when the commute runs today
	Leave      string          // when to leave today (the pick, else the window's start); "" without a trip today
	Spark      template.HTML
	WeekMin    float64 // median minutes per week on the road, at the best times
	WeekSavedM float64 // minutes a week saved against each day's worst slot
}

func (c overviewCard) TypicalFmt() string { return fmtMin(c.Typical) }

// overviewTotals are the numbers above the cards.
type overviewTotals struct {
	Active, Total int
	Drives        int
	Week, Saved   float64 // minutes per week
}

func (t overviewTotals) WeekFmt() string  { return fmtHours(t.Week) }
func (t overviewTotals) SavedFmt() string { return fmtHours(t.Saved) }

// fmtHours is "6 h 20 min" for longer spans, else minutes.
func fmtHours(m float64) string {
	if m < 90 {
		return fmtMin(m)
	}
	h := int(m) / 60
	return strconv.Itoa(h) + " h " + strconv.Itoa(int(m)-h*60) + " min"
}

// overview fills the Today page: one card per commute and totals.
func (s *Server) overview(ctx context.Context, d *pageData, commutes []store.Commute, prov string, signedIn bool) error {
	cfg := s.Live.Get()
	today := time.Now().In(cfg.Location).Weekday()
	for _, cm := range commutes {
		obs, err := s.Store.Points(ctx, cm, prov, "observed")
		if err != nil {
			return err
		}
		c := overviewCard{ID: cm.ID, Name: cm.Name, Times: windowText(cm), Days: daysText(cm.Weekdays),
			Paused: pausedReason(cfg, cm), N: len(obs), Spark: Sparkline(dailyMeans(obs, 30))}
		if signedIn {
			c.Route = routeText(cm)
		}
		var all []int
		for _, p := range obs {
			all = append(all, p.DurationS)
		}
		if len(all) > 0 {
			c.Typical = summarize(all).Median
		}
		var xs []string
		for _, x := range cm.Span().Clocks(cfg.Step) {
			xs = append(xs, x.String())
		}
		days := append([]time.Weekday(nil), cm.Weekdays...)
		sort.Slice(days, func(i, j int) bool { return (days[i]+6)%7 < (days[j]+6)%7 })
		for _, cv := range Curves(obs, days, xs) {
			rec, ok := Recommend(cv, targetOn(cm, cv.Weekday))
			if !ok {
				continue
			}
			r := rec
			if c.Best == nil || r.Median < c.Best.Median {
				c.Best = &r
			}
			if cv.Weekday == today {
				c.Today = &r
			}
			c.WeekMin += r.Median
			c.WeekSavedM += r.Worst - r.Median
		}
		d.Samples += c.N
		d.Totals.Total++
		if c.Paused == "" {
			d.Totals.Active++
			d.Totals.Week += c.WeekMin
			d.Totals.Saved += c.WeekSavedM
		}
		d.All = append(d.All, c)
	}
	d.Totals.Drives = d.Samples
	return nil
}
