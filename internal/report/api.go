package report

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/collector"
	"github.com/samumatic/commute-start-optimizer/internal/store"
)

// Read-only JSON API for scripts and assistants. Every endpoint needs an API token
// (Authorization: Bearer cso_…, created in Profile → API tokens) or a signed-in session.
// Everything is scoped to the token's owner: their commutes and samples only.
// Nothing under /api writes to the database except a token's use: last-used time, count per day.

const (
	maxQueryRows  = 10000
	maxQueryBytes = 64 << 10
	queryTimeout  = 15 * time.Second
)

// api guards an endpoint with a bearer token, falling back to the browser session.
func (s *Server) api(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if auth := r.Header.Get("Authorization"); auth != "" {
			tok, ok := strings.CutPrefix(auth, "Bearer ")
			if ok {
				id, err := s.Store.CheckToken(r.Context(), strings.TrimSpace(tok))
				var u store.User
				if err == nil && id != 0 {
					u, err = s.Store.User(r.Context(), id)
				}
				if err != nil && !errors.Is(err, store.ErrNoUser) {
					slog.Error("api token", "err", err)
					writeJSON(w, http.StatusInternalServerError, apiError{"token check failed"})
					return
				}
				if err == nil && id != 0 {
					h.ServeHTTP(w, withUser(r, u))
					return
				}
			}
			w.Header().Set("WWW-Authenticate", `Bearer realm="commute"`)
			writeJSON(w, http.StatusUnauthorized, apiError{"invalid token"})
			return
		}
		if _, ok := me(r); ok {
			h.ServeHTTP(w, r)
			return
		}
		w.Header().Set("WWW-Authenticate", `Bearer realm="commute"`)
		writeJSON(w, http.StatusUnauthorized, apiError{"send Authorization: Bearer <token>; create one in Profile → API tokens"})
	})
}

type apiDayTimes struct {
	Window        string `json:"departure_window"`
	TargetArrival string `json:"target_arrival,omitempty"`
}

type apiError struct {
	Error string `json:"error"`
}

type apiCommute struct {
	ID               int64                  `json:"id"`
	Name             string                 `json:"name"`
	Origin           string                 `json:"origin"`
	OriginLabel      string                 `json:"origin_label"`
	Destination      string                 `json:"destination"`
	DestinationLabel string                 `json:"destination_label"`
	Weekdays         string                 `json:"weekdays"`
	Window           string                 `json:"departure_window"`
	TargetArrival    string                 `json:"target_arrival,omitempty"`
	PerDay           map[string]apiDayTimes `json:"per_day,omitempty"`  // weekdays with their own times
	Provider         string                 `json:"provider,omitempty"` // empty = every configured provider
	Enabled          bool                   `json:"enabled"`
	Paused           string                 `json:"paused,omitempty"` // why it is not sampled
}

func (s *Server) toAPICommute(c store.Commute) apiCommute {
	a := apiCommute{ID: c.ID, Name: c.Name, Origin: c.Origin, OriginLabel: c.OriginLabel,
		Destination: c.Destination, DestinationLabel: c.DestinationLabel, Weekdays: store.WeekdayList(c.Weekdays),
		Window: c.Window.From.String() + "-" + c.Window.To.String(), Provider: c.Provider, Enabled: c.Enabled,
		Paused: pausedReason(s.Live.Get(), c)}
	if c.HasTarget {
		a.TargetArrival = c.Target.String()
	}
	for _, d := range c.Weekdays {
		if t, ok := c.PerDay[d]; ok {
			if a.PerDay == nil {
				a.PerDay = map[string]apiDayTimes{}
			}
			dt := apiDayTimes{Window: t.Window.String()}
			if t.HasTarget {
				dt.TargetArrival = t.Target.String()
			}
			a.PerDay[weekdayNames[d]] = dt
		}
	}
	return a
}

