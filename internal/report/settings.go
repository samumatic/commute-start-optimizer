package report

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/collector"
	"github.com/samumatic/commute-start-optimizer/internal/config"
	"github.com/samumatic/commute-start-optimizer/internal/provider"
	"github.com/samumatic/commute-start-optimizer/internal/slots"
	"github.com/samumatic/commute-start-optimizer/internal/store"
)

func (s *Server) searchers(cfg *config.Config) []provider.Searcher {
	if s.Searchers != nil {
		return s.Searchers(cfg)
	}
	return collector.Searchers(cfg)
}

type addrView struct {
	Name     string // form field prefix: home | work
	Title    string
	Query    string // text shown in the search box
	Coords   string // "lat,lon" when the address resolved to a point
	Label    string
	Source   string
	Error    string
	Verified bool
}

// MapURL links the resolved point on OpenStreetMap.
func (a addrView) MapURL() string {
	lat, lon, ok := provider.ParseLatLon(a.Coords)
	if !ok {
		return ""
	}
	return fmt.Sprintf("https://www.openstreetmap.org/?mlat=%f&mlon=%f#map=17/%f/%f", lat, lon, lat, lon)
}

type keyView struct {
	Name, Title, Hint, Source, Help string
	Set                             bool
}

type dayView struct {
	Name    string
	Checked bool
}

type settingsView struct {
	shell
	Saved       bool
	Notes       []string
	Errors      map[string]string
	Src         map[string]string
	Home, Work  addrView
	Google      keyView
	TomTom      keyView
	Days        []dayView
	MorningFrom string
	MorningTo   string
	EveningFrom string
	EveningTo   string
	StepMin     int
	Target      string
	TargetOff   bool
	PredictAt   string
	RoadworksAt string
	TZ          string
	GoogleCap   string
	TomTomCap   string
	Radius      string
	Roads       string
	CanSearch   bool

	OIDCIssuer   string
	OIDCClientID string
	OIDCSecret   keyView
	OIDCAllowed  string
	OIDCName     string
	CallbackURL  string
	PublicReport bool
}

var dayOrder = []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}

// view renders effective raw values (saved over env over default).
func view(saved map[string]string) *settingsView {
	get := func(k string) string { return config.Value(k, saved) }
	v := &settingsView{Errors: map[string]string{}, Src: map[string]string{}}
	for _, f := range config.Editable {
		v.Src[f.Key] = config.Source(f.Key, saved)
	}
	addr := func(name, title, key string) addrView {
		a := addrView{Name: name, Title: title, Source: v.Src[key], Label: get(key + "_LABEL")}
		raw := get(key)
		if _, _, ok := provider.ParseLatLon(raw); ok {
			a.Coords, a.Verified = raw, true
			a.Query = a.Label
			if a.Query == "" {
				a.Query = raw
			}
		} else {
			a.Query = raw
		}
		return a
	}
	v.Home = addr("home", "Home (start of the morning trip)", "COMMUTE_HOME")
	v.Work = addr("work", "Work (destination of the morning trip)", "COMMUTE_WORK")

	key := func(name, title, k, help string) keyView {
		kv := keyView{Name: name, Title: title, Source: v.Src[k], Help: help}
		if val := get(k); val != "" {
			kv.Set = true
			kv.Hint = "…" + val[max(0, len(val)-4):]
		}
		return kv
	}
	v.Google = key("google_key", "Google Maps API key", "GOOGLE_MAPS_API_KEY", "Routes API for travel times. Address search also needs the Geocoding API enabled on this key.")
	v.TomTom = key("tomtom_key", "TomTom API key", "TOMTOM_API_KEY", "Routing + Search API (address search uses TomTom first when set).")
	v.CanSearch = v.Google.Set || v.TomTom.Set

	days, _ := slots.ParseWeekdays(get("COMMUTE_WEEKDAYS"))
	for _, n := range dayOrder {
		d, _ := slots.ParseWeekdays(n)
		v.Days = append(v.Days, dayView{n, len(d) == 1 && slots.HasDay(days, d[0])})
	}
	v.MorningFrom, v.MorningTo, _ = strings.Cut(get("COMMUTE_MORNING"), "-")
	v.EveningFrom, v.EveningTo, _ = strings.Cut(get("COMMUTE_EVENING"), "-")
	if d, err := time.ParseDuration(get("COMMUTE_STEP")); err == nil {
		v.StepMin = int(d / time.Minute)
	}
	if t := get("COMMUTE_TARGET_ARRIVAL"); t == "off" {
		v.TargetOff = true
	} else {
		v.Target = t
	}
	v.PredictAt, v.RoadworksAt, v.TZ = get("COMMUTE_PREDICT_AT"), get("COMMUTE_ROADWORKS_AT"), get("COMMUTE_TZ")
	v.GoogleCap, v.TomTomCap = get("GOOGLE_DAILY_CAP"), get("TOMTOM_DAILY_CAP")
	v.Radius, v.Roads = get("ROADWORKS_RADIUS_M"), get("AUTOBAHN_ROADS")
	v.OIDCIssuer, v.OIDCClientID, v.OIDCAllowed, v.OIDCName = get("OIDC_ISSUER"), get("OIDC_CLIENT_ID"), get("OIDC_ALLOWED"), get("OIDC_NAME")
	v.PublicReport = get("PUBLIC_REPORT") == "on"
	v.OIDCSecret = key("oidc_secret", "Client secret", "OIDC_CLIENT_SECRET", "Leave empty for a public client.")
	return v
}

