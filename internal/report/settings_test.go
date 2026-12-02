package report

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/config"
	"github.com/samumatic/commute-start-optimizer/internal/provider"
	"github.com/samumatic/commute-start-optimizer/internal/store"
)

type fakeSearch struct{}

func (fakeSearch) Name() string { return "fake" }
func (fakeSearch) Search(_ context.Context, q string, _ int) ([]provider.Place, error) {
	if strings.Contains(q, "Nowhere") {
		return nil, nil
	}
	return []provider.Place{{Label: "Resolved " + q, Lat: 52.4, Lon: 13.4}}, nil
}

func settingsServer(t *testing.T, password string) (*httptest.Server, *config.Live, *store.Store) {
	t.Helper()
	t.Setenv("COMMUTE_ADMIN_PASSWORD", password)
	t.Setenv("COMMUTE_HOME", "")
	t.Setenv("COMMUTE_WORK", "")
	t.Setenv("TOMTOM_API_KEY", "")
	t.Setenv("GOOGLE_MAPS_API_KEY", "")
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
	s := &Server{Live: live, Store: st, Searchers: func(*config.Config) []provider.Searcher { return []provider.Searcher{fakeSearch{}} }}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return srv, live, st
}

func do(t *testing.T, srv *httptest.Server, method, path, pw string, form url.Values) (int, string) {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, _ := http.NewRequest(method, srv.URL+path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if pw != "" {
		req.SetBasicAuth("admin", pw)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func baseForm() url.Values {
	return url.Values{
		"weekday": {"Mon", "Wed"}, "morning_from": {"06:00"}, "morning_to": {"08:00"},
		"evening_from": {"16:00"}, "evening_to": {"18:00"}, "step": {"15"}, "target": {"08:30"},
		"predict_at": {"03:00"}, "roadworks_at": {"04:00"}, "tz": {"Europe/Berlin"},
		"google_cap": {"150"}, "tomtom_cap": {"600"}, "radius": {"500"}, "roads": {"A1,A3"},
		"tomtom_key": {"secret-key-1234"},
	}
}

func TestSettingsAuth(t *testing.T) {
	srv, _, _ := settingsServer(t, "")
	if code, _ := do(t, srv, "GET", "/settings", "", nil); code != http.StatusForbidden {
		t.Fatalf("no password configured: %d", code)
	}
	srv, _, _ = settingsServer(t, "pw")
	if code, _ := do(t, srv, "GET", "/settings", "", nil); code != http.StatusUnauthorized {
		t.Fatalf("no credentials: %d", code)
	}
	if code, _ := do(t, srv, "GET", "/settings/search?q=abc", "", nil); code != http.StatusUnauthorized {
		t.Fatalf("search without credentials: %d", code)
	}
	if code, body := do(t, srv, "GET", "/settings", "pw", nil); code != 200 || !strings.Contains(body, `name="home_q"`) {
		t.Fatalf("with password: %d", code)
	}
	// cross-site form post is refused even with credentials
	req, _ := http.NewRequest("POST", srv.URL+"/settings", strings.NewReader(baseForm().Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.SetBasicAuth("admin", "pw")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site post: %d", resp.StatusCode)
	}
}

func TestSettingsSaveAndReload(t *testing.T) {
	srv, live, st := settingsServer(t, "pw")
	before := live.Get()
	f := baseForm()
	f.Set("home_q", "Picked Home")
	f.Set("home_label", "Picked Home")
	f.Set("home_coords", "52.500000,13.400000")
	f.Set("work_q", "Some Street 2, Town")
	code, body := do(t, srv, "POST", "/settings", "pw", f)
	if code != 200 || !strings.Contains(body, "Saved.") {
		t.Fatalf("save: %d %s", code, body)
	}
	cfg := live.Get()
	if cfg == before {
		t.Fatal("live config not swapped")
	}
	if cfg.Home != "52.500000,13.400000" || cfg.Work != "52.400000,13.400000" || cfg.WorkLabel != "Resolved Some Street 2, Town" {
		t.Fatalf("addresses: %q %q %q", cfg.Home, cfg.Work, cfg.WorkLabel)
	}
	if cfg.Step != 15*time.Minute || len(cfg.Weekdays) != 2 || cfg.TomTomKey != "secret-key-1234" {
		t.Fatalf("cfg: %+v", cfg)
	}
	if strings.Contains(body, "secret-key-1234") {
		t.Fatal("key echoed back into the page")
	}
	saved, _ := st.Settings(context.Background())
	if _, ok := saved["COMMUTE_PREDICT_AT"]; ok {
		t.Fatal("default value stored instead of falling back")
	}
	if saved["COMMUTE_STEP"] != "15m" {
		t.Fatalf("saved: %v", saved)
	}

	// blank key field keeps the key; unknown address is rejected and nothing changes
	f = baseForm()
	f.Del("tomtom_key")
	f.Set("home_q", "Picked Home")
	f.Set("work_q", "Nowhere 99")
	f.Set("step", "30")
	code, body = do(t, srv, "POST", "/settings", "pw", f)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "no place found") {
		t.Fatalf("bad address: %d", code)
	}
	if live.Get() != cfg {
		t.Fatal("config changed despite error")
	}

	f.Set("work_q", "Resolved Some Street 2, Town") // unchanged label: kept without lookup
	if code, _ = do(t, srv, "POST", "/settings", "pw", f); code != 200 {
		t.Fatalf("resave: %d", code)
	}
	if c := live.Get(); c.TomTomKey != "secret-key-1234" || c.Step != 30*time.Minute || c.Work != "52.400000,13.400000" {
		t.Fatalf("after resave: %+v", c)
	}

	// invalid window is reported on the field
	f.Set("evening_to", "15:00")
	if code, body = do(t, srv, "POST", "/settings", "pw", f); code != http.StatusUnprocessableEntity || !strings.Contains(body, "window end before start") {
		t.Fatalf("bad window: %d", code)
	}
}

func TestSettingsSearch(t *testing.T) {
	srv, _, _ := settingsServer(t, "pw")
	code, body := do(t, srv, "GET", "/settings/search?q=Main+St", "pw", nil)
	if code != 200 || !strings.Contains(body, `"label":"Resolved Main St"`) {
		t.Fatalf("%d %s", code, body)
	}
}
