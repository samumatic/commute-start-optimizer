package report

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/collector"
	"github.com/samumatic/commute-start-optimizer/internal/config"
	"github.com/samumatic/commute-start-optimizer/internal/slots"
	"github.com/samumatic/commute-start-optimizer/internal/store"
)

// providerStatus is one provider on the Settings overview and its Providers card: whether its
// key works, today's calls against the cap, and the projected busiest day.
type providerStatus struct {
	Key, Name string
	Set       bool   // has an API key
	State     string // ok | bad | warn | none
	Label     string // Works, Failing, Cap reached, Not used yet, No key
	Detail    string // when it last answered, or why it failed
	Today     int
	Cap       int
	TodayPct  int
	PeakPct   int         // busiest projected day, % of the cap
	Budget    *budgetView // projected requests per weekday; nil without a key
}

// jobStatus is one background job on the overview.
type jobStatus struct {
	State  string // ok | bad | none
	Detail string
}

// settingsStatus is everything the Settings overview tab shows.
type settingsStatus struct {
	Providers []providerStatus
	Active    int    // commutes being sampled
	Next      string // next sampling slot, "Tue 8 Dec, 06:10" or "07:40" today
	Paused    string // why sampling is paused, if it is
	Forecast  jobStatus
	Roadworks jobStatus
	SSO       bool
	Attention map[string]bool // tab id -> something there needs a look
}

// lastOf returns the newest of runs.
func lastOf(rs ...store.Run) (store.Run, bool) {
	var best store.Run
	found := false
	for _, r := range rs {
		if !r.At.IsZero() && (!found || r.At.After(best.At)) {
			best, found = r, true
		}
	}
	return best, found
}

// when writes a past moment relative to now: "08:30" today, "yesterday 08:30", else "Tue 8 Dec, 08:30".
func when(t, now time.Time) string {
	t = t.In(now.Location())
	switch daysAhead(t, now) {
	case 0:
		return t.Format("15:04")
	case -1:
		return "yesterday " + t.Format("15:04")
	}
	return fmtDate(t, now, true)
}

// short keeps a provider's error to one readable line.
func short(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 140 {
		s = string(r[:139]) + "…"
	}
	return s
}

// nextSlot returns the next departure slot any active commute samples after now, if there is one this week.
func nextSlot(cfg *config.Config, cs []store.Commute, now time.Time) (time.Time, bool) {
	now = now.In(cfg.Location)
	var best time.Time
	for day := 0; day < 8; day++ {
		d := now.AddDate(0, 0, day)
		for _, cm := range collector.Active(cs) {
			if !slots.HasDay(cm.Weekdays, d.Weekday()) {
				continue
			}
			for _, c := range cm.On(d.Weekday()).Window.Clocks(cfg.Step) {
				if t := c.On(d, cfg.Location); t.After(now) && (best.IsZero() || t.Before(best)) {
					best = t
				}
			}
		}
		if !best.IsZero() {
			return best, true
		}
	}
	return best, false
}

func (s *Server) settingsOverview(ctx context.Context, cfg *config.Config, all []store.Commute, budgets []budgetView, now time.Time) settingsStatus {
	now = now.In(cfg.Location)
	ov := settingsStatus{Attention: map[string]bool{}, SSO: cfg.OIDCEnabled(), Active: len(collector.Active(all))}
	runs, err := s.Store.Runs(ctx)
	if err != nil {
		slog.Error("overview: runs", "err", err)
	}
	observed, err := s.Store.LastSamples(ctx, "observed")
	if err != nil {
		slog.Error("overview: samples", "err", err)
	}
	predicted, err := s.Store.LastSamples(ctx, "predicted")
	if err != nil {
		slog.Error("overview: samples", "err", err)
	}
	calls, err := s.Store.CallsOn(ctx, now.Format("2006-01-02"))
	if err != nil {
		slog.Error("overview: calls", "err", err)
	}

	for _, p := range []struct{ key, apiKey string }{{"google", cfg.GoogleKey}, {"tomtom", cfg.TomTomKey}} {
		ps := providerStatus{Key: p.key, Name: providerName(p.key), Set: p.apiKey != "", Today: calls[p.key], Cap: collector.Cap(cfg, p.key)}
		if ps.Cap > 0 {
			ps.TodayPct = min(100, ps.Today*100/ps.Cap)
		}
		for i := range budgets {
			if budgets[i].Provider == p.key {
				ps.Budget = &budgets[i]
				ps.PeakPct = 100
				if ps.Cap > 0 {
					ps.PeakPct = min(100, budgets[i].Peak*100/ps.Cap)
				}
			}
		}
		check := runs["check:"+p.key]
		last, seen := lastOf(observed[p.key], predicted[p.key], check)
		switch {
		case !ps.Set:
			ps.State, ps.Label, ps.Detail = "none", "No key", "Add one to use "+ps.Name+"."
		case seen && !last.OK:
			ps.State, ps.Label = "bad", "Failing"
			ps.Detail = when(last.At, now) + ": " + short(last.Detail)
		case ps.Cap > 0 && ps.Today >= ps.Cap:
			ps.State, ps.Label, ps.Detail = "warn", "Cap reached", "The rest of today's slots are skipped."
		case seen && !check.At.IsZero() && !check.At.Before(last.At):
			ps.State, ps.Label, ps.Detail = "ok", "Works", "checked "+when(last.At, now)
		case seen:
			ps.State, ps.Label, ps.Detail = "ok", "Works", "last answer "+when(last.At, now)
		default:
			ps.State, ps.Label, ps.Detail = "none", "Not used yet", "Check the key to test it."
		}
		if ps.State == "bad" || ps.State == "warn" || (ps.Budget != nil && ps.Budget.Over()) {
			ov.Attention["keys"] = true
		}
		ov.Providers = append(ov.Providers, ps)
	}
	if !ov.Providers[0].Set && !ov.Providers[1].Set {
		ov.Attention["keys"] = true
	}

	switch err := cfg.Validate(); {
	case err != nil:
		ov.Paused = err.Error()
	case ov.Active == 0:
		ov.Paused = "no active commute"
	default:
		if t, ok := nextSlot(cfg, all, now); ok {
			ov.Next = t.Format("15:04")
			if daysAhead(t, now) > 0 {
				ov.Next = fmtDate(t, now, true)
			}
		}
	}
	if ov.Paused != "" {
		ov.Attention["schedule"] = true
	}

	var ps []store.Run
	for _, r := range predicted {
		ps = append(ps, r)
	}
	if r, ok := lastOf(ps...); ok {
		ov.Forecast = jobStatus{State: "ok", Detail: "Last ran " + when(r.At, now)}
		if !r.OK {
			ov.Forecast = jobStatus{State: "bad", Detail: "Failed " + when(r.At, now) + ": " + short(r.Detail)}
		}
	} else {
		ov.Forecast = jobStatus{State: "none", Detail: "Not run yet"}
	}
	if r, ok := runs["roadworks"]; ok {
		ov.Roadworks = jobStatus{State: "ok", Detail: "Last ran " + when(r.At, now) + " · " + r.Detail}
		if !r.OK {
			ov.Roadworks = jobStatus{State: "bad", Detail: "Failed " + when(r.At, now) + ": " + short(r.Detail)}
			ov.Attention["schedule"] = true
		}
	} else {
		ov.Roadworks = jobStatus{State: "none", Detail: "Not run yet"}
	}
	return ov
}
