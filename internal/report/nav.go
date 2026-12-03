package report

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/slots"
	"github.com/samumatic/commute-start-optimizer/internal/store"
)

// The sidebar lists the commutes. A trip and its return trip (origin and destination swapped)
// share one row named after the place; the page header switches between the two directions.

// manyRows is from how many rows on the sidebar gets a filter and folds the routes without a trip today.
const manyRows = 8

// navRow is one route in the sidebar: one commute, or a pair of commutes in opposite directions.
type navRow struct {
	Name    string
	Trips   []store.Commute // creation order; a pair has two
	Leave   string          // when to leave today on the trip that is next, "" without a trip today
	Href    string          // the trip that is next today
	Current bool
}

// IDs are the commutes of the row.
func (r navRow) IDs() []int64 {
	ids := make([]int64, len(r.Trips))
	for i, c := range r.Trips {
		ids[i] = c.ID
	}
	return ids
}

// Key is the row's id in links (the roadworks filter): its first commute.
func (r navRow) Key() int64 { return r.Trips[0].ID }

// Has reports whether commute id is on this row.
func (r navRow) Has(id int64) bool {
	for _, c := range r.Trips {
		if c.ID == id {
			return true
		}
	}
	return false
}

// placeName is what a route is called without a stored name: the first trip's name without a
// leading "To" ("To work" → "Work").
func placeName(c store.Commute) string {
	n := strings.TrimSpace(c.Name)
	for _, p := range []string{"To ", "to "} {
		if rest, ok := strings.CutPrefix(n, p); ok && strings.TrimSpace(rest) != "" {
			r := []rune(strings.TrimSpace(rest))
			return strings.ToUpper(string(r[0])) + string(r[1:])
		}
	}
	return n
}

// fold groups commutes into sidebar rows: each commute is paired with the first later one that
// runs the other way between the same two places. A third trip on that route gets its own row.
func fold(commutes []store.Commute) []navRow {
	byID := append([]store.Commute(nil), commutes...)
	sort.SliceStable(byID, func(i, j int) bool { return byID[i].ID < byID[j].ID })
	used := map[int64]bool{}
	rowOf := map[int64]*navRow{}
	var rows []*navRow
	for i, a := range byID {
		if used[a.ID] {
			continue
		}
		used[a.ID] = true
		row := &navRow{Trips: []store.Commute{a}}
		for _, b := range byID[i+1:] {
			if !used[b.ID] && a.Ready() && b.Origin == a.Destination && b.Destination == a.Origin {
				used[b.ID] = true
				row.Trips = append(row.Trips, b)
				break
			}
		}
		row.Name = placeName(a)
		for _, c := range row.Trips {
			if c.Place != "" {
				row.Name = c.Place
				break
			}
		}
		rows = append(rows, row)
		for _, c := range row.Trips {
			rowOf[c.ID] = row
		}
	}
	// keep the list in display order: a row sits where its first commute is
	var out []navRow
	seen := map[*navRow]bool{}
	for _, c := range commutes {
		if r := rowOf[c.ID]; !seen[r] {
			seen[r] = true
			out = append(out, *r)
		}
	}
	return out
}

// nextTrip is the trip of the row whose departure window is next today: the earliest window that has
// not ended yet, else (all done or none today) the trip that starts earliest on its days.
func nextTrip(r navRow, now time.Time) store.Commute {
	cur := slots.Clock(now.Hour()*60 + now.Minute())
	best, found := r.Trips[0], false
	for _, c := range r.Trips {
		if !slots.HasDay(c.Weekdays, now.Weekday()) {
			continue
		}
		w := c.On(now.Weekday()).Window
		if w.To < cur {
			continue
		}
		if !found || w.From < best.On(now.Weekday()).Window.From {
			best, found = c, true
		}
	}
	if found {
		return best
	}
	for _, c := range r.Trips[1:] {
		if c.Span().From < best.Span().From {
			best = c
		}
	}
	return best
}

// todayLeave is when to leave on commute c today: the pick from its data, else the start of
// today's window; "" when it has no trip today.
func todayLeave(c store.Commute, now time.Time, picks map[int64]string) string {
	if !slots.HasDay(c.Weekdays, now.Weekday()) {
		return ""
	}
	if p := picks[c.ID]; p != "" {
		return p
	}
	return c.On(now.Weekday()).Window.From.String()
}

