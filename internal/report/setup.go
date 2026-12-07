package report

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/collector"
	"github.com/samumatic/commute-start-optimizer/internal/config"
	"github.com/samumatic/commute-start-optimizer/internal/provider"
	"github.com/samumatic/commute-start-optimizer/internal/slots"
	"github.com/samumatic/commute-start-optimizer/internal/store"
)

// First-run guide: account (done at /register), then a traffic data key, then the commute.
// Keys come before addresses, so address search works by the time anyone types an address.

const (
	stepKey   = "key"
	stepRoute = "route"
	stepDone  = "done"
)

// setupStep is how far the user got. The key step is the admin's; a user who joins an instance
// without a key goes straight to their commute (sampling waits for the admin's key).
func (s *Server) setupStep(ctx context.Context, u store.User) string {
	cfg := s.Live.Get()
	if cfg.GoogleKey == "" && cfg.TomTomKey == "" && u.Admin() {
		return stepKey
	}
	cs, err := s.Store.CommutesOf(ctx, u.ID)
	if err != nil {
		slog.Error("setup: commutes", "err", err)
		return stepDone // don't trap anyone in the guide over a read error
	}
	if len(collector.Active(cs)) == 0 {
		return stepRoute
	}
	return stepDone
}

type setupView struct {
	shell
	Step      string // the step shown open
	Reached   string // how far the saved settings got
	Provider  string // tomtom | google, the key form's choice
	Error     string
	KeyHint   string // e.g. "TomTom key …ab12"
	HasGoogle bool
	HasTomTom bool
	Rail      []railStep
	Num       int         // the open step's number, for "Step 2 of 3"
	Of        int         // steps in this user's guide: 3 for the admin, 2 for someone joining
	New       newDefaults // what a blank commute form starts with, for the commute step
	Next      *nextWindow // done step: when sampling first runs
}

// railStep is one entry of the guide's step list: what it is for, or what was done.
type railStep struct {
	Icon, Title, Sub string
	State            string // done | now | todo
}

// rail lists the guide's steps; open is the step shown ("" on the account form, before anyone exists).
// The key step is the admin's; someone joining an instance only has account and commute.
func rail(admin bool, who, keyHint string, commutes int, open string) []railStep {
	acct := railStep{"user", "Account", "Your name and sign-in", "todo"}
	if who != "" {
		acct.Sub, acct.State = who, "done"
		if admin {
			acct.Sub += " · admin"
		}
	}
	key := railStep{"key", "Traffic data", "A free routing key", "todo"}
	if keyHint != "" {
		key.Sub, key.State = strings.Replace(keyHint, " key", " ·", 1)+" works", "done"
	}
	route := railStep{"route", "Your commute", "Start, destination, days", "todo"}
	if commutes > 0 {
		route.Sub, route.State = plural(commutes, "commute")+" · sampling", "done"
	}
	switch open {
	case "":
		acct.State = "now"
	case stepKey:
		key.State = "now"
	case stepRoute:
		route.State = "now"
	}
	if !admin {
		return []railStep{acct, route}
	}
	return []railStep{acct, key, route}
}

// newDefaults is what the commute form starts with, told in words.
type newDefaults struct{ Days, Window string }

func describeNew() newDefaults {
	c := newCommute()
	days := []string{}
	for _, d := range c.Weekdays {
		days = append(days, d.String())
	}
	text := strings.Join(days, ", ")
	if len(days) == 5 && c.Weekdays[0] == time.Monday && c.Weekdays[4] == time.Friday {
		text = "Monday to Friday"
	}
	return newDefaults{text, c.Window.From.String() + "–" + c.Window.To.String()}
}

// nextWindow is when sampling next runs, with that day's windows drawn on a 24-hour strip.
type nextWindow struct {
	When  string // "today at 15:30", "tomorrow at 06:00", "Mon 14 Dec at 06:00"; "now" while a window is open
	Spans []span // the day's windows, in percent of the day
	Now   float64
	Today bool
}

type span struct{ Left, Width float64 }

