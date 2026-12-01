// Package report aggregates samples and renders the HTML report.
package report

import (
	"sort"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/slots"
	"github.com/samumatic/commute-start-optimizer/internal/store"
)

// Stat summarises durations (minutes) of one bucket.
type Stat struct {
	N                int
	Median, P10, P90 float64
	Mean             float64
}

func summarize(secs []int) Stat {
	if len(secs) == 0 {
		return Stat{}
	}
	m := make([]float64, len(secs))
	sum := 0.0
	for i, s := range secs {
		m[i] = float64(s) / 60
		sum += m[i]
	}
	sort.Float64s(m)
	return Stat{N: len(m), Median: quantile(m, 0.5), P10: quantile(m, 0.1), P90: quantile(m, 0.9), Mean: sum / float64(len(m))}
}

// quantile with linear interpolation on sorted data.
func quantile(sorted []float64, q float64) float64 {
	if len(sorted) == 1 {
		return sorted[0]
	}
	pos := q * float64(len(sorted)-1)
	lo := int(pos)
	if lo >= len(sorted)-1 {
		return sorted[len(sorted)-1]
	}
	f := pos - float64(lo)
	return sorted[lo]*(1-f) + sorted[lo+1]*f
}

// Curve is duration per departure slot for one weekday (or all days) in one direction.
type Curve struct {
	Weekday time.Weekday
	Slots   []string
	Stats   map[string]Stat
}

// Curves groups points of one direction by weekday then slot.
func Curves(points []store.Point, dir slots.Direction, days []time.Weekday, slotList []string) []Curve {
	by := map[time.Weekday]map[string][]int{}
	for _, p := range points {
		if p.Direction != string(dir) {
			continue
		}
		if by[p.Weekday] == nil {
			by[p.Weekday] = map[string][]int{}
		}
		by[p.Weekday][p.Slot] = append(by[p.Weekday][p.Slot], p.DurationS)
	}
	var out []Curve
	for _, d := range days {
		c := Curve{Weekday: d, Slots: slotList, Stats: map[string]Stat{}}
		for _, s := range slotList {
			if v := by[d][s]; len(v) > 0 {
				c.Stats[s] = summarize(v)
			}
		}
		out = append(out, c)
	}
	return out
}

// Recommendation is the best slot of a curve.
type Recommendation struct {
	Weekday      time.Weekday
	Direction    slots.Direction
	Slot         string
	Median, P90  float64
	Worst        float64 // worst median in the window, for contrast
	WorstSlot    string
	N            int
	ArrivalLimit string // non-empty if a target arrival constrained the choice
}

// Recommend picks the slot with the lowest median. For to_work with a target arrival,
// only slots whose departure + P90 arrives by the target are eligible (safe choice).
func Recommend(c Curve, dir slots.Direction, target *slots.Clock) (Recommendation, bool) {
	r := Recommendation{Weekday: c.Weekday, Direction: dir}
	found := false
	for _, s := range c.Slots {
		st, ok := c.Stats[s]
		if !ok {
			continue
		}
		r.N += st.N
		if st.Median > r.Worst {
			r.Worst, r.WorstSlot = st.Median, s
		}
		if dir == slots.ToWork && target != nil {
			dep, _ := slots.ParseClock(s)
			if float64(dep)+st.P90 > float64(*target) {
				continue
			}
			r.ArrivalLimit = target.String()
		}
		if !found || st.Median < r.Median {
			r.Slot, r.Median, r.P90 = s, st.Median, st.P90
			found = true
		}
	}
	return r, found
}

// MonthStat is the mean observed duration of one calendar month in one direction.
type MonthStat struct {
	Month string // YYYY-MM
	Stat
}

func Months(points []store.Point, dir slots.Direction) []MonthStat {
	by := map[string][]int{}
	for _, p := range points {
		if p.Direction == string(dir) && len(p.LocalDate) >= 7 {
			by[p.LocalDate[:7]] = append(by[p.LocalDate[:7]], p.DurationS)
		}
	}
	keys := make([]string, 0, len(by))
	for k := range by {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]MonthStat, len(keys))
	for i, k := range keys {
		out[i] = MonthStat{k, summarize(by[k])}
	}
	return out
}

// Season of a YYYY-MM month (meteorological seasons, northern hemisphere).
func Season(month string) string {
	if len(month) < 7 {
		return ""
	}
	switch month[5:7] {
	case "12", "01", "02":
		return "Winter"
	case "03", "04", "05":
		return "Spring"
	case "06", "07", "08":
		return "Summer"
	default:
		return "Autumn"
	}
}

// Seasons averages all observed samples per season, across years.
func Seasons(points []store.Point, dir slots.Direction) map[string]Stat {
	by := map[string][]int{}
	for _, p := range points {
		if p.Direction == string(dir) {
			s := Season(p.LocalDate)
			by[s] = append(by[s], p.DurationS)
		}
	}
	out := map[string]Stat{}
	for k, v := range by {
		out[k] = summarize(v)
	}
	return out
}