// apiStatus: configuration (without secrets), commutes, request use and what the database holds.
func (s *Server) apiStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cfg := s.Live.Get()
	cs, err := s.Store.CommutesOf(ctx, uid(r))
	if err != nil {
		apiFail(w, err)
		return
	}
	out := map[string]any{
		"now":          time.Now().In(cfg.Location).Format(time.RFC3339),
		"time_zone":    cfg.Location.String(),
		"step_minutes": int(cfg.Step / time.Minute),
		"predict_at":   cfg.PredictAt.String(),
		"roadworks_at": cfg.RoadworksAt.String(),
		"daily_caps":   map[string]int{"google": cfg.GoogleDailyCap, "tomtom": cfg.TomTomDailyCap},
		"query_tables": store.QueryTables,
	}
	var keyed []string
	for _, p := range collector.Providers(cfg) {
		keyed = append(keyed, p.Name())
	}
	out["providers_with_key"] = keyed
	if err := cfg.Validate(); err != nil {
		out["sampling_paused"] = err.Error()
	}
	var acs []apiCommute
	for _, c := range cs {
		acs = append(acs, s.toAPICommute(c))
	}
	out["commutes"] = acs
	for key, q := range map[string]string{
		"samples": `SELECT commute_id, provider, kind, COUNT(*) AS n, SUM(error != '') AS errors,
			MIN(fetched_at) AS first, MAX(fetched_at) AS last FROM samples GROUP BY 1, 2, 3 ORDER BY 1, 2, 3`,
		"api_calls_last_14_days": `SELECT day, provider, n FROM api_calls ORDER BY day DESC, provider LIMIT 28`,
		"last_errors": `SELECT fetched_at, commute_id, provider, kind, slot, error FROM samples
			WHERE error != '' ORDER BY id DESC LIMIT 5`,
	} {
		res, err := s.Store.Query(ctx, uid(r), q, 100)
		if err != nil {
			apiFail(w, err)
			return
		}
		out[key] = res
	}
	writeJSON(w, http.StatusOK, out)
}

type apiSlot struct {
	Slot string `json:"slot"`
	Stat
}

type apiDay struct {
	Weekday string     `json:"weekday"`
	Slots   []apiSlot  `json:"slots"` // minutes; slots without data are left out
	Best    *apiRecomm `json:"best,omitempty"`
}

type apiRecomm struct {
	Slot         string  `json:"slot"`
	MedianMin    float64 `json:"median_min"`
	P90Min       float64 `json:"p90_min"`
	WorstSlot    string  `json:"worst_slot"`
	WorstMedian  float64 `json:"worst_median_min"`
	Samples      int     `json:"samples"`
	ArrivalLimit string  `json:"arrival_limit,omitempty"`
	// with an arrival target: slot is the latest departure on time on 9 of 10 trips
	OnTime  *float64  `json:"on_time_chance,omitempty"`
	Safest  string    `json:"safest_slot,omitempty"` // on time on 99 of 100
	SleepIn *apiTrade `json:"sleep_in,omitempty"`    // a later departure, sometimes late
}

type apiTrade struct {
	Slot     string  `json:"slot"`
	GainMin  float64 `json:"gain_min"`
	OnTime   float64 `json:"on_time_chance"`
	WhenLate float64 `json:"late_min_when_late"`
}

type apiPrediction struct {
	Date  string             `json:"date"`
	Slots map[string]float64 `json:"slots"` // minutes
}

