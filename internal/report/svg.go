package report

import (
	"encoding/json"
	"fmt"
	"github.com/samumatic/commute-start-optimizer/internal/slots"
	"html"
	"html/template"
	"math"
	"strings"
	"sync/atomic"
)

// Charts are drawn here as SVG in the SakaniUI chart style (dashed grid, no axis lines, Sakani chart
// tokens), so the pages need no JavaScript. Series colours are classes c1..c7 (static/app.css), which
// map to Sakani's --color-chart-* tokens and follow light/dark.
// Fixed order, never cycled: weekday Mon..Sun -> c1..c7.
var seriesClasses = []string{"c1", "c2", "c3", "c4", "c5", "c6", "c7"}

type Series struct {
	Name   string
	Class  string             // colour class, c1..c7
	Values map[string]float64 // x label -> minutes; missing = gap
	Area   bool               // fill under the line (single-series charts)
}

// Size is a chart's viewBox in px. Pick it close to the width the chart is shown at, so the
// 11px tick labels stay about 11px on screen.
type Size struct{ W, H int }

var (
	SizeWide = Size{1120, 260} // full-width card
	SizeMain = Size{680, 300}  // the wide column of a two-column row
	SizeHalf = Size{540, 240}  // half-width card
)

const (
	padL, padR = 52, 12
	padT, padB = 12, 32
)

func niceRange(lo, hi float64) (float64, float64, float64) {
	if math.IsInf(lo, 1) {
		return 0, 60, 10
	}
	span := hi - lo
	if span < 10 {
		lo, hi = lo-5, hi+5
		span = hi - lo
	}
	step := 5.0
	for _, s := range []float64{5, 10, 15, 20, 30, 60} {
		step = s
		if span/s <= 6 {
			break
		}
	}
	lo = math.Floor(lo/step) * step
	hi = math.Ceil(hi/step) * step
	if lo < 0 {
		lo = 0
	}
	return lo, hi, step
}

func fmtMin(m float64) string {
	h := int(m) / 60
	mm := int(math.Round(m)) - h*60
	if mm == 60 {
		h, mm = h+1, 0
	}
	if h == 0 {
		return fmt.Sprintf("%d min", mm)
	}
	return fmt.Sprintf("%d:%02d h", h, mm)
}

// LineChart draws duration (y, minutes) over departure slots (x).
// maxGap is how many positions apart two values may be and still be joined by a line.
const maxGap = 3

// neighbour reports whether the value at i has another value within maxGap positions, so a line reaches it.
func neighbour(s Series, xs []string, i int) bool {
	for d := 1; d <= maxGap; d++ {
		if (i-d >= 0 && has(s, xs[i-d])) || (i+d < len(xs) && has(s, xs[i+d])) {
			return true
		}
	}
	return false
}

// tickLabels picks which x labels to print: for clock times, round times at an even interval
// (every 15, 30 or 60 min …) with at most 12 labels; otherwise every n-th label.
func tickLabels(xs []string) []bool {
	show := make([]bool, len(xs))
	mins := make([]int, len(xs))
	clock := len(xs) > 1
	for i, l := range xs {
		c, err := slots.ParseClock(l)
		if err != nil {
			clock = false
			break
		}
		mins[i] = int(c)
	}
	if clock {
		span := mins[len(mins)-1] - mins[0]
		for _, iv := range []int{5, 10, 15, 20, 30, 60, 120, 180} {
			if span/iv+1 <= 12 || iv == 180 {
				for i, m := range mins {
					show[i] = m%iv == 0
				}
				return show
			}
		}
	}
	every := int(math.Ceil(float64(len(xs)) / 12))
	for i := range xs {
		show[i] = i%every == 0
	}
	return show
}

