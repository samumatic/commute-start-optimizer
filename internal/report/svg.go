package report

import (
	"fmt"
	"html"
	"html/template"
	"math"
	"strings"
)

// Series colours are CSS variables (see page.tmpl) so light/dark both work.
// Fixed order, never cycled: weekday Mon..Sun -> slot 1..7.
var seriesVars = []string{"--s1", "--s2", "--s3", "--s4", "--s5", "--s6", "--s7"}

type Series struct {
	Name   string
	Color  string             // CSS var name
	Values map[string]float64 // x label -> minutes; missing = gap
	Dashed bool
}

const (
	chartW, chartH         = 760, 300
	padL, padR, padT, padB = 48, 16, 12, 36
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
func LineChart(label string, xs []string, series []Series) template.HTML {
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, s := range series {
		for _, v := range s.Values {
			lo, hi = math.Min(lo, v), math.Max(hi, v)
		}
	}
	if len(xs) == 0 || math.IsInf(lo, 1) {
		return template.HTML(`<p class="empty">No data yet.</p>`)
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
	every := int(math.Ceil(float64(len(xs)) / 12))
	for i, lbl := range xs {
		if i%every == 0 {
			fmt.Fprintf(&b, `<text class="tick" x="%.1f" y="%d" text-anchor="middle">%s</text>`, x(i), chartH-padB+18, html.EscapeString(lbl))
		}
	}
	for _, s := range series {
		var path strings.Builder
		pen := false
		for i, lbl := range xs {
			v, ok := s.Values[lbl]
			if !ok {
				pen = false
				continue
			}
			cmd := "L"
			if !pen {
				cmd = "M"
			}
			fmt.Fprintf(&path, "%s%.1f %.1f ", cmd, x(i), y(v))
			pen = true
		}
		dash := ""
		if s.Dashed {
			dash = ` stroke-dasharray="6 4"`
		}
		fmt.Fprintf(&b, `<path class="line" d="%s" style="stroke:var(%s)"%s/>`, strings.TrimSpace(path.String()), s.Color, dash)
		for i, lbl := range xs {
			if v, ok := s.Values[lbl]; ok {
				// visible 4px-radius marker with a surface ring, inside a larger invisible hit target
				fmt.Fprintf(&b, `<g class="pt"><circle class="hit" cx="%.1f" cy="%.1f" r="10"/><circle class="dot" cx="%.1f" cy="%.1f" r="4" style="fill:var(%s)"/><title>%s · leave %s · %s</title></g>`,
					x(i), y(v), x(i), y(v), s.Color, html.EscapeString(s.Name), lbl, fmtMin(v))
			}
		}
	}
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}

// BarChart draws one value per category (single series).
func BarChart(label string, cats []string, vals []float64, tips []string) template.HTML {
	if len(cats) == 0 {
		return template.HTML(`<p class="empty">No data yet.</p>`)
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
	bw := math.Min(48, slot*0.7)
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
		// rounded data-end, square baseline
		fmt.Fprintf(&b, `<g class="pt"><rect class="hit" x="%.1f" y="%d" width="%.1f" height="%.1f"/>`, cx-slot/2, padT, slot, ph)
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