func (s *Server) settingsGet(w http.ResponseWriter, r *http.Request) {
	saved, err := s.Store.Settings(r.Context())
	if err != nil {
		slog.Error("settings", "err", err)
		http.Error(w, "settings failed", http.StatusInternalServerError)
		return
	}
	s.renderSettings(w, r, http.StatusOK, view(saved))
}

func (s *Server) renderSettings(w http.ResponseWriter, r *http.Request, code int, v *settingsView) {
	v.User, v.Active = s.userOf(r), "settings"
	v.CallbackURL = CallbackURL(r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	if err := settingsPage.Execute(w, v); err != nil {
		slog.Error("render settings", "err", err)
	}
}

// fieldOf maps a config key to the form field that shows its error.
var fieldOf = map[string]string{
	"COMMUTE_MORNING": "morning", "COMMUTE_EVENING": "evening", "COMMUTE_STEP": "step",
	"COMMUTE_WEEKDAYS": "weekdays", "COMMUTE_TARGET_ARRIVAL": "target", "COMMUTE_PREDICT_AT": "predict_at",
	"COMMUTE_ROADWORKS_AT": "roadworks_at", "COMMUTE_TZ": "tz", "GOOGLE_DAILY_CAP": "google_cap",
	"TOMTOM_DAILY_CAP": "tomtom_cap", "ROADWORKS_RADIUS_M": "radius", "AUTOBAHN_ROADS": "roads",
}

func (s *Server) settingsPost(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	saved, err := s.Store.Settings(ctx)
	if err != nil {
		slog.Error("settings", "err", err)
		http.Error(w, "settings failed", http.StatusInternalServerError)
		return
	}
	f := func(k string) string { return strings.TrimSpace(r.PostFormValue(k)) }

	// Submitted raw values, before address resolution.
	next := map[string]string{}
	for k, v := range saved {
		next[k] = v
	}
	set := func(k, v string) { next[k] = v }
	set("COMMUTE_WEEKDAYS", strings.Join(r.PostForm["weekday"], ","))
	set("COMMUTE_MORNING", f("morning_from")+"-"+f("morning_to"))
	set("COMMUTE_EVENING", f("evening_from")+"-"+f("evening_to"))
	set("COMMUTE_STEP", f("step")+"m")
	if r.PostFormValue("target_off") != "" {
		set("COMMUTE_TARGET_ARRIVAL", "off")
	} else {
		set("COMMUTE_TARGET_ARRIVAL", f("target"))
	}
	set("COMMUTE_PREDICT_AT", f("predict_at"))
	set("COMMUTE_ROADWORKS_AT", f("roadworks_at"))
	set("COMMUTE_TZ", f("tz"))
	set("GOOGLE_DAILY_CAP", f("google_cap"))
	set("TOMTOM_DAILY_CAP", f("tomtom_cap"))
	set("ROADWORKS_RADIUS_M", f("radius"))
	set("AUTOBAHN_ROADS", f("roads"))
	set("OIDC_ISSUER", strings.TrimRight(f("oidc_issuer"), "/"))
	set("OIDC_CLIENT_ID", f("oidc_client_id"))
	set("OIDC_ALLOWED", f("oidc_allowed"))
	set("OIDC_NAME", f("oidc_name"))
	if r.PostFormValue("public_report") != "" {
		set("PUBLIC_REPORT", "on")
	} else {
		set("PUBLIC_REPORT", "off")
	}
	// Keys: blank keeps the current one; the remove box drops the saved one.
	for _, k := range []struct{ field, key string }{{"google_key", "GOOGLE_MAPS_API_KEY"}, {"tomtom_key", "TOMTOM_API_KEY"}, {"oidc_secret", "OIDC_CLIENT_SECRET"}} {
		if r.PostFormValue(k.field+"_clear") != "" {
			set(k.key, "")
		} else if v := f(k.field); v != "" {
			set(k.key, v)
		}
	}

	errs := map[string]string{}
	if len(r.PostForm["weekday"]) == 0 {
		errs["weekdays"] = "Pick at least one day."
	}
	var notes []string
	// Addresses need the keys from this same submission, so they come after.
	keysCfg := &config.Config{GoogleKey: config.Value("GOOGLE_MAPS_API_KEY", next), TomTomKey: config.Value("TOMTOM_API_KEY", next)}
	searchers := s.searchers(keysCfg)
	for _, a := range []struct{ name, key, title string }{{"home", "COMMUTE_HOME", "Home"}, {"work", "COMMUTE_WORK", "Work"}} {
		coords, label, note, err := resolveAddress(ctx, searchers, f(a.name+"_q"), f(a.name+"_coords"), f(a.name+"_label"),
			config.Value(a.key, saved), config.Value(a.key+"_LABEL", saved))
		if err != nil {
			errs[a.name] = err.Error()
			continue
		}
		if coords != config.Value(a.key, saved) && config.Value(a.key, saved) != "" {
			notes = append(notes, a.title+" changed: samples already stored were taken for the old address and are still part of the report.")
		}
		set(a.key, coords)
		set(a.key+"_LABEL", label)
		if note != "" {
			notes = append(notes, a.title+": "+note)
		}
	}

	cfg, err := config.LoadWith(next)
	if err != nil {
		var ke *config.KeyError
		if errors.As(err, &ke) && fieldOf[ke.Key] != "" {
			if _, dup := errs[fieldOf[ke.Key]]; !dup {
				errs[fieldOf[ke.Key]] = ke.Err.Error()
			}
		} else {
			errs["form"] = err.Error()
		}
	}
	if iss := next["OIDC_ISSUER"]; iss != "" {
		switch {
		case next["OIDC_CLIENT_ID"] == "":
			errs["oidc"] = "Add the client ID, or clear the issuer to turn single sign-on off."
		case next["OIDC_ALLOWED"] == "":
			errs["oidc"] = "List at least one allowed email, user name or group, or nobody can sign in."
		default:
			if _, err := s.oidcProvider(ctx, iss); err != nil {
				errs["oidc"] = "Couldn't load the issuer's discovery document: " + err.Error()
			}
		}
	}
	if len(errs) > 0 {
		v := view(next)
		v.Errors = errs
		// keep what was typed in a failed address box
		if errs["home"] != "" {
			v.Home.Query, v.Home.Coords, v.Home.Verified, v.Home.Error = f("home_q"), "", false, errs["home"]
		}
		if errs["work"] != "" {
			v.Work.Query, v.Work.Coords, v.Work.Verified, v.Work.Error = f("work_q"), "", false, errs["work"]
		}
		s.renderSettings(w, r, http.StatusUnprocessableEntity, v)
		return
	}

	// Store only what differs from env/default, so env stays the fallback.
	write := map[string]string{}
	for _, e := range config.Editable {
		v := strings.TrimSpace(next[e.Key])
		if v == config.Fallback(e.Key) {
			v = ""
		}
		write[e.Key] = v
	}
	if err := s.Store.SaveSettings(ctx, write); err != nil {
		slog.Error("save settings", "err", err)
		http.Error(w, "saving failed", http.StatusInternalServerError)
		return
	}
	s.Live.Set(cfg)
	slog.Info("settings saved via web UI")
	stored, _ := s.Store.Settings(ctx)
	v := view(stored)
	v.Saved, v.Notes = true, notes
	if err := cfg.Validate(); err != nil {
		v.Notes = append(v.Notes, "Route sampling stays paused: "+err.Error()+".")
	}
	s.renderSettings(w, r, http.StatusOK, v)
}

// resolveAddress turns what the address box submitted into what is stored.
// A suggestion picked from the list arrives with its coordinates; anything typed is looked up
// and rejected if no place matches. An unchanged address is kept as is.
func resolveAddress(ctx context.Context, ss []provider.Searcher, q, coords, label, cur, curLabel string) (string, string, string, error) {
	switch {
	case q == "":
		return "", "", "", nil // fall back to env/default
	case coords != "" && q == label:
		if _, _, ok := provider.ParseLatLon(coords); ok {
			return coords, label, "", nil
		}
	case q == cur || (q == curLabel && cur != ""):
		return cur, curLabel, "", nil
	}
	if _, _, ok := provider.ParseLatLon(q); ok {
		return q, "", "", nil
	}
	if len(ss) == 0 {
		return "", "", "", fmt.Errorf("can't check this address without an API key: add a TomTom or Google key, or enter coordinates as lat,lon")
	}
	ps, err := searchAll(ctx, ss, q, 1)
	if err != nil {
		return "", "", "", fmt.Errorf("couldn't look up the address: %v", err)
	}
	if len(ps) == 0 {
		return "", "", "", fmt.Errorf("no place found for %q: check the spelling or pick a suggestion", q)
	}
	return ps[0].Coords(), ps[0].Label, "matched " + ps[0].Label + " (" + ps[0].Coords() + ")", nil
}

// searchAll tries each searcher in turn until one returns results.
func searchAll(ctx context.Context, ss []provider.Searcher, q string, limit int) ([]provider.Place, error) {
	var lastErr error
	for _, s := range ss {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		ps, err := s.Search(cctx, q, limit)
		cancel()
		if err != nil {
			slog.Warn("address search", "provider", s.Name(), "err", err)
			lastErr = err
			continue
		}
		if len(ps) > 0 {
			return ps, nil
		}
		lastErr = nil
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return []provider.Place{}, nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len([]rune(q)) < 3 {
		writeJSON(w, http.StatusOK, map[string]any{"results": []provider.Place{}})
		return
	}
	ss := s.searchers(s.Live.Get())
	if len(ss) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"results": []provider.Place{}, "error": "Save a TomTom or Google API key first to search addresses."})
		return
	}
	ps, err := searchAll(r.Context(), ss, q, 6)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"results": []provider.Place{}, "error": "Search failed: " + err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": ps})
}