func LineChart(sz Size, label string, xs []string, series []Series) template.HTML {
	chartW, chartH := sz.W, sz.H
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, s := range series {
		for _, v := range s.Values {
			lo, hi = math.Min(lo, v), math.Max(hi, v)
		}
	}
	if len(xs) == 0 || math.IsInf(lo, 1) {
		return emptyState("No data yet", "Nothing sampled in this window so far.")
	}
	ymin, ymax, ystep := niceRange(lo, hi)
	pw, ph := float64(chartW-padL-padR), float64(chartH-padT-padB)
	x := func(i int) float64 {
		if len(xs) == 1 {
			return padL + pw/2
		}
		return padL + pw*float64(i)/float64(len(xs)-1)
	}
	y := func(v float64) float64 { return padT + ph*(1-(v-ymin)/(ymax-ymin)) }

	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="chart" viewBox="0 0 %d %d" role="img" aria-label="%s">`, chartW, chartH, html.EscapeString(label))
	for v := ymin; v <= ymax+1e-9; v += ystep {
		fmt.Fprintf(&b, `<line class="grid" x1="%d" x2="%d" y1="%.1f" y2="%.1f"/>`, padL, chartW-padR, y(v), y(v))
		fmt.Fprintf(&b, `<text class="tick" x="%d" y="%.1f" text-anchor="end" dy="0.32em">%s</text>`, padL-6, y(v), fmtMin(v))
	}
	show := tickLabels(xs)
	for i, lbl := range xs {
		if show[i] {
			fmt.Fprintf(&b, `<text class="tick" x="%.1f" y="%d" text-anchor="middle">%s</text>`, x(i), chartH-padB+18, html.EscapeString(lbl))
		}
	}
	for _, s := range series {
		var path strings.Builder
		last := -maxGap - 1 // index of the previous value drawn
		for i, lbl := range xs {
			v, ok := s.Values[lbl]
			if !ok {
				continue
			}
			// Bridge short gaps: after the sampling step shrinks (10 → 5 min), the new in-between
			// times have no history yet and would cut every line into dots.
			cmd := "L"
			if i-last > maxGap {
				cmd = "M"
			}
			fmt.Fprintf(&path, "%s%.1f %.1f ", cmd, x(i), y(v))
			last = i
		}
		d := strings.TrimSpace(path.String())
		if s.Area {
			first, last := -1, -1
			for i, lbl := range xs {
				if _, ok := s.Values[lbl]; ok {
					if first < 0 {
						first = i
					}
					last = i
				}
			}
			id := fmt.Sprintf("fill%d", chartSeq.Add(1))
			fmt.Fprintf(&b, `<defs><linearGradient id="%s" x1="0" x2="0" y1="0" y2="1"><stop offset="0" style="stop-color:var(--c);stop-opacity:.28"/><stop offset="1" style="stop-color:var(--c);stop-opacity:0"/></linearGradient></defs>`, id)
			if !strings.Contains(d[1:], "M") { // one unbroken run: close it down to the baseline
				fmt.Fprintf(&b, `<path class="area %s" d="%s L%.1f %.1f L%.1f %.1f Z" fill="url(#%s)"/>`, s.Class, d, x(last), y(ymin), x(first), y(ymin), id)
			}
		}
		fmt.Fprintf(&b, `<path class="line %s" d="%s" style="stroke:var(--c)"/>`, s.Class, d)
		// a value with no neighbour has no line segment: draw it as a small dot so it stays visible
		for i, lbl := range xs {
			v, ok := s.Values[lbl]
			if !ok || neighbour(s, xs, i) {
				continue
			}
			fmt.Fprintf(&b, `<circle class="lone %s" cx="%.1f" cy="%.1f" r="2.5" style="fill:var(--c)"/>`, s.Class, x(i), y(v))
		}
	}
	// One hover column per departure time, as wide as the gap between times, so the pointer snaps to
	// the nearest time anywhere in the plot. It lists every series' value there; the script in
	// layout.tmpl turns that into one tooltip and keyboard steps. <title> is the no-script fallback.
	colW := pw
	if len(xs) > 1 {
		colW = pw / float64(len(xs)-1)
	}
	for i, lbl := range xs {
		var rows [][3]string
		var dots, lines strings.Builder
		for _, s := range series {
			if v, ok := s.Values[lbl]; ok {
				rows = append(rows, [3]string{s.Class, s.Name, fmtMin(v)})
				fmt.Fprintf(&dots, `<circle class="dot %s" cx="%.1f" cy="%.1f" r="4" style="fill:var(--c)"/>`, s.Class, x(i), y(v))
				fmt.Fprintf(&lines, "\n%s: %s", s.Name, fmtMin(v))
			}
		}
		if len(rows) == 0 {
			continue
		}
		head := "Leave " + lbl
		fmt.Fprintf(&b, `<g class="col" data-x="%s" data-rows="%s"><rect class="hit" x="%.1f" y="%d" width="%.1f" height="%.1f"/><line class="guide" x1="%.1f" x2="%.1f" y1="%d" y2="%.1f"/>%s<title>%s</title></g>`,
			html.EscapeString(head), html.EscapeString(tipRows(rows)), x(i)-colW/2, padT, colW, ph, x(i), x(i), padT, padT+ph,
			dots.String(), html.EscapeString(head+lines.String()))
	}
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}

// BarChart draws one value per category (single series).
func BarChart(sz Size, label string, cats []string, vals []float64, tips []string) template.HTML {
	chartW, chartH := sz.W, sz.H
	if len(cats) == 0 {
		return emptyState("No months yet", "Monthly averages appear once drives are sampled.")
	}
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, v := range vals {
		lo, hi = math.Min(lo, v), math.Max(hi, v)
	}
	// bars encode magnitude: baseline must be zero
	_, ymax, ystep := niceRange(0, hi)
	ymin := 0.0
	pw, ph := float64(chartW-padL-padR), float64(chartH-padT-padB)
	slot := pw / float64(len(cats))
	bw := math.Min(56, slot*0.6)
	y := func(v float64) float64 { return padT + ph*(1-(v-ymin)/(ymax-ymin)) }

	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="chart" viewBox="0 0 %d %d" role="img" aria-label="%s">`, chartW, chartH, html.EscapeString(label))
	for v := ymin; v <= ymax+1e-9; v += ystep {
		fmt.Fprintf(&b, `<line class="grid" x1="%d" x2="%d" y1="%.1f" y2="%.1f"/>`, padL, chartW-padR, y(v), y(v))
		fmt.Fprintf(&b, `<text class="tick" x="%d" y="%.1f" text-anchor="end" dy="0.32em">%s</text>`, padL-6, y(v), fmtMin(v))
	}
	every := int(math.Ceil(float64(len(cats)) / 12))
	for i, c := range cats {
		cx := padL + slot*(float64(i)+0.5)
		top := y(vals[i])
		h := y(ymin) - top
		r := math.Min(4, h/2)
		// rounded data-end, square baseline; the whole slot is the hover target
		fmt.Fprintf(&b, `<g class="col" data-x="%s" data-rows="[]"><rect class="hit" x="%.1f" y="%d" width="%.1f" height="%.1f"/>`, html.EscapeString(tips[i]), cx-slot/2, padT, slot, ph)
		fmt.Fprintf(&b, `<path class="bar" d="M%.1f %.1f V%.1f Q%.1f %.1f %.1f %.1f H%.1f Q%.1f %.1f %.1f %.1f V%.1f Z"/>`,
			cx-bw/2, y(ymin), top+r, cx-bw/2, top, cx-bw/2+r, top, cx+bw/2-r, cx+bw/2, top, cx+bw/2, top+r, y(ymin))
		fmt.Fprintf(&b, `<title>%s</title></g>`, html.EscapeString(tips[i]))
		if i%every == 0 {
			fmt.Fprintf(&b, `<text class="tick" x="%.1f" y="%d" text-anchor="middle">%s</text>`, cx, chartH-padB+18, html.EscapeString(c))
		}
	}
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}