// apiReport: the numbers behind the report page of one commute and provider.
// Query: commute=ID (default: first), provider=google|tomtom (default as on the page).
func (s *Server) apiReport(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	cfg := s.Live.Get()
	cs, err := s.Store.CommutesOf(ctx, uid(r))
	if err != nil {
		apiFail(w, err)
		return
	}
	if len(cs) == 0 {
		writeJSON(w, http.StatusNotFound, apiError{"no commute yet"})
		return
	}
	cm := cs[0]
	if q := r.URL.Query().Get("commute"); q != "" {
		id, _ := strconv.ParseInt(q, 10, 64)
		found := false
		for _, c := range cs {
			if c.ID == id {
				cm, found = c, true
			}
		}
		if !found {
			writeJSON(w, http.StatusNotFound, apiError{"no commute with id " + q})
			return
		}
	}
	provs, err := s.Store.Providers(ctx)
	if err != nil {
		apiFail(w, err)
		return
	}
	prov := pickProvider(provs, r.URL.Query().Get("provider"))
	obs, err := s.Store.Points(ctx, cm, prov, "observed")
	if err != nil {
		apiFail(w, err)
		return
	}
	obs, holidays := cm.Workdays(obs)
	pred, err := s.Store.Points(ctx, cm, prov, "predicted")
	if err != nil {
		apiFail(w, err)
		return
	}

	days := append([]time.Weekday(nil), cm.Weekdays...)
	sort.Slice(days, func(i, j int) bool { return (days[i]+6)%7 < (days[j]+6)%7 })
	var xs []string
	for _, c := range cm.Span().Clocks(cfg.Step) {
		xs = append(xs, c.String())
	}
	var out []apiDay
	for _, c := range Curves(obs, days, xs) {
		d := apiDay{Weekday: weekdayNames[c.Weekday], Slots: []apiSlot{}}
		for _, x := range xs {
			if st, ok := c.Stats[x]; ok {
				d.Slots = append(d.Slots, apiSlot{x, st})
			}
		}
		if rec, ok := Recommend(c, targetOn(cm, c.Weekday)); ok {
			d.Best = &apiRecomm{Slot: rec.Slot, MedianMin: rec.Median, P90Min: rec.P90, WorstSlot: rec.WorstSlot,
				WorstMedian: rec.Worst, Samples: rec.N, ArrivalLimit: rec.ArrivalLimit}
			if rec.ArrivalLimit != "" {
				ch := rec.Chance
				d.Best.OnTime = &ch
				if rec.Sure != nil {
					d.Best.Safest = rec.Sure.Slot
				}
				if t := rec.Trade; t != nil {
					d.Best.SleepIn = &apiTrade{Slot: t.Slot, GainMin: t.GainMin, OnTime: t.Chance, WhenLate: t.WhenLate}
				}
			}
		}
		out = append(out, d)
	}

	var prediction *apiPrediction
	for _, p := range pred {
		if prediction == nil || p.LocalDate > prediction.Date {
			prediction = &apiPrediction{Date: p.LocalDate, Slots: map[string]float64{}}
		}
		if p.LocalDate == prediction.Date {
			prediction.Slots[p.Slot] = float64(p.DurationS) / 60
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"commute":           s.toAPICommute(cm),
		"provider":          prov,
		"providers":         provs,
		"observed_samples":  len(obs),
		"holiday_samples":   holidays,
		"note":              "durations in minutes; only samples for the commute's current addresses count, public holidays left out",
		"days":              out,
		"months":            Months(obs),
		"seasons":           Seasons(obs),
		"latest_prediction": prediction,
	})
}

// apiQuery runs one read-only SELECT on the data tables. GET ?sql=… or POST with the SQL as body.
func (s *Server) apiQuery(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("sql")
	if r.Method == http.MethodPost {
		b, err := io.ReadAll(io.LimitReader(r.Body, maxQueryBytes+1))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, apiError{"read body: " + err.Error()})
			return
		}
		q = string(b)
	}
	q = strings.TrimSpace(q)
	switch {
	case q == "":
		writeJSON(w, http.StatusBadRequest, apiError{"send a SELECT as ?sql= or as the POST body"})
		return
	case len(q) > maxQueryBytes:
		writeJSON(w, http.StatusRequestEntityTooLarge, apiError{"query too long"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), queryTimeout)
	defer cancel()
	res, err := s.Store.Query(ctx, uid(r), q, maxQueryRows)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			code = http.StatusGatewayTimeout
			err = errors.New("query took longer than " + queryTimeout.String())
		}
		writeJSON(w, code, apiError{err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func apiFail(w http.ResponseWriter, err error) {
	slog.Error("api", "err", err)
	writeJSON(w, http.StatusInternalServerError, apiError{"internal error"})
}