// nextSampling finds the first window of the active commutes that has not ended yet, from now on.
func nextSampling(cs []store.Commute, now time.Time) *nextWindow {
	clock := slots.ClockOf(now)
	for i := 0; i < 8; i++ {
		d := now.AddDate(0, 0, i)
		var spans []span
		first, open, found := slots.Clock(24*60), false, false
		for _, c := range collector.Active(cs) {
			if !c.Runs(d) {
				continue
			}
			w := c.On(d.Weekday()).Window
			spans = append(spans, span{float64(w.From) / 14.4, float64(w.To-w.From) / 14.4})
			if i == 0 && w.To < clock {
				continue
			}
			found = true
			if i == 0 && w.From <= clock {
				open = true
			}
			first = min(first, w.From)
		}
		if !found {
			continue
		}
		n := &nextWindow{Spans: spans, Today: i == 0, Now: float64(clock) / 14.4}
		switch {
		case open:
			n.When = "now"
		case i == 0:
			n.When = "today at " + first.String()
		case i == 1:
			n.When = "tomorrow at " + first.String()
		default:
			n.When = d.Format("Mon 2 Jan") + " at " + first.String()
		}
		return n
	}
	return nil
}

func (s *Server) setupView(r *http.Request) setupView {
	cfg := s.Live.Get()
	u, _ := me(r)
	v := setupView{shell: s.frame(r, "setup"), Reached: s.setupStep(r.Context(), u), Provider: "tomtom",
		HasGoogle: cfg.GoogleKey != "", HasTomTom: cfg.TomTomKey != ""}
	v.Step = v.Reached
	if r.URL.Query().Get("step") == stepKey && u.Admin() {
		v.Step = stepKey
	}
	switch {
	case v.HasTomTom:
		v.KeyHint = "TomTom key …" + tail(cfg.TomTomKey)
	case v.HasGoogle:
		v.KeyHint = "Google key …" + tail(cfg.GoogleKey)
		v.Provider = "google"
	}
	cs, err := s.Store.CommutesOf(r.Context(), u.ID)
	if err != nil {
		slog.Error("setup: commutes", "err", err)
	}
	hint := v.KeyHint
	if v.Step == stepKey {
		hint = "" // changing the key: the step is open again
	}
	v.Rail = rail(u.Admin(), v.Who, hint, len(collector.Active(cs)), v.Step)
	v.Of = len(v.Rail)
	for i, st := range v.Rail {
		if st.State == "now" {
			v.Num = i + 1
		}
	}
	v.New = describeNew()
	if v.Step == stepDone {
		v.Next = nextSampling(cs, time.Now().In(cfg.Location))
	}
	return v
}

func tail(k string) string { return k[max(0, len(k)-4):] }

func (s *Server) setupGet(w http.ResponseWriter, r *http.Request) {
	render(w, setupPage, http.StatusOK, s.setupView(r))
}

// setupPost saves the key from the guide, but only once the provider accepted it.
func (s *Server) setupPost(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	prov, key := r.PostFormValue("provider"), strings.TrimSpace(r.PostFormValue("key"))
	v := s.setupView(r)
	v.Step, v.Provider = stepKey, prov
	settingKey := map[string]string{"tomtom": "TOMTOM_API_KEY", "google": "GOOGLE_MAPS_API_KEY"}[prov]
	switch {
	case settingKey == "":
		v.Error = "Pick TomTom or Google."
	case key == "":
		v.Error = "Paste your API key first."
	default:
		if res := s.checkKey(ctx, prov, key); !res.OK {
			v.Error = res.Summary
		}
	}
	if v.Error != "" {
		render(w, setupPage, http.StatusUnprocessableEntity, v)
		return
	}
	if err := s.saveSetting(ctx, settingKey, key); err != nil {
		slog.Error("setup: save key", "err", err)
		http.Error(w, "saving failed", http.StatusInternalServerError)
		return
	}
	slog.Info("setup: API key saved", "provider", prov)
	http.Redirect(w, r, "/setup", http.StatusSeeOther)
}

// saveSetting stores one value and applies the resulting config right away.
func (s *Server) saveSetting(ctx context.Context, k, val string) error {
	saved, err := s.Store.Settings(ctx)
	if err != nil {
		return err
	}
	saved[k] = val
	cfg, err := config.LoadWith(saved)
	if err != nil {
		return err
	}
	if err := s.Store.SaveSettings(ctx, map[string]string{k: val}); err != nil {
		return err
	}
	s.Live.Set(cfg)
	return nil
}

func (s *Server) providers(cfg *config.Config) []provider.Provider {
	if s.Providers != nil {
		return s.Providers(cfg)
	}
	return collector.Providers(cfg)
}

type checkPart struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

type keyCheck struct {
	OK      bool        `json:"ok"`
	Summary string      `json:"summary"`
	Parts   []checkPart `json:"parts"`
}

// Two fixed points in central Berlin: a short live route proves the key can do travel times.
const checkFrom, checkTo, checkQuery = "52.525083,13.369400", "52.516275,13.377704", "Brandenburger Tor, Berlin"

