package roadworks

import (
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/geo"
)

// Window is one period in which a roadwork is in place.
type Window struct{ From, To time.Time }

// Details is what the Autobahn API says about one roadwork beyond its title: when it is in place,
// how long and narrow it is, its lanes and its exact line. Dates in the text are German local time.
type Details struct {
	Planned  bool      // announced, not yet in place
	Blocked  bool      // road closed
	Windows  []Window  // phases or single days; sorted
	TotalEnd time.Time // end of the whole project, when given (may be later than the current phase)
	LengthM  float64
	WidthM   float64 // narrowest passable width
	SpeedKmh int     // speed limit through it, 0 if not given
	Lanes    []string
	Where    string // "A1: Northtown -> Southtown, zwischen …"
	Notes    []string
	Line     []geo.Point // in driving direction
}

// Start is the beginning of the first window, End the end of the last; both zero when unknown.
func (d Details) Start() time.Time {
	if len(d.Windows) == 0 {
		return time.Time{}
	}
	return d.Windows[0].From
}

func (d Details) End() time.Time {
	if len(d.Windows) == 0 {
		return time.Time{}
	}
	return d.Windows[len(d.Windows)-1].To
}

// ActiveAt reports whether the roadwork is in place at t. Without any window, a roadwork the API
// does not mark as planned counts as active.
func (d Details) ActiveAt(t time.Time) bool {
	if len(d.Windows) == 0 {
		return !d.Planned
	}
	for _, w := range d.Windows {
		if !t.Before(w.From) && t.Before(w.To) {
			return true
		}
	}
	return false
}

var germany = mustLoad("Europe/Berlin")

func mustLoad(name string) *time.Location {
	l, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return l
}

var (
	reBegin   = regexp.MustCompile(`^Beginn:\s*(\d\d\.\d\d\.\d\d)\s+um\s+(\d\d:\d\d)`)
	reEnd     = regexp.MustCompile(`^Ende:\s*(\d\d\.\d\d\.\d\d)\s+um\s+(\d\d:\d\d)`)
	reTotal   = regexp.MustCompile(`Ende der Gesamtmaßnahme:\s*(\d\d\.\d\d\.\d\d)`)
	reDay     = regexp.MustCompile(`^(\d\d\.\d\d\.\d\d)\s+von\s+(\d\d:\d\d)\s+bis\s+(\d\d:\d\d)`)
	reSpan    = regexp.MustCompile(`^(\d\d\.\d\d\.\d\d)\s+(\d\d:\d\d)\s+bis zum\s+(\d\d\.\d\d\.\d\d)\s+(\d\d:\d\d)`)
	reEvery   = regexp.MustCompile(`^Jeden\s+(.+?)\s+zwischen dem\s+(\d\d\.\d\d\.\d\d)\s+und dem\s+(\d\d\.\d\d\.\d\d)\s+von\s+(\d\d:\d\d)\s+bis\s+(\d\d:\d\d)`)
	reLength  = regexp.MustCompile(`Länge:\s*([\d.]+)\s*km`)
	reWidth   = regexp.MustCompile(`Durchfahrtsbreite:\s*([\d.]+)\s*m`)
	reSpeed   = regexp.MustCompile(`Max\.\s*(\d+)\s*km/h`)
	reWhere   = regexp.MustCompile(`^(Von |Abfahrt|Auffahrt|A\d+)`)
	reDateOnl = regexp.MustCompile(`^\d\d\.\d\d\.\d\d`)
)

var weekdays = map[string]time.Weekday{"Sonntag": time.Sunday, "Montag": time.Monday, "Dienstag": time.Tuesday,
	"Mittwoch": time.Wednesday, "Donnerstag": time.Thursday, "Freitag": time.Friday, "Samstag": time.Saturday}

// every expands "Jeden Montag und Dienstag zwischen dem A und dem B von 19:00 bis 05:00 Uhr" into one window per day.
func every(days, first, last, from, to string) []Window {
	on := map[time.Weekday]bool{}
	for _, w := range strings.FieldsFunc(days, func(r rune) bool { return r == ',' || r == ' ' }) {
		if wd, ok := weekdays[w]; ok {
			on[wd] = true
		}
	}
	start, end := at(first, from), at(last, "23:59")
	var out []Window
	for day := start; !day.IsZero() && !day.After(end) && len(out) < 400; day = day.AddDate(0, 0, 1) {
		if !on[day.Weekday()] {
			continue
		}
		date := day.Format("02.01.06")
		f, t := at(date, from), at(date, to)
		if !t.After(f) {
			t = t.AddDate(0, 0, 1)
		}
		out = append(out, Window{f, t})
	}
	return out
}

