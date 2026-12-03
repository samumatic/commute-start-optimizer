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
	N      int     `json:"n"`
	Median float64 `json:"median_min"`
	P10    float64 `json:"p10_min"`
	P90    float64 `json:"p90_min"`
	Mean   float64 `json:"mean_min"`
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

// Curve is duration per departure slot for one weekday of one commute.
type Curve struct {
	Weekday time.Weekday
	Slots   []string
	Stats   map[string]Stat
}

// Curves groups the points of one commute by weekday then slot.
func Curves(points []store.Point, days []time.Weekday, slotList []string) []Curve {
	by := map[time.Weekday]map[string][]int{}
	for _, p := range points {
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
	Slot         string
	Median, P90  float64
	Worst        float64 // worst median in the window, for contrast
	WorstSlot    string
	N            int
	ArrivalLimit string // non-empty if a target arrival constrained the choice
}

// Recommend picks the slot with the lowest median. With a target arrival, only slots
// whose departure + P90 arrives by the target are eligible (safe choice).
func Recommend(c Curve, target *slots.Clock) (Recommendation, bool) {
	r := Recommendation{Weekday: c.Weekday}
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
		if target != nil {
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

// MonthStat is the mean observed duration of one calendar month.
type MonthStat struct {
	Month string `json:"month"` // YYYY-MM
	Stat
}

func Months(points []store.Point) []MonthStat {
	by := map[string][]int{}
	for _, p := range points {
		if len(p.LocalDate) >= 7 {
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
func Seasons(points []store.Point) map[string]Stat {
	by := map[string][]int{}
	for _, p := range points {
		s := Season(p.LocalDate)
		by[s] = append(by[s], p.DurationS)
	}
	out := map[string]Stat{}
	for k, v := range by {
		out[k] = summarize(v)
	}
	return out
}