// checkKey tries one live route and one address search with the key. The route call counts
// against the provider's daily cap like any other.
func (s *Server) checkKey(ctx context.Context, prov, key string) keyCheck {
	cfg := &config.Config{}
	switch prov {
	case "google":
		cfg.GoogleKey = key
	case "tomtom":
		cfg.TomTomKey = key
	default:
		return keyCheck{Summary: "Unknown provider."}
	}
	live := s.Live.Get()
	res := keyCheck{}
	route := checkPart{Name: "Travel times"}
	for _, p := range s.providers(cfg) {
		if p.Name() != prov {
			continue
		}
		cap := map[string]int{"google": live.GoogleDailyCap, "tomtom": live.TomTomDailyCap}[prov]
		if err := s.Store.TakeCall(ctx, time.Now().In(live.Location).Format("2006-01-02"), prov, cap); err != nil {
			route.Detail = "Today's call limit for this provider is used up; try again tomorrow or raise it in settings."
			if !errors.Is(err, store.ErrCapReached) {
				route.Detail = err.Error()
			}
			break
		}
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		t0 := time.Now()
		_, err := p.Route(cctx, provider.Request{Origin: checkFrom, Destination: checkTo})
		cancel()
		if err != nil {
			route.Detail = friendly(prov, "route", err)
		} else {
			route.OK, route.Detail = true, "answered in "+time.Since(t0).Round(10*time.Millisecond).String()
		}
	}
	search := checkPart{Name: "Address search"}
	for _, sr := range s.searchers(cfg) {
		if sr.Name() != prov {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		ps, err := sr.Search(cctx, checkQuery, 1)
		cancel()
		switch {
		case err != nil:
			search.Detail = friendly(prov, "search", err)
		case len(ps) == 0:
			search.Detail = "answered, but found nothing for a test address"
		default:
			search.OK, search.Detail = true, "works"
		}
	}
	res.Parts = []checkPart{route, search}
	res.OK = route.OK
	switch {
	case route.OK && search.OK:
		res.Summary = "The key works."
	case route.OK:
		res.Summary = "The key works for travel times. Address search failed: " + search.Detail
	default:
		res.Summary = "The key didn't work: " + route.Detail
	}
	return res
}

// friendly turns a provider error into a hint a person can act on.
func friendly(prov, part string, err error) string {
	msg := err.Error()
	low := strings.ToLower(msg)
	api := map[string]string{"google/route": "Routes API", "google/search": "Geocoding API", "tomtom/route": "Routing API", "tomtom/search": "Search API"}[prov+"/"+part]
	switch {
	case strings.Contains(low, "has not been used") || strings.Contains(low, "is disabled") || strings.Contains(low, "service_disabled") || strings.Contains(low, "not authorized to use this api"):
		return "the " + api + " isn't enabled for this key. Enable it in the provider's console."
	case strings.Contains(msg, "HTTP 401") || strings.Contains(msg, "HTTP 403") || strings.Contains(low, "api key not valid") || strings.Contains(low, "request_denied"):
		return "the provider refused the key. Check that it was copied completely and that the " + api + " is allowed for it."
	case strings.Contains(msg, "HTTP 429"):
		return "the provider is rate limiting; try again in a minute."
	case strings.HasPrefix(msg, "request failed"):
		return "couldn't reach the provider (" + strings.TrimPrefix(strings.TrimPrefix(msg, "request failed"), ": ") + ")."
	}
	if len(msg) > 160 {
		msg = msg[:160] + "…"
	}
	return msg
}

// keyCheckHandler checks a pasted key, or the saved one when the box is empty.
func (s *Server) keyCheckHandler(w http.ResponseWriter, r *http.Request) {
	prov, key := r.PostFormValue("provider"), strings.TrimSpace(r.PostFormValue("key"))
	cfg := s.Live.Get()
	saved := map[string]string{"google": cfg.GoogleKey, "tomtom": cfg.TomTomKey}[prov]
	if key == "" {
		key = saved
	}
	if key == "" {
		writeJSON(w, http.StatusOK, keyCheck{Summary: "Paste a key first."})
		return
	}
	res := s.checkKey(r.Context(), prov, key)
	if key == saved { // the Settings overview shows the last check of the key in use
		if err := s.Store.SetRun(r.Context(), "check:"+prov, store.Run{At: time.Now(), OK: res.OK, Detail: res.Summary}); err != nil {
			slog.Error("record key check", "err", err)
		}
	}
	writeJSON(w, http.StatusOK, res)
}
