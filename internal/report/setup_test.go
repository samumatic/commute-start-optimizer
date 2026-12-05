package report

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/config"
	"github.com/samumatic/commute-start-optimizer/internal/geo"
	"github.com/samumatic/commute-start-optimizer/internal/provider"
	"github.com/samumatic/commute-start-optimizer/internal/store"
)

// fakeProv answers routes and searches like a provider; the key "bad" is refused.
type fakeProv struct{ name, key string }

func (f fakeProv) Name() string { return f.name }
func (f fakeProv) Route(context.Context, provider.Request) (*provider.Result, error) {
	if f.key == "bad" {
		return nil, errors.New(`HTTP 403: {"error":{"message":"API key not valid"}}`)
	}
	return &provider.Result{DurationS: 300, DistanceM: 1500}, nil
}
func (f fakeProv) Search(_ context.Context, q string, _ int) ([]provider.Place, error) {
	if f.key == "bad" {
		return nil, errors.New("HTTP 403: denied")
	}
	// a different spot per query, so start and destination differ
	return []provider.Place{{Label: "Resolved " + q, Lat: 50.5 + float64(len(q)%10)/10, Lon: 7.2}}, nil
}

func fakes(cfg *config.Config) []fakeProv {
	var out []fakeProv
	if cfg.TomTomKey != "" {
		out = append(out, fakeProv{"tomtom", cfg.TomTomKey})
	}
	if cfg.GoogleKey != "" {
		out = append(out, fakeProv{"google", cfg.GoogleKey})
	}
	return out
}

func setupServer(t *testing.T) (*httptest.Server, *config.Live, *store.Store) {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	live := config.NewLive(cfg)
	s := &Server{Live: live, Store: st,
		Providers: func(c *config.Config) []provider.Provider {
			var ps []provider.Provider
			for _, f := range fakes(c) {
				ps = append(ps, f)
			}
			return ps
		},
		Searchers: func(c *config.Config) []provider.Searcher {
			var ss []provider.Searcher
			for _, f := range fakes(c) {
				ss = append(ss, f)
			}
			return ss
		},
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return srv, live, st
}

// The first-run guide: key before addresses, a refused key is not saved, then the commute.
func TestSetupFlow(t *testing.T) {
	srv, live, _ := setupServer(t)
	c := client(t)
	register(t, c, srv)
	if code, body := do(t, c, srv, "GET", "/setup", nil); code != 200 || !strings.Contains(body, "Connect a traffic data source") || !strings.Contains(body, "Welcome, Sam Admin") {
		t.Fatalf("key step: %d", code)
	}
	if code, body := do(t, c, srv, "POST", "/setup", url.Values{"provider": {"tomtom"}, "key": {"bad"}}); code != 422 || !strings.Contains(body, "refused the key") {
		t.Fatalf("bad key: %d %s", code, body)
	}
	if live.Get().TomTomKey != "" {
		t.Fatal("refused key was saved")
	}
	if code, loc := do(t, c, srv, "POST", "/setup", url.Values{"provider": {"tomtom"}, "key": {"good-key-1234"}}); code != 303 || loc != "/setup" {
		t.Fatalf("good key: %d %s", code, loc)
	}
	if live.Get().TomTomKey != "good-key-1234" {
		t.Fatal("key not applied")
	}
	if code, body := do(t, c, srv, "GET", "/setup", nil); code != 200 || !strings.Contains(body, "Add your first commute") || !strings.Contains(body, "TomTom key …1234 works") {
		t.Fatalf("route step: %d", code)
	}
	// Address search works now, so the guide's last step is the first commute, then back to the guide.
	if _, body := do(t, c, srv, "GET", "/commute?guide=1", nil); !strings.Contains(body, "Last setup step") || strings.Contains(body, "Add an API key first") {
		t.Fatal("commute form from the guide")
	}
	f := commuteValues()
	f.Set("guide", "1")
	if code, loc := do(t, c, srv, "POST", "/commute", f); code != 303 || loc != "/setup#done" {
		t.Fatalf("commute from setup: %d %s", code, loc)
	}
	if code, body := do(t, c, srv, "GET", "/setup", nil); code != 200 || !strings.Contains(body, "Sampling has started") {
		t.Fatalf("done step: %d", code)
	}
	// later sign-ins go straight to the report
	other := client(t)
	if code, loc := do(t, other, srv, "POST", "/login", url.Values{"username": {"admin"}, "password": {"correct horse"}}); code != 303 || loc != "/" {
		t.Fatalf("login after setup: %d %s", code, loc)
	}
}

func TestKeyCheck(t *testing.T) {
	srv, _, _ := setupServer(t)
	c := client(t)
	if code, _ := do(t, c, srv, "POST", "/settings/keycheck", url.Values{"provider": {"tomtom"}, "key": {"x"}}); code != http.StatusUnauthorized {
		t.Fatalf("anonymous check: %d", code)
	}
	register(t, c, srv)
	check := func(prov, key string) keyCheck {
		t.Helper()
		_, body := do(t, c, srv, "POST", "/settings/keycheck", url.Values{"provider": {prov}, "key": {key}})
		var kc keyCheck
		if err := json.Unmarshal([]byte(body), &kc); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		return kc
	}
	if kc := check("google", "fine"); !kc.OK || kc.Summary != "The key works." || len(kc.Parts) != 2 {
		t.Fatalf("good key: %+v", kc)
	}
	if kc := check("tomtom", "bad"); kc.OK || !strings.Contains(kc.Summary, "refused the key") {
		t.Fatalf("bad key: %+v", kc)
	}
	if kc := check("tomtom", ""); kc.OK || kc.Summary != "Paste a key first." {
		t.Fatalf("no key: %+v", kc)
	}
}

func TestFriendlyErrors(t *testing.T) {
	for _, c := range []struct{ prov, part, err, want string }{
		{"google", "route", `HTTP 403: {"error":{"status":"PERMISSION_DENIED","message":"Routes API has not been used in project 1"}}`, "Routes API isn't enabled"},
		{"google", "search", `geocode: REQUEST_DENIED`, "refused the key"},
		{"tomtom", "route", "HTTP 429: slow down", "rate limiting"},
		{"tomtom", "route", "request failed: dial tcp: no such host", "couldn't reach the provider (dial tcp: no such host)"},
	} {
		if got := friendly(c.prov, c.part, errors.New(c.err)); !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.err, got, c.want)
		}
	}
}