func at(date, clock string) time.Time {
	t, err := time.ParseInLocation("02.01.06 15:04", date+" "+clock, germany)
	if err != nil {
		return time.Time{}
	}
	return t
}

// ParseDetails reads a stored raw API item. Unknown or malformed parts are left empty.
func ParseDetails(raw []byte) Details {
	var x struct {
		Future      bool     `json:"future"`
		IsBlocked   string   `json:"isBlocked"`
		StartTS     string   `json:"startTimestamp"`
		Description []string `json:"description"`
		Impact      struct {
			Symbols []string `json:"symbols"`
		} `json:"impact"`
		Geometry struct {
			Type        string          `json:"type"`
			Coordinates json.RawMessage `json:"coordinates"`
		} `json:"geometry"`
	}
	var d Details
	if json.Unmarshal(raw, &x) != nil {
		return d
	}
	d.Planned, d.Blocked, d.Lanes = x.Future, x.IsBlocked == "true", x.Impact.Symbols
	if x.Geometry.Type == "LineString" {
		var cs [][]float64
		if json.Unmarshal(x.Geometry.Coordinates, &cs) == nil {
			for _, c := range cs {
				if len(c) >= 2 {
					d.Line = append(d.Line, geo.Point{Lat: c[1], Lon: c[0]})
				}
			}
		}
	}

	var begin time.Time
	excluded := false // lines after "gilt nicht an folgenden Tagen" list days off, not windows
	for _, l := range x.Description {
		l = strings.TrimSpace(l)
		switch {
		case l == "":
			excluded = false
			continue
		case strings.Contains(l, "gilt nicht"):
			excluded = true
			continue
		case excluded && reDateOnl.MatchString(l):
			continue
		}
		if m := reBegin.FindStringSubmatch(l); m != nil {
			begin = at(m[1], m[2])
		} else if m := reEnd.FindStringSubmatch(l); m != nil {
			if end := at(m[1], m[2]); !begin.IsZero() && end.After(begin) {
				d.Windows = append(d.Windows, Window{begin, end})
			}
		} else if m := reTotal.FindStringSubmatch(l); m != nil {
			d.TotalEnd = at(m[1], "23:59")
		} else if m := reDay.FindStringSubmatch(l); m != nil {
			from, to := at(m[1], m[2]), at(m[1], m[3])
			if !to.After(from) {
				to = to.AddDate(0, 0, 1)
			}
			if !from.IsZero() {
				d.Windows = append(d.Windows, Window{from, to})
			}
		} else if m := reEvery.FindStringSubmatch(l); m != nil {
			d.Windows = append(d.Windows, every(m[1], m[2], m[3], m[4], m[5])...)
		} else if m := reSpan.FindStringSubmatch(l); m != nil {
			if from, to := at(m[1], m[2]), at(m[3], m[4]); !from.IsZero() && to.After(from) {
				d.Windows = append(d.Windows, Window{from, to})
			}
		} else if strings.HasPrefix(l, "Länge:") || strings.Contains(l, "Durchfahrtsbreite") {
			if m := reLength.FindStringSubmatch(l); m != nil {
				if v, err := strconv.ParseFloat(m[1], 64); err == nil {
					d.LengthM = v * 1000
				}
			}
			if m := reWidth.FindStringSubmatch(l); m != nil {
				d.WidthM, _ = strconv.ParseFloat(strings.TrimSuffix(m[1], "."), 64)
			}
			if m := reSpeed.FindStringSubmatch(l); m != nil {
				d.SpeedKmh, _ = strconv.Atoi(m[1])
			}
		} else if d.Where == "" && reWhere.MatchString(l) && (strings.Contains(l, "->") || strings.HasPrefix(l, "Abfahrt") || strings.HasPrefix(l, "Auffahrt")) {
			d.Where = l
		} else if !strings.HasSuffix(l, ":") {
			d.Notes = append(d.Notes, l)
		}
	}
	if len(d.Windows) == 0 && x.StartTS != "" {
		if t, err := time.Parse(time.RFC3339, x.StartTS); err == nil && !d.TotalEnd.IsZero() && d.TotalEnd.After(t) {
			d.Windows = append(d.Windows, Window{t, d.TotalEnd})
		}
	}
	sort.Slice(d.Windows, func(i, j int) bool { return d.Windows[i].From.Before(d.Windows[j].From) })
	return d
}
