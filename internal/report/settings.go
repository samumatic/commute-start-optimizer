package report

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/samumatic/wannlos/internal/collector"
	"github.com/samumatic/wannlos/internal/config"
	"github.com/samumatic/wannlos/internal/provider"
	"github.com/samumatic/wannlos/internal/store"
)

func (s *Server) searchers(cfg *config.Config) []provider.Searcher {
	if s.Searchers != nil {
		return s.Searchers(cfg)
	}
	return collector.Searchers(cfg)
}

type keyView struct {
	Name, Title, Hint, Source, Help string
	Provider                        string // google | tomtom: offers the live check
	Set                             bool
}

type settingsView struct {
	shell
	Saved       bool
	Notes       []string
	Errors      map[string]string
	Google      keyView
	TomTom      keyView
	StepMin     int
	PredictAt   string
	RoadworksAt string
	TZ          string
	GoogleCap   string
	TomTomCap   string
	Radius      string
	Tiles       string

	OIDCIssuer   string
	OIDCClientID string
	OIDCSecret   keyView
	OIDCAllowed  string
	OIDCName     string
	CallbackURL  string
	PublicReport bool
	Shared       []sharedRoute // the owner's routes, each with whether visitors see it
	Owner        string        // whose commutes the public report shows, when that isn't you
	SignUp       bool

	Budgets []budgetView // projected requests per provider and weekday, all commutes together
	Step    int          // the saved sampling step, minutes, for the budget's note
	Status  settingsStatus
	Live    *config.Config // the settings in use, which the overview describes
}

// view renders effective raw values (saved over env over default).
func view(saved map[string]string) *settingsView {
	get := func(k string) string { return config.Value(k, saved) }
	v := &settingsView{Errors: map[string]string{}}
	key := func(name, title, k, help string) keyView {
		kv := keyView{Name: name, Title: title, Source: config.Source(k, saved), Help: help}
		if val := get(k); val != "" {
			kv.Set = true
			kv.Hint = "…" + val[max(0, len(val)-4):]
		}
		return kv
	}
	v.Google = key("google_key", "API key", "GOOGLE_MAPS_API_KEY", "Needs the Routes API; address search also the Geocoding API.")
	v.Google.Provider = "google"
	v.TomTom = key("tomtom_key", "API key", "TOMTOM_API_KEY", "Needs the Routing and Search APIs. Address search tries TomTom first.")
	v.TomTom.Provider = "tomtom"
	if d, err := time.ParseDuration(get("COMMUTE_STEP")); err == nil {
		v.StepMin = int(d / time.Minute)
	}
	v.PredictAt, v.RoadworksAt, v.TZ = get("COMMUTE_PREDICT_AT"), get("COMMUTE_ROADWORKS_AT"), get("COMMUTE_TZ")
	v.GoogleCap, v.TomTomCap = get("GOOGLE_DAILY_CAP"), get("TOMTOM_DAILY_CAP")
	v.Radius = get("ROADWORKS_RADIUS_M")
	v.Tiles = get("MAP_TILES")
	v.OIDCIssuer, v.OIDCClientID, v.OIDCAllowed, v.OIDCName = get("OIDC_ISSUER"), get("OIDC_CLIENT_ID"), get("OIDC_ALLOWED"), get("OIDC_NAME")
	v.PublicReport = get("PUBLIC_REPORT") == "on"
	v.SignUp = get("SIGNUP") == "on"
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
	v.shell = s.frame(r, "settings")
	v.CallbackURL = CallbackURL(r)
	cfg := s.Live.Get()
	v.Step = int(cfg.Step / time.Minute)
	all, err := s.Store.Commutes(r.Context()) // the caps are shared by everyone's commutes
	if err != nil {
		slog.Error("budget", "err", err)
	}
	v.Budgets = budgets(cfg, all)
	v.Status = s.settingsOverview(r.Context(), cfg, all, v.Budgets, s.now())
	v.Live = cfg
	if o, err := s.Store.Owner(r.Context()); err == nil {
		if u, _ := me(r); u.ID != o.ID {
			v.Owner = o.Name()
		}
		if cs, err := s.Store.CommutesOf(r.Context(), o.ID); err == nil {
			v.Shared = sharedRoutes(cs)
		}
	}
	render(w, settingsPage, code, v)
}