// navRows are the sidebar rows with today's times and links, current marks the shown commute.
func navRows(commutes []store.Commute, now time.Time, picks map[int64]string, current int64) []navRow {
	rows := fold(commutes)
	for i := range rows {
		r := &rows[i]
		next := nextTrip(*r, now)
		r.Href = "c/" + strconv.FormatInt(next.ID, 10)
		r.Leave = todayLeave(next, now, picks)
		if r.Leave == "" {
			for _, c := range r.Trips {
				if l := todayLeave(c, now, picks); l != "" {
					r.Leave = l
					break
				}
			}
		}
		r.Current = r.Has(current)
	}
	return rows
}

// navList is the commute list in the sidebar and the phone's sheet.
type navList struct {
	Rows   []navRow // with a trip today (all rows when the list is short)
	Other  []navRow // without a trip today, folded; only with a long list
	Filter bool     // the list is long enough for a filter
	Q      string   // the server-side filter, for browsers without JavaScript
	Open   bool     // the folded part holds the current row, or a filter is set
}

func newNavList(rows []navRow, q string) navList {
	l := navList{Filter: len(rows) >= manyRows, Q: strings.TrimSpace(q)}
	needle := strings.ToLower(l.Q)
	for _, r := range rows {
		if l.Filter && needle != "" && !r.Current && !strings.Contains(strings.ToLower(r.Name), needle) {
			continue
		}
		if l.Filter && r.Leave == "" {
			l.Other = append(l.Other, r)
			l.Open = l.Open || r.Current || needle != ""
			continue
		}
		l.Rows = append(l.Rows, r)
	}
	return l
}

// Pinned is the list for the phone's sheet: the current row first.
func (l navList) Pinned() []navRow {
	var out []navRow
	for _, r := range append(append([]navRow(nil), l.Rows...), l.Other...) {
		if r.Current {
			out = append([]navRow{r}, out...)
		} else {
			out = append(out, r)
		}
	}
	return out
}

// pickCache keeps each commute's leave-by time for today a few minutes, so the sidebar on every
// page doesn't recompute every commute's curves.
type pickCache struct {
	mu      sync.Mutex
	m       map[string]pickEntry
	provs   []string // providers with samples, most first (a scan of all samples)
	provsAt time.Time
}

type pickEntry struct {
	slot string
	at   time.Time
}

const pickTTL = 10 * time.Minute

// todayPicks is the leave-by time today per commute (from the observed data of the page's default
// provider), only for commutes with enough data.
func (s *Server) todayPicks(ctx context.Context, commutes []store.Commute, now time.Time) map[int64]string {
	out := map[int64]string{}
	cfg := s.Live.Get()
	day := now.Format("2006-01-02")
	s.picks.mu.Lock()
	if s.picks.m == nil || len(s.picks.m) > 1000 { // a new day's keys replace the old ones
		s.picks.m = map[string]pickEntry{}
	}
	provs := s.picks.provs
	if time.Since(s.picks.provsAt) >= pickTTL {
		provs = nil
	}
	s.picks.mu.Unlock()
	if provs == nil {
		var err error
		if provs, err = s.Store.Providers(ctx); err != nil {
			return out
		}
		s.picks.mu.Lock()
		s.picks.provs, s.picks.provsAt = provs, time.Now()
		s.picks.mu.Unlock()
	}
	prov := pickProvider(provs, "")
	if prov == "" {
		return out
	}
	for _, c := range commutes {
		if !slots.HasDay(c.Weekdays, now.Weekday()) {
			continue
		}
		key := strconv.FormatInt(c.ID, 10) + "|" + prov + "|" + day + "|" + c.On(now.Weekday()).Window.String() + "|" + targetText(c)
		s.picks.mu.Lock()
		e, ok := s.picks.m[key]
		s.picks.mu.Unlock()
		if ok && time.Since(e.at) < pickTTL {
			out[c.ID] = e.slot
			continue
		}
		obs, err := s.Store.Points(ctx, c, prov, "observed")
		if err != nil {
			continue
		}
		var xs []string
		for _, x := range c.Span().Clocks(cfg.Step) {
			xs = append(xs, x.String())
		}
		slot := ""
		for _, cv := range Curves(obs, []time.Weekday{now.Weekday()}, xs) {
			if rec, ok := Recommend(cv, targetOn(c, cv.Weekday)); ok {
				slot = rec.Slot
			}
		}
		s.picks.mu.Lock()
		s.picks.m[key] = pickEntry{slot, time.Now()}
		s.picks.mu.Unlock()
		out[c.ID] = slot
	}
	return out
}
