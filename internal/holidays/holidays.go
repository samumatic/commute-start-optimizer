// Package holidays knows the German public holidays of each state (Bundesland), and which state a
// commute's ends lie in, so trips on a public holiday are neither sampled nor counted as a normal
// weekday.
package holidays

import (
	_ "embed"
	"strings"
	"sync"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/geo"
	"github.com/samumatic/commute-start-optimizer/internal/provider"
)

// states.txt holds one line per state: its ISO 3166-2 code without "DE-", then its outlines as encoded
// polylines. Simplified (about 400 m) from Natural Earth's 1:10m admin-1 boundaries, which are in
// the public domain. Islands are separate outlines; holes are left out because the states that fill
// them (Berlin, Bremen) are tested first.
//
//go:embed states.txt
var statesTxt string

type outline struct {
	code  string
	rings [][]geo.Point
}

var outlines = sync.OnceValue(func() []outline {
	var out []outline
	for _, l := range strings.Split(strings.TrimSpace(statesTxt), "\n") {
		f := strings.Fields(l)
		o := outline{code: f[0]}
		for _, r := range f[1:] {
			o.rings = append(o.rings, geo.Decode(r))
		}
		out = append(out, o)
	}
	// city states sit inside the outlines of Brandenburg and Lower Saxony: test them first
	first := map[string]bool{"BE": true, "HB": true, "HH": true}
	var sorted []outline
	for _, o := range out {
		if first[o.code] {
			sorted = append(sorted, o)
		}
	}
	for _, o := range out {
		if !first[o.code] {
			sorted = append(sorted, o)
		}
	}
	return sorted
})

// State is the code of the German state p lies in ("NW", "BY", ...), "" outside Germany.
func State(p geo.Point) string {
	for _, o := range outlines() {
		for _, r := range o.rings {
			if inside(p, r) {
				return o.code
			}
		}
	}
	return ""
}

// inside is the even-odd ray test of p against the closed ring r.
func inside(p geo.Point, r []geo.Point) bool {
	in := false
	for i, j := 0, len(r)-1; i < len(r); j, i = i, i+1 {
		a, b := r[i], r[j]
		if (a.Lat > p.Lat) != (b.Lat > p.Lat) && p.Lon < (b.Lon-a.Lon)*(p.Lat-a.Lat)/(b.Lat-a.Lat)+a.Lon {
			in = !in
		}
	}
	return in
}

// easter is Easter Sunday of year y (Gregorian, anonymous algorithm).
func easter(y int) time.Time {
	a, b, c := y%19, y/100, y%100
	d, e := b/4, b%4
	f := (b + 8) / 25
	g := (b - f + 1) / 3
	h := (19*a + b - d - g + 15) % 30
	i, k := c/4, c%4
	l := (32 + 2*e + 2*i - h - k) % 7
	m := (a + 11*h + 22*l) / 451
	month := (h + l - 7*m + 114) / 31
	day := (h+l-7*m+114)%31 + 1
	return time.Date(y, time.Month(month), day, 0, 0, 0, 0, time.UTC)
}

// in lists the states a holiday applies to; nil means all of Germany.
type rule struct {
	name  string
	date  func(y int) time.Time
	in    []string
	since int // first year it applies, 0 = always
}

func fixed(m time.Month, d int) func(int) time.Time {
	return func(y int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }
}

func fromEaster(days int) func(int) time.Time {
	return func(y int) time.Time { return easter(y).AddDate(0, 0, days) }
}

// repentance is Buß- und Bettag: the Wednesday before 23 November.
func repentance(y int) time.Time {
	d := time.Date(y, time.November, 22, 0, 0, 0, 0, time.UTC)
	for d.Weekday() != time.Wednesday {
		d = d.AddDate(0, 0, -1)
	}
	return d
}

// Only holidays that apply to a whole state are listed: Assumption Day in parts of Bavaria and
// Corpus Christi in parts of Saxony and Thuringia are not.
var rules = []rule{
	{"New Year's Day", fixed(time.January, 1), nil, 0},
	{"Epiphany", fixed(time.January, 6), []string{"BW", "BY", "ST"}, 0},
	{"International Women's Day", fixed(time.March, 8), []string{"BE"}, 2019},
	{"International Women's Day", fixed(time.March, 8), []string{"MV"}, 2023},
	{"Good Friday", fromEaster(-2), nil, 0},
	{"Easter Sunday", fromEaster(0), []string{"BB"}, 0},
	{"Easter Monday", fromEaster(1), nil, 0},
	{"Labour Day", fixed(time.May, 1), nil, 0},
	{"Ascension Day", fromEaster(39), nil, 0},
	{"Whit Sunday", fromEaster(49), []string{"BB"}, 0},
	{"Whit Monday", fromEaster(50), nil, 0},
	{"Corpus Christi", fromEaster(60), []string{"BW", "BY", "HE", "NW", "RP", "SL"}, 0},
	{"Assumption Day", fixed(time.August, 15), []string{"SL"}, 0},
	{"World Children's Day", fixed(time.September, 20), []string{"TH"}, 2019},
	{"German Unity Day", fixed(time.October, 3), nil, 0},
	{"Reformation Day", fixed(time.October, 31), []string{"BB", "MV", "SN", "ST", "TH"}, 0},
	{"Reformation Day", fixed(time.October, 31), []string{"HB", "HH", "NI", "SH"}, 2018},
	{"All Saints' Day", fixed(time.November, 1), []string{"BW", "BY", "NW", "RP", "SL"}, 0},
	{"Day of Repentance and Prayer", repentance, []string{"SN"}, 0},
	{"Christmas Day", fixed(time.December, 25), nil, 0},
	{"Second Day of Christmas", fixed(time.December, 26), nil, 0},
}

// Name is the public holiday on date (YYYY-MM-DD) in state, "" when there is none.
func Name(date, state string) string {
	if state == "" {
		return ""
	}
	d, err := time.Parse("2006-01-02", date)
	if err != nil {
		return ""
	}
	for _, r := range rules {
		if r.since > d.Year() || !r.date(d.Year()).Equal(d) {
			continue
		}
		if r.in == nil {
			return r.name
		}
		for _, s := range r.in {
			if s == state {
				return r.name
			}
		}
	}
	return ""
}

// Calendar answers "is this day a public holiday" for one route.
type Calendar struct{ States []string }

var routeStates sync.Map // "lat,lon" -> state code

func stateOf(place string) string {
	if v, ok := routeStates.Load(place); ok {
		return v.(string)
	}
	s := ""
	if lat, lon, ok := provider.ParseLatLon(place); ok {
		s = State(geo.Point{Lat: lat, Lon: lon})
	}
	routeStates.Store(place, s)
	return s
}

// Route is the calendar of a drive between two places given as "lat,lon". A day off at either end
// counts: on a holiday where you work you don't drive, and on one where you live the roads you start
// on are quiet. A place outside Germany, or given as text, has no holidays.
func Route(origin, destination string) Calendar {
	var c Calendar
	for _, p := range []string{origin, destination} {
		if s := stateOf(p); s != "" && (len(c.States) == 0 || c.States[0] != s) {
			c.States = append(c.States, s)
		}
	}
	return c
}

// Holiday is the name of the public holiday on day (its calendar date, in its own time zone), "" on
// a normal day.
func (c Calendar) Holiday(day time.Time) string {
	return c.HolidayOn(day.Format("2006-01-02"))
}

// HolidayOn is Holiday for a date given as YYYY-MM-DD.
func (c Calendar) HolidayOn(date string) string {
	for _, s := range c.States {
		if n := Name(date, s); n != "" {
			return n
		}
	}
	return ""
}