// sharedRoute is one of the owner's routes in Settings › Access: both directions of a pair share a switch.
type sharedRoute struct {
	Name string
	IDs  string // commute ids, comma separated: the switch's value
	Dirs string // "To work and Home"
	On   bool
}

func sharedRoutes(cs []store.Commute) []sharedRoute {
	var out []sharedRoute
	for _, row := range fold(cs) {
		sr := sharedRoute{Name: row.Name}
		var ids, names []string
		for _, c := range row.Trips {
			ids, names = append(ids, strconv.FormatInt(c.ID, 10)), append(names, c.Name)
			sr.On = sr.On || c.Public
		}
		sr.IDs, sr.Dirs = strings.Join(ids, ","), strings.Join(names, " and ")
		if len(row.Trips) == 1 {
			sr.Dirs = "One way"
		}
		out = append(out, sr)
	}
	return out
}

// SharedCount is how many of the owner's routes visitors see.
func (v *settingsView) SharedCount() int {
	n := 0
	for _, r := range v.Shared {
		if r.On {
			n++
		}
	}
	return n
}

// fieldOf maps a config key to the form field that shows its error.
var fieldOf = map[string]string{
	"COMMUTE_STEP": "step", "COMMUTE_PREDICT_AT": "predict_at",
	"COMMUTE_ROADWORKS_AT": "roadworks_at", "COMMUTE_TZ": "tz", "GOOGLE_DAILY_CAP": "google_cap",
	"TOMTOM_DAILY_CAP": "tomtom_cap", "ROADWORKS_RADIUS_M": "radius",
	"MAP_TILES": "tiles",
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
	set("COMMUTE_STEP", f("step")+"m")
	set("COMMUTE_PREDICT_AT", f("predict_at"))
	set("COMMUTE_ROADWORKS_AT", f("roadworks_at"))
	set("COMMUTE_TZ", f("tz"))
	set("GOOGLE_DAILY_CAP", f("google_cap"))
	set("TOMTOM_DAILY_CAP", f("tomtom_cap"))
	set("ROADWORKS_RADIUS_M", f("radius"))
	if v := f("tiles"); v != "" {
		set("MAP_TILES", v)
	} else {
		set("MAP_TILES", config.Fallback("MAP_TILES"))
	}
	set("OIDC_ISSUER", strings.TrimRight(f("oidc_issuer"), "/"))
	set("OIDC_CLIENT_ID", f("oidc_client_id"))
	set("OIDC_ALLOWED", f("oidc_allowed"))
	set("OIDC_NAME", f("oidc_name"))
	for field, key := range map[string]string{"public_report": "PUBLIC_REPORT", "signup": "SIGNUP"} {
		if r.PostFormValue(field) != "" {
			set(key, "on")
		} else {
			set(key, "off")
		}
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
	var notes []string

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
	prev := s.Live.Get()
	for prov, keys := range map[string][2]string{"google": {prev.GoogleKey, cfg.GoogleKey}, "tomtom": {prev.TomTomKey, cfg.TomTomKey}} {
		if keys[0] != keys[1] { // the last check was of the old key
			if err := s.Store.DeleteRun(ctx, "check:"+prov); err != nil {
				slog.Error("forget key check", "err", err)
			}
		}
	}
	if r.PostFormValue("public_list") != "" { // the form lists the owner's routes: save which ones visitors see
		if o, err := s.Store.Owner(ctx); err == nil {
			var ids []int64
			for _, v := range r.PostForm["public_c"] {
				for _, f := range strings.Split(v, ",") {
					if id, err := strconv.ParseInt(f, 10, 64); err == nil {
						ids = append(ids, id)
					}
				}
			}
			if err := s.Store.SetPublic(ctx, o.ID, ids); err != nil {
				slog.Error("save public commutes", "err", err)
				http.Error(w, "saving failed", http.StatusInternalServerError)
				return
			}
		}
	}
	s.Live.Set(cfg)
	slog.Info("settings saved via web UI")
	stored, _ := s.Store.Settings(ctx)
	v := view(stored)
	v.Saved, v.Notes = true, notes
	if err := cfg.Validate(); err != nil {
		v.Notes = append(v.Notes, "Route sampling stays paused: "+err.Error()+".")
	} else if cs, _ := s.Store.CommutesOf(ctx, uid(r)); len(collector.Active(cs)) == 0 {
		v.Notes = append(v.Notes, "Next: add a commute, so there is something to sample.")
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
