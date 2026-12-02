package report

import (
	"log/slog"
	"net/http"
	"strings"
	"time"
)

type roadworksData struct {
	shell
	Items  []rwView
	Roads  []string // Autobahns with active roadworks near the route
	Radius int
	Swept  bool // a route is known, so the daily sweep has something to match against
}

// Description splits the API's multi-line text into lines for display.
func (r rwView) Lines() []string {
	var out []string
	for _, l := range strings.Split(r.Description, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// roadworksPage lists roadworks near the route on a page of its own.
func (s *Server) roadworksPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cfg := s.Live.Get()
	rws, err := s.Store.Roadworks(ctx, time.Now().Add(-48*time.Hour))
	if err != nil {
		slog.Error("roadworks", "err", err)
		http.Error(w, "roadworks failed", http.StatusInternalServerError)
		return
	}
	d := roadworksData{shell: s.frame(r, "roadworks"), Radius: int(cfg.RoadworksRadius)}
	seen := map[string]bool{}
	for _, rw := range rws {
		d.Items = append(d.Items, rwView{
			Roadwork:  rw,
			New:       time.Since(rw.FirstSeen) < 7*24*time.Hour,
			FirstSeen: rw.FirstSeen.In(cfg.Location).Format("02 Jan 2006"),
			DistanceM: int(rw.DistanceM),
		})
		if !seen[rw.Road] {
			seen[rw.Road] = true
			d.Roads = append(d.Roads, rw.Road)
		}
	}
	polys, err := s.Store.RecentPolylines(ctx, time.Now().Add(-14*24*time.Hour))
	d.Swept = err == nil && len(polys) > 0
	render(w, roadworksTpl, http.StatusOK, d)
}
