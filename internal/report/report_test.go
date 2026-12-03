package report

import (
	"context"
	"encoding/csv"
	"io"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/config"
	"github.com/samumatic/commute-start-optimizer/internal/slots"
	"github.com/samumatic/commute-start-optimizer/internal/store"
)

func TestRecommendRespectsTarget(t *testing.T) {
	c := Curve{Slots: []string{"07:00", "07:30", "08:00"}, Stats: map[string]Stat{
		"07:00": {N: 3, Median: 70, P90: 80},
		"07:30": {N: 3, Median: 50, P90: 58}, // 07:30 + 58 = 08:28, fits
		"08:00": {N: 3, Median: 45, P90: 50}, // fastest but 08:00 + 50 = 08:50 > 08:30
	}}
	target, _ := slots.ParseClock("08:30")
	r, ok := Recommend(c, &target)
	if !ok || r.Slot != "07:30" || r.Worst != 70 {
		t.Fatalf("got %+v", r)
	}
	r, _ = Recommend(c, nil) // no target: fastest wins
	if r.Slot != "08:00" {
		t.Fatalf("got %+v", r)
	}
}

func TestSummarizeAndSeasons(t *testing.T) {
	s := summarize([]int{600, 1200, 1800, 2400, 3000})
	if s.Median != 30 || s.Mean != 30 || s.N != 5 {
		t.Fatalf("got %+v", s)
	}
	for m, want := range map[string]string{"2026-01-15": "Winter", "2026-12-01": "Winter", "2026-07-01": "Summer", "2026-10-01": "Autumn"} {
		if got := Season(m); got != want {
			t.Fatalf("%s: got %s", m, got)
		}
	}
}

func TestIndexRenders(t *testing.T) {
	cfg, err := config.LoadWith(map[string]string{"PUBLIC_REPORT": "on"})
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := httptest.NewServer((&Server{Live: config.NewLive(cfg), Store: st}).Handler())
	defer srv.Close()

	get := func(path string) string {
		resp, err := srv.Client().Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("status %d: %s", resp.StatusCode, b)
		}
		return string(b)
	}
	if body := get("/"); !strings.Contains(body, "No commutes yet") {
		t.Fatal("no-commute empty state missing")
	}

	ctx := context.Background()
	owner, err := st.CreateUser(ctx, store.User{Username: "admin"}, "x", true)
	if err != nil {
		t.Fatal(err)
	}
	days, _ := slots.ParseWeekdays("Mon,Tue,Wed,Thu,Fri")
	morning, _ := slots.ParseWindow("06:00-09:00")
	evening, _ := slots.ParseWindow("16:00-18:00")
	target, _ := slots.ParseClock("08:30")
	work := store.Commute{UserID: owner, Name: "To work", Origin: "52.5,13.4", OriginLabel: "Home Street 1", Destination: "48.1,11.6",
		Weekdays: days, Window: morning, Target: target, HasTarget: true, Enabled: true}
	ball := store.Commute{UserID: owner, Name: "Football", Origin: "52.5,13.4", Destination: "51.5,7.1", Weekdays: days, Window: evening, Enabled: true}
	for _, c := range []*store.Commute{&work, &ball} {
		if c.ID, err = st.SaveCommute(ctx, *c); err != nil {
			t.Fatal(err)
		}
	}
	if body := get("/"); !strings.Contains(body, "<h1>All commutes</h1>") || !strings.Contains(body, "not enough data") {
		t.Fatal("overview's empty state missing")
	}
	if body := get("/?commute=1"); !strings.Contains(body, "Not enough observed data") || !strings.Contains(body, "<h1>To work</h1>") {
		t.Fatal("first commute's empty state missing")
	}

	loc := cfg.Location
	for _, day := range []int{1, 2} { // Tue 1 Dec, Wed 2 Dec 2026
		for i, slot := range []string{"07:00", "07:30", "17:10"} {
			dep, _ := time.ParseInLocation("2006-01-02 15:04", "2026-12-0"+string(rune('0'+day))+" "+slot, loc)
			c := work
			if slot == "17:10" {
				c = ball
			}
			for _, kind := range []string{"observed", "predicted"} {
				if err := st.InsertSample(ctx, store.Sample{FetchedAt: dep, DepartureAt: dep, LocalDate: dep.Format("2006-01-02"),
					Weekday: dep.Weekday(), Slot: slot, Kind: kind, Provider: "google", CommuteID: c.ID, Origin: c.Origin,
					Destination: c.Destination, DurationS: 3600 + i*300 + day*60}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	body := get("/")
	for _, want := range []string{"<h1>All commutes</h1>", "6 observed drives", "<b>07:00</b> Tuesday", "Football"} {
		if !strings.Contains(body, want) {
			t.Fatalf("overview: missing %q", want)
		}
	}
	body = get("/?commute=1")
	for _, want := range []string{`<div class="stat__value">07:00</div>`, `<div class="stat__value">Tuesday</div>`, "<svg", "2026-12", "Winter",
		"Provider prediction", "4 observed drives", `aria-current="true">To work`, `href="?commute=2"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q", want)
		}
	}
	if strings.Contains(body, "Home Street 1") {
		t.Fatal("address shown on the public report to a signed-out visitor")
	}
	body = get("/?commute=2")
	for _, want := range []string{"<h1>Football</h1>", "2 observed drives", `<div class="stat__value">17:10</div>`, `href="./?commute=2#trends"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("football: missing %q", want)
		}
	}

	// the data export is the owner's alone, even with a public report
	resp, err := client(t).Get(srv.URL + "/profile/export.csv")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 303 {
		t.Fatalf("anonymous export: %d", resp.StatusCode)
	}
	var b strings.Builder
	cw := csv.NewWriter(&b)
	if err := st.ExportRows(ctx, owner, cw.Write); err != nil {
		t.Fatal(err)
	}
	cw.Flush()
	if lines := strings.Count(b.String(), "\n"); lines != 13 || !strings.Contains(b.String(), ",1,To work,google,") {
		t.Fatalf("csv %d lines:\n%s", lines, b.String())
	}
}

// Every icon a template asks for must be in icons.go, or it renders as an empty box.
func TestTemplateIconsExist(t *testing.T) {
	re := regexp.MustCompile(`icon "([a-z0-9-]+)"`)
	for _, name := range []string{"layout.tmpl", "page.tmpl", "settings.tmpl", "auth.tmpl", "commutes.tmpl", "commute.tmpl"} {
		b, err := tmplFS.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			if _, ok := tablerPaths[m[1]]; !ok {
				t.Errorf("%s: icon %q missing from icons.go", name, m[1])
			}
		}
	}
	if !strings.Contains(string(emptyState("a", "b")), "<path") {
		t.Error("empty state icon missing")
	}
}

func TestStaticFiles(t *testing.T) {
	srv := httptest.NewServer(staticFiles())
	defer srv.Close()
	for path, want := range map[string]int{"/static/app.css": 200, "/static/tokens.css": 200, "/static/geist.woff2": 200, "/static/": 404, "/static/nope.css": 404} {
		resp, err := srv.Client().Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", path, resp.StatusCode, want)
		}
	}
}
