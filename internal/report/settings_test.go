package report

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samumatic/wannlos/internal/config"
	"github.com/samumatic/wannlos/internal/provider"
	"github.com/samumatic/wannlos/internal/store"
)

type fakeSearch struct{}

func (fakeSearch) Name() string { return "fake" }
func (fakeSearch) Search(_ context.Context, q string, _ int) ([]provider.Place, error) {
	if strings.Contains(q, "Nowhere") {
		return nil, nil
	}
	return []provider.Place{{Label: "Resolved " + q, Lat: 52.4, Lon: 13.4}}, nil
}

func settingsServer(t *testing.T) (*httptest.Server, *config.Live, *store.Store) {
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
	s := &Server{Live: live, Store: st, Searchers: func(*config.Config) []provider.Searcher { return []provider.Searcher{fakeSearch{}} }}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return srv, live, st
}

// client keeps cookies and does not follow redirects.
func client(t *testing.T) *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func do(t *testing.T, c *http.Client, srv *httptest.Server, method, path string, form url.Values) (int, string) {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, _ := http.NewRequest(method, srv.URL+path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if loc := resp.Header.Get("Location"); loc != "" {
		return resp.StatusCode, loc
	}
	return resp.StatusCode, string(b)
}

func register(t *testing.T, c *http.Client, srv *httptest.Server) {
	t.Helper()
	code, loc := do(t, c, srv, "POST", "/register", url.Values{"name": {"Sam Admin"}, "username": {"admin"}, "password": {"correct horse"}, "password2": {"correct horse"},
		"tz": {"Europe/Berlin"}}) // what the sign-up page reads from the browser
	if code != http.StatusSeeOther || loc != "/setup" {
		t.Fatalf("register: %d %s", code, loc)
	}
}

func TestRegisterTakesBrowserTimeZone(t *testing.T) {
	for _, tc := range []struct{ sent, want string }{{"America/New_York", "America/New_York"}, {"Not/AZone", "UTC"}, {"", "UTC"}} {
		srv, live, _ := settingsServer(t)
		c := client(t)
		do(t, c, srv, "POST", "/register", url.Values{"username": {"admin"}, "password": {"correct horse"}, "password2": {"correct horse"}, "tz": {tc.sent}})
		if got := live.Get().Location.String(); got != tc.want {
			t.Fatalf("sent %q: zone %s, want %s", tc.sent, got, tc.want)
		}
	}
}

func baseForm() url.Values {
	return url.Values{
		"step": {"15"}, "predict_at": {"03:00"}, "roadworks_at": {"04:00"}, "tz": {"Europe/Berlin"},
		"google_cap": {"150"}, "tomtom_cap": {"600"}, "radius": {"500"},
		"tomtom_key": {"secret-key-1234"},
	}
}

func TestAccountFlow(t *testing.T) {
	srv, _, _ := settingsServer(t)
	c := client(t)
	if code, loc := do(t, c, srv, "GET", "/settings", nil); code != http.StatusSeeOther || loc != "/register" {
		t.Fatalf("first start: %d %s", code, loc)
	}
	if code, _ := do(t, c, srv, "GET", "/settings/search?q=abc", nil); code != http.StatusUnauthorized {
		t.Fatalf("search without session: %d", code)
	}
	if code, body := do(t, c, srv, "POST", "/register", url.Values{"username": {"admin"}, "password": {"short"}, "password2": {"short"}}); code != 422 || !strings.Contains(body, "at least 8") {
		t.Fatalf("short password: %d", code)
	}
	if code, body := do(t, c, srv, "POST", "/register", url.Values{"username": {"admin"}, "password": {"correct horse"}, "password2": {"correct hrose"}}); code != 422 || !strings.Contains(body, "don&#39;t match") {
		t.Fatalf("typo in the repeat: %d", code)
	}
	register(t, c, srv)
	if code, body := do(t, c, srv, "GET", "/settings", nil); code != 200 || !strings.Contains(body, `name="tomtom_key"`) || !strings.Contains(body, "<b>Sam Admin</b>") || !strings.Contains(body, ">SA<") {
		t.Fatalf("after register: %d", code)
	}

	// a second registration is impossible
	other := client(t)
	if code, loc := do(t, other, srv, "POST", "/register", url.Values{"username": {"x"}, "password": {"12345678"}, "password2": {"12345678"}}); code != http.StatusSeeOther || loc != "/login" {
		t.Fatalf("second register: %d %s", code, loc)
	}
	if code, loc := do(t, other, srv, "GET", "/settings", nil); code != http.StatusSeeOther || loc != "/login" {
		t.Fatalf("other client: %d %s", code, loc)
	}
	if code, _ := do(t, other, srv, "POST", "/login", url.Values{"username": {"admin"}, "password": {"wrong one"}}); code != http.StatusUnauthorized {
		t.Fatalf("wrong password: %d", code)
	}
	if code, loc := do(t, other, srv, "POST", "/login", url.Values{"username": {"Admin"}, "password": {"correct horse"}}); code != http.StatusSeeOther || loc != "/setup" {
		t.Fatalf("login: %d %s", code, loc)
	}
	if code, _ := do(t, other, srv, "GET", "/settings", nil); code != 200 {
		t.Fatalf("after login: %d", code)
	}
	do(t, other, srv, "POST", "/logout", url.Values{})
	if code, _ := do(t, other, srv, "GET", "/settings", nil); code != http.StatusSeeOther {
		t.Fatalf("after logout: %d", code)
	}

	// cross-site form post is refused even with a session
	req, _ := http.NewRequest("POST", srv.URL+"/settings", strings.NewReader(baseForm().Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site post: %d", resp.StatusCode)
	}
}

func TestSettingsSaveAndReload(t *testing.T) {
	srv, live, st := settingsServer(t)
	c := client(t)
	register(t, c, srv)
	before := live.Get()
	code, body := do(t, c, srv, "POST", "/settings", baseForm())
	if code != 200 || !strings.Contains(body, "Saved.") || !strings.Contains(body, "Next: add a commute") {
		t.Fatalf("save: %d %s", code, body)
	}
	cfg := live.Get()
	if cfg == before {
		t.Fatal("live config not swapped")
	}
	if cfg.Step != 15*time.Minute || cfg.TomTomKey != "secret-key-1234" {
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

	// blank key field keeps the key; a bad value is reported on its field and nothing changes
	f := baseForm()
	f.Del("tomtom_key")
	f.Set("step", "30")
	f.Set("tz", "Mars/Olympus")
	code, body = do(t, c, srv, "POST", "/settings", f)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "unknown time zone") {
		t.Fatalf("bad tz: %d", code)
	}
	if live.Get() != cfg {
		t.Fatal("config changed despite error")
	}
	f.Set("tz", "Europe/Berlin")
	if code, _ = do(t, c, srv, "POST", "/settings", f); code != 200 {
		t.Fatalf("resave: %d", code)
	}
	if c := live.Get(); c.TomTomKey != "secret-key-1234" || c.Step != 30*time.Minute {
		t.Fatalf("after resave: %+v", c)
	}
}

func TestSettingsSearch(t *testing.T) {
	srv, _, _ := settingsServer(t)
	c := client(t)
	register(t, c, srv)
	code, body := do(t, c, srv, "GET", "/settings/search?q=Main+St", nil)
	if code != 200 || !strings.Contains(body, `"label":"Resolved Main St"`) {
		t.Fatalf("%d %s", code, body)
	}
}

func TestReportGate(t *testing.T) {
	srv, live, _ := settingsServer(t)
	anon := client(t)
	for _, p := range []string{"/", "/roadworks"} {
		if code, loc := do(t, anon, srv, "GET", p, nil); code != http.StatusSeeOther || loc != "/register" {
			t.Fatalf("%s before account: %d %s", p, code, loc)
		}
	}
	c := client(t)
	register(t, c, srv)
	if code, loc := do(t, anon, srv, "GET", "/", nil); code != http.StatusSeeOther || loc != "/login" {
		t.Fatalf("anon report: %d %s", code, loc)
	}
	if code, _ := do(t, c, srv, "GET", "/", nil); code != 200 {
		t.Fatalf("signed-in report: %d", code)
	}
	if code, _ := do(t, anon, srv, "GET", "/healthz", nil); code != 200 {
		t.Fatalf("healthz: %d", code)
	}

	// public toggle opens report and roadworks, not settings
	f := baseForm()
	f.Set("public_report", "1")
	if code, _ := do(t, c, srv, "POST", "/settings", f); code != 200 || !live.Get().PublicReport {
		t.Fatalf("toggle on: %d", code)
	}
	if code, _ := do(t, anon, srv, "GET", "/", nil); code != 200 {
		t.Fatalf("public report: %d", code)
	}
	if code, loc := do(t, anon, srv, "GET", "/roadworks", nil); code != http.StatusFound || loc != "/" {
		t.Fatalf("visitors don't get the roadworks map: %d %s", code, loc)
	}
	if code, _ := do(t, anon, srv, "GET", "/settings", nil); code != http.StatusSeeOther {
		t.Fatalf("settings stayed open: %d", code)
	}
	f.Del("public_report")
	f.Del("tomtom_key")
	if code, _ := do(t, c, srv, "POST", "/settings", f); code != 200 || live.Get().PublicReport {
		t.Fatalf("toggle off: %d", code)
	}
	if code, _ := do(t, anon, srv, "GET", "/", nil); code != http.StatusSeeOther {
		t.Fatalf("report still public: %d", code)
	}
}