func TestDisplayNameAndRoadworksPage(t *testing.T) {
	srv, _, st := setupServer(t)
	c := client(t)
	register(t, c, srv)
	f := url.Values{"action": {"profile"}, "display_name": {"Robin Example"}, "time_format": {"auto"}, "units": {"metric"}}
	if code, _ := do(t, c, srv, "POST", "/profile", f); code != http.StatusSeeOther {
		t.Fatalf("save: %d", code)
	}
	if _, body := do(t, c, srv, "GET", "/roadworks", nil); !strings.Contains(body, "<b>Robin Example</b>") || !strings.Contains(body, ">RE<") {
		t.Fatal("display name not shown")
	}
	if _, body := do(t, c, srv, "GET", "/roadworks", nil); !strings.Contains(body, "No route known yet") {
		t.Fatal("empty roadworks state")
	}
	now := time.Now()
	ctx := context.Background()
	raw := `{"future":false,"isBlocked":"false","impact":{"symbols":["ARROW_DOWN","ARROW_DOWN","SEPARATE","CLOSED","ARROW_UP"]},
	 "description":["Beginn: 01.11.26 um 08:00 Uhr","Ende: 30.06.29 um 18:00 Uhr","","A43: Northtown -> Southtown, zwischen X und Y","",
	 "Länge: 2.5 km | Max. 60 km/h | Maximale Durchfahrtsbreite: 3.25 m","","Lane closed"],
	 "geometry":{"type":"LineString","coordinates":[[13.4,52.4],[13.4,52.42]]}}`
	// The first sweep ran days ago: what it found is not new, rw1 and rw2 are.
	if err := st.UpsertRoadwork(ctx, store.Roadwork{Identifier: "rw0", Road: "A1", Title: "old", LastSeen: now.Add(-72 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertRoadwork(ctx, store.Roadwork{Identifier: "rw1", Road: "A43", Title: "A43 | Northtown - Southtown",
		Subtitle: "Northtown -> Southtown", Lat: 52.4, Lon: 13.4, DistanceM: 0, LastSeen: now, Raw: []byte(raw)}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertRoadwork(ctx, store.Roadwork{Identifier: "rw2", Road: "A43", Title: "A43 | Southtown - Northtown",
		Subtitle: "Southtown -> Northtown", Lat: 52.4, Lon: 13.4, DistanceM: 120, LastSeen: now}); err != nil {
		t.Fatal(err)
	}
	id, err := st.SaveCommute(ctx, store.Commute{UserID: 1, Name: "Morning run", Origin: "52.39,13.4", Destination: "52.5,13.4",
		Weekdays: []time.Weekday{time.Monday}, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetRoadworkRoutes(ctx, "rw1", map[int64]float64{id: 2200}); err != nil {
		t.Fatal(err)
	}
	// the route as sampled, 120 m east of rw2
	line := geo.Encode([]geo.Point{{Lat: 52.39, Lon: 13.40177}, {Lat: 52.5, Lon: 13.40177}})
	if err := st.InsertSample(ctx, store.Sample{FetchedAt: now, DepartureAt: now, LocalDate: now.Format("2006-01-02"), Slot: "07:00",
		Kind: "observed", Provider: "tomtom", CommuteID: id, Origin: "52.39,13.4", Destination: "52.5,13.4", DurationS: 600, Polyline: line}); err != nil {
		t.Fatal(err)
	}
	code, body := do(t, c, srv, "GET", "/roadworks", nil)
	for _, want := range []string{"Northtown – Southtown", `class="rw-stop" data-id="rw1"`, "km\u00a01", "<li>Lane closed</li>", "2.5 km", "2 &#43; 1 lanes, 1 lane closed",
		"3.25 m", "60 km/h", "30 Jun 2029", "Morning run", "1 nearby, not on your route", "m from route", `aria-current="page">`, "1 new", `id="rw-data"`} {
		if code != 200 || !strings.Contains(body, want) {
			t.Fatalf("roadworks page lacks %q (%d)", want, code)
		}
	}
	// the nav badge shows on every page, the report no longer carries the list
	_, loc := do(t, c, srv, "GET", "/", nil) // one route: its report
	if _, body := do(t, c, srv, "GET", loc, nil); !strings.HasPrefix(loc, "/c/") || !strings.Contains(body, "1 new") || strings.Contains(body, "Lane closed") ||
		!strings.Contains(body, "Roadworks on this trip") || !strings.Contains(body, "1 active now") {
		t.Fatal("report page roadworks")
	}
}

// The Settings overview: what each provider and job last did, without opening a tab.
func TestSettingsOverview(t *testing.T) {
	srv, _, st := setupServer(t)
	c := client(t)
	register(t, c, srv)
	if code, _ := do(t, c, srv, "POST", "/settings", baseForm()); code != 200 {
		t.Fatalf("save: %d", code)
	}
	_, body := do(t, c, srv, "GET", "/settings", nil)
	for _, want := range []string{`href="#overview"`, "No key", "Not used yet", "Not run yet", "no active commute", `class="tabdot"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("fresh overview lacks %q", want)
		}
	}

	// checking the saved key is remembered; checking a pasted one is not. Both count as a call.
	do(t, c, srv, "POST", "/settings/keycheck", url.Values{"provider": {"tomtom"}, "key": {"bad"}})
	if runs, _ := st.Runs(context.Background()); len(runs) != 0 {
		t.Fatalf("pasted key recorded: %v", runs)
	}
	do(t, c, srv, "POST", "/settings/keycheck", url.Values{"provider": {"tomtom"}})
	_, body = do(t, c, srv, "GET", "/settings", nil)
	if !strings.Contains(body, "Works</span>") || !strings.Contains(body, "checked ") || !strings.Contains(body, "<b>2</b> of 600 calls today") {
		t.Fatal("key check not shown")
	}

	// replacing the key forgets the check of the old one
	f := baseForm()
	f.Set("tomtom_key", "another-key-5678")
	if code, _ := do(t, c, srv, "POST", "/settings", f); code != 200 {
		t.Fatalf("resave: %d", code)
	}
	if runs, _ := st.Runs(context.Background()); len(runs) != 0 {
		t.Fatalf("old check kept: %v", runs)
	}

	// a newer failed sample wins over the check; a failed roadworks sweep is named
	ctx := context.Background()
	now := time.Now()
	if err := st.InsertSample(ctx, store.Sample{FetchedAt: now.Add(time.Minute), DepartureAt: now, LocalDate: "2026-12-07", Slot: "05:00",
		Kind: "observed", Provider: "tomtom", Error: "HTTP 429: slow down"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRun(ctx, "roadworks", store.Run{At: now, Detail: "couldn't load the list of Autobahns: timeout"}); err != nil {
		t.Fatal(err)
	}
	_, body = do(t, c, srv, "GET", "/settings", nil)
	if !strings.Contains(body, "Failing</span>") || !strings.Contains(body, "HTTP 429: slow down") || !strings.Contains(body, "Failed ") || !strings.Contains(body, "timeout") {
		t.Fatal("failures not shown")
	}
}
