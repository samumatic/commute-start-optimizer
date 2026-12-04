package report

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/samumatic/commute-start-optimizer/internal/store"
)

// heatmap shows, per weekday and departure slot, how many minutes a drive takes above that day's
// fastest slot: the pale cells are the times to leave.
type heatmap struct {
	Cols []string
	Rows []heatRow
	Max  float64 // largest delay, minutes
}

type heatRow struct {
	Name  string
	Cells []heatCell
}

type heatCell struct {
	Has   bool
	V     float64 // 0..1, share of Max
	Title string
}

// Style sets the cell's intensity for the stylesheet (a CSS number, never user input).
func (c heatCell) Style() template.CSS { return template.CSS(fmt.Sprintf("--v:%.2f", c.V)) }

// GridStyle sizes the columns: a label column, then one per slot.
func (h *heatmap) GridStyle() template.CSS {
	return template.CSS(fmt.Sprintf("grid-template-columns: 36px repeat(%d, minmax(0, 1fr))", len(h.Cols)))
}

// Every reports whether column i gets a time label: about five per row, so they fit on a phone.
func (h *heatmap) Every(i int) bool {
	n := int(math.Ceil(float64(len(h.Cols)) / 4))
	return i%n == 0
}

// Edge is "start" or "end" for the first and last column, whose labels align inward instead of
// overflowing the card.
func (h *heatmap) Edge(i int) string {
	switch i {
	case 0:
		return "start"
	case len(h.Cols) - 1:
		return "end"
	}
	return ""
}

// maxHeatCols is the most columns the heatmap draws: with 5-minute sampling a four-hour window has
// 49 slots, too many to fit a half-width card, so neighbouring slots are merged.
const maxHeatCols = 24

// newHeatmap builds the heatmap with one row per day in days (weekday names, in order), so a day
// without drives yet shows as an empty row instead of going missing.
func newHeatmap(series []Series, xs []string, days []string) *heatmap {
	h := &heatmap{}
	used := map[string]bool{}
	for _, s := range series {
		for k := range s.Values {
			used[k] = true
		}
	}
	var cols []string
	for _, x := range xs {
		if used[x] {
			cols = append(cols, x)
		}
	}
	if len(cols) == 0 {
		return nil
	}
	// merge runs of k neighbouring slots into one column, named by its first slot
	k := (len(cols) + maxHeatCols - 1) / maxHeatCols
	var groups [][]string
	for i := 0; i < len(cols); i += k {
		groups = append(groups, cols[i:min(i+k, len(cols))])
	}
	for _, g := range groups {
		h.Cols = append(h.Cols, g[0])
	}
	byName := map[string]map[string]float64{}
	for _, s := range series {
		if len(s.Values) == 0 {
			continue
		}
		lo := math.Inf(1)
		vals := map[string]float64{}
		for _, g := range groups {
			sum, n := 0.0, 0
			for _, c := range g {
				if v, ok := s.Values[c]; ok {
					sum, n = sum+v, n+1
				}
			}
			if n > 0 {
				vals[g[0]] = sum / float64(n)
				lo = math.Min(lo, sum/float64(n))
			}
		}
		for c, v := range vals {
			vals[c] = v - lo
			h.Max = math.Max(h.Max, v-lo)
		}
		byName[s.Name] = vals
	}
	for _, name := range days {
		delays, has := byName[name]
		row := heatRow{Name: name[:3]}
		for _, c := range h.Cols {
			d, ok := delays[c]
			cell := heatCell{Has: ok, Title: name + " " + c + ": no data"}
			if !has {
				cell.Title = name + ": no drives yet"
			}
			if ok {
				if h.Max > 0 {
					cell.V = d / h.Max
				}
				cell.Title = fmt.Sprintf("%s %s: +%s vs the day's best", name, c, fmtMin(d))
				if d < 0.5 {
					cell.Title = fmt.Sprintf("%s %s: the day's best", name, c)
				}
			}
			row.Cells = append(row.Cells, cell)
		}
		h.Rows = append(h.Rows, row)
	}
	return h
}

// MaxFmt labels the dark end of the colour scale.
func (h *heatmap) MaxFmt() string { return "+" + fmtMin(h.Max) }

// dailyMeans is the mean observed drive per sampled date, the last n dates, oldest first.
func dailyMeans(points []store.Point, n int) []float64 {
	sum, cnt := map[string]float64{}, map[string]int{}
	for _, p := range points {
		sum[p.LocalDate] += float64(p.DurationS) / 60
		cnt[p.LocalDate]++
	}
	dates := make([]string, 0, len(sum))
	for d := range sum {
		dates = append(dates, d)
	}
	sort.Strings(dates)
	if len(dates) > n {
		dates = dates[len(dates)-n:]
	}
	out := make([]float64, len(dates))
	for i, d := range dates {
		out[i] = sum[d] / float64(cnt[d])
	}
	return out
}

// render executes a page into memory first and sends it in one piece. Streamed in 4 KB chunks, the
// browser painted half-built pages (sidebar first, content later) on every navigation; and a
// template error now gives a clean 500 instead of a cut-off page.
func render(w http.ResponseWriter, t *template.Template, code int, data any) {
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		slog.Error("render", "page", t.Name(), "err", err)
		http.Error(w, "page failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
	w.WriteHeader(code)
	w.Write(buf.Bytes())
}

// staticFiles serves static/ (stylesheet, tokens, font). Names don't change with content,
// so browsers revalidate after a day instead of caching forever.
func staticFiles() http.Handler {
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		panic(err)
	}
	files := http.StripPrefix("/static/", http.FileServerFS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/") { // no directory listings
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=86400")
		files.ServeHTTP(w, r)
	})
}

// assets maps a static file to its URL with a content hash, so a new release is never shown with
// the stylesheet a browser cached from the last one.
var assets sync.Map

func asset(name string) string {
	if u, ok := assets.Load(name); ok {
		return u.(string)
	}
	u := "static/" + name
	if b, err := staticFS.ReadFile("static/" + name); err == nil {
		sum := sha256.Sum256(b)
		u += "?v=" + hex.EncodeToString(sum[:4])
	}
	assets.Store(name, u)
	return u
}