type testResult struct {
	Provider string  `json:"provider"`
	Minutes  float64 `json:"minutes,omitempty"`
	Km       float64 `json:"km,omitempty"`
	Error    string  `json:"error,omitempty"`
}

// testRoute asks every configured provider for one live home -> work route with the saved settings.
// Each call counts against that provider's daily cap.
func (s *Server) testRoute(w http.ResponseWriter, r *http.Request) {
	cfg := s.Live.Get()
	if err := cfg.Validate(); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"error": err.Error()})
		return
	}
	day := time.Now().In(cfg.Location).Format("2006-01-02")
	caps := map[string]int{"google": cfg.GoogleDailyCap, "tomtom": cfg.TomTomDailyCap}
	var out []testResult
	for _, p := range collector.Providers(cfg) {
		res := testResult{Provider: p.Name()}
		if err := s.Store.TakeCall(r.Context(), day, p.Name(), caps[p.Name()]); err != nil {
			if errors.Is(err, store.ErrCapReached) {
				res.Error = "daily cap reached"
			} else {
				res.Error = err.Error()
			}
			out = append(out, res)
			continue
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		rt, err := p.Route(ctx, provider.Request{Origin: cfg.Home, Destination: cfg.Work})
		cancel()
		if err != nil {
			res.Error = err.Error()
		} else {
			res.Minutes = math.Round(float64(rt.DurationS)/6) / 10
			res.Km, _ = strconv.ParseFloat(strconv.FormatFloat(float64(rt.DistanceM)/1000, 'f', 1, 64), 64)
		}
		out = append(out, res)
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": out})
}
