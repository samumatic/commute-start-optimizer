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
	Raw     map[string][]int // observed durations (seconds) per slot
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
		c := Curve{Weekday: d, Slots: slotList, Stats: map[string]Stat{}, Raw: map[string][]int{}}
		for _, s := range slotList {
			if v := by[d][s]; len(v) > 0 {
				c.Stats[s] = summarize(v)
				c.Raw[s] = v
			}
		}
		out = append(out, c)
	}
	return out
}

// Recommendation is the pick of one weekday's curve. Without an arrival target it is the fastest
// slot. With one it is the latest departure that still arrives in time on 9 of 10 trips, so the
// pick buys sleep rather than starting at the window's first minute; Sure is the latest departure
// that arrives in time on 99 of 100, and Trade the best later departure for whom a few minutes
// late is fine.
type Recommendation struct {
	Weekday      time.Weekday
	Slot         string
	Median, P90  float64
	Worst        float64 // worst median in the window, for contrast
	WorstSlot    string
	N            int
	ArrivalLimit string // the arrival target the pick meets, if one is set

	Chance float64     // share of trips from Slot that arrive in time (0..1), with a target
	Sure   *OnTime     // latest departure with at least 99 % on time
	Trade  *Trade      // a later departure, for more sleep against arriving a little late
	Slots  []OnTime    // every slot with data, with a target
	Target slots.Clock // the arrival target, with one
}

// OnTime is how reliably one departure slot arrives by the target.
type OnTime struct {
	Slot     string
	Chance   float64 // 0..1
	N        int     // trips it is based on
	Arrive   string  // median arrival time
	LateMin  float64 // median arrival minus target, in minutes; negative = early
	WhenLate float64 // median minutes late, over the trips that are late
	expLate  float64 // mean minutes late, counting on-time trips as 0
}

// Trade is a later departure than the pick: more sleep, at the price of often arriving late.
type Trade struct {
	OnTime
	GainMin float64 // minutes later than the pick
}

const (
	sureChance = 0.9  // the pick
	safeChance = 0.99 // Sure
	// A trade must give at least this much more time at home.
	minGain = 10.0
)

// onTime estimates, per slot, the chance of arriving by target. Trips of the neighbouring slots
// count as if they had left at this one, which smooths the estimate while data is thin.
func onTime(c Curve, target slots.Clock) []OnTime {
	var out []OnTime
	for i, s := range c.Slots {
		if _, ok := c.Stats[s]; !ok {
			continue
		}
		dep, err := slots.ParseClock(s)
		if err != nil {
			continue
		}
		var mins []float64
		for k := max(0, i-1); k <= min(len(c.Slots)-1, i+1); k++ {
			for _, d := range c.Raw[c.Slots[k]] {
				mins = append(mins, float64(d)/60)
			}
		}
		sort.Float64s(mins)
		in := 0
		var late []float64
		sum := 0.0
		for _, m := range mins {
			if l := float64(dep) + m - float64(target); l <= 0 {
				in++
			} else {
				late = append(late, l)
				sum += l
			}
		}
		med := quantile(mins, 0.5)
		o := OnTime{Slot: s, Chance: float64(in) / float64(len(mins)), N: len(mins), expLate: sum / float64(len(mins)),
			Arrive: slots.Clock(int(float64(dep)+med+0.5) % (24 * 60)).String(), LateMin: float64(dep) + med - float64(target)}
		if len(late) > 0 {
			o.WhenLate = quantile(late, 0.5)
		}
		out = append(out, o)
	}
	return out
}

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
		if target == nil && (!found || st.Median < r.Median) {
			r.Slot, r.Median, r.P90 = s, st.Median, st.P90
			found = true
		}
	}
	if target == nil {
		return r, found
	}

	r.Target, r.ArrivalLimit = *target, target.String()
	r.Slots = onTime(c, *target)
	if len(r.Slots) == 0 {
		return r, false
	}
	pick := -1
	for i, o := range r.Slots {
		if o.Chance >= sureChance {
			pick = i // latest one wins: slots are in time order
		}
		if o.Chance >= safeChance {
			o := o
			r.Sure = &o
		}
	}
	if pick < 0 { // nothing is reliable: the best chance, earliest on a tie
		pick = 0
		for i, o := range r.Slots {
			if o.Chance > r.Slots[pick].Chance {
				pick = i
			}
		}
	}
	p := r.Slots[pick]
	st := c.Stats[p.Slot]
	r.Slot, r.Median, r.P90, r.Chance = p.Slot, st.Median, st.P90, p.Chance
	if r.Sure != nil && r.Sure.Slot == r.Slot {
		r.Sure = nil // the pick is already that safe
	}

	// The trade: the later departure that gives the most extra time at home against the minutes
	// late it costs on average (a late minute weighs two at home).
	pd, _ := slots.ParseClock(p.Slot)
	best := 0.0
	for _, o := range r.Slots[pick+1:] {
		d, _ := slots.ParseClock(o.Slot)
		gain := float64(d - pd)
		if gain < minGain || o.Chance >= 1 {
			continue
		}
		if score := gain - 2*o.expLate; score > best {
			best = score
			r.Trade = &Trade{OnTime: o, GainMin: gain}
		}
	}
	return r, true
}

func (o OnTime) Pct() int        { return int(o.Chance*100 + 0.5) }
func (o OnTime) LateFmt() string { return fmtMin(o.WhenLate) }
func (t Trade) GainFmt() string  { return fmtMin(t.GainMin) }
func (r Recommendation) Pct() int {
	return int(r.Chance*100 + 0.5)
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