func has(s Series, x string) bool { _, ok := s.Values[x]; return ok }

// tipRows encodes tooltip rows (colour class, series name, value) as JSON for data-rows.
func tipRows(rows [][3]string) string {
	b, _ := json.Marshal(rows)
	return string(b)
}

// chartSeq keeps gradient ids unique within a page.
var chartSeq atomic.Int64

// emptyState is Sakani's EmptyState: icon tile, title, one line.
func emptyState(title, desc string) template.HTML {
	return template.HTML(`<div class="empty"><span class="empty__icon">` + string(icon("chart-line")) + `</span><b>` +
		html.EscapeString(title) + `</b><span>` + html.EscapeString(desc) + `</span></div>`)
}

// Sparkline is the small trend line of a stat card: values left to right, scaled to their own range.
func Sparkline(vals []float64) template.HTML {
	if len(vals) < 2 {
		return ""
	}
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, v := range vals {
		lo, hi = math.Min(lo, v), math.Max(hi, v)
	}
	if hi-lo < 1 {
		lo, hi = lo-1, hi+1
	}
	var b strings.Builder
	b.WriteString(`<svg class="spark" viewBox="0 0 100 36" preserveAspectRatio="none" aria-hidden="true"><path d="`)
	for i, v := range vals {
		cmd := "L"
		if i == 0 {
			cmd = "M"
		}
		fmt.Fprintf(&b, "%s%.1f %.1f ", cmd, 100*float64(i)/float64(len(vals)-1), 33-30*(v-lo)/(hi-lo))
	}
	b.WriteString(`"/></svg>`)
	return template.HTML(b.String())
}

// icon renders one Tabler outline icon (icons.go) at 16px; it inherits the text colour.
func icon(name string) template.HTML {
	var b strings.Builder
	b.WriteString(`<svg class="ico" viewBox="0 0 24 24" aria-hidden="true">`)
	for _, d := range tablerPaths[name] {
		b.WriteString(`<path d="` + d + `"/>`)
	}
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}
