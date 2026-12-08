package report

import (
	"context"
	"encoding/csv"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/samumatic/wannlos/internal/config"
	"github.com/samumatic/wannlos/internal/slots"
	"github.com/samumatic/wannlos/internal/store"
)

func TestRecommendRespectsTarget(t *testing.T) {
	mins := func(ms ...int) []int {
		out := make([]int, len(ms))
		for i, m := range ms {
			out[i] = m * 60
		}
		return out
	}
	// arrive by 08:30; drives of 40-60 minutes
	raw := map[string][]int{
		"07:00": mins(40, 42, 45, 44, 41, 43, 46, 40, 42, 44),
		"07:15": mins(40, 42, 45, 44, 41, 43, 46, 40, 42, 44),
		"07:30": mins(40, 42, 45, 44, 41, 43, 46, 40, 42, 70), // the slot itself is on time 9 of 10
		"07:45": mins(40, 42, 45, 44, 41, 43, 46, 40, 42, 44),
		"08:00": mins(40, 42, 45, 44, 41, 43, 46, 40, 42, 44), // fastest, but always late
	}
	c := Curve{Slots: []string{"07:00", "07:15", "07:30", "07:45", "08:00"}, Stats: map[string]Stat{}, Raw: raw}
	for s, v := range raw {
		c.Stats[s] = summarize(v)
	}
	c.Stats["08:00"] = Stat{N: 10, Median: 30, P90: 35} // pretend it's the quickest
	target, _ := slots.ParseClock("08:30")
	r, ok := Recommend(c, &target)
	if !ok || r.Slot != "07:30" || r.Pct() < 90 {
		t.Fatalf("pick: %+v", r)
	}
	if r.Sure == nil || r.Sure.Slot != "07:15" {
		t.Fatalf("sure: %+v", r.Sure)
	}
	if r.Trade == nil || r.Trade.Slot != "07:45" || r.Trade.GainMin != 15 || r.Trade.Pct() >= 90 || r.Trade.WhenLate <= 0 {
		t.Fatalf("trade: %+v", r.Trade)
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
	// Wed 2 Dec 2026, before the morning window: the next trips are today's
	now := func() time.Time { return time.Date(2026, 12, 2, 5, 0, 0, 0, cfg.Location) }
	live := config.NewLive(cfg)
	srv := httptest.NewServer((&Server{Live: live, Store: st, Now: now}).Handler())
	defer srv.Close()

	c := client(t)
	if code, loc := do(t, c, srv, "POST", "/register", url.Values{"username": {"admin"}, "password": {"correct horse"}, "password2": {"correct horse"}, "tz": {cfg.Location.String()}}); code != http.StatusSeeOther {
		t.Fatalf("register: %d %s", code, loc)
	}
	pub := *live.Get() // signing up saves the settings, which don't have the public report on
	pub.PublicReport = true
	live.Set(&pub)
	get := func(path string) string {
		t.Helper()
		code, body := do(t, c, srv, "GET", path, nil)
		for range 3 {
			if code != http.StatusMovedPermanently && code != http.StatusFound {
				break
			}
			code, body = do(t, c, srv, "GET", body, nil)
		}
		if code != 200 {
			t.Fatalf("%s: status %d: %s", path, code, body)
		}
		return body
	}
	if body := get("/"); !strings.Contains(body, "No commutes yet") {
		t.Fatal("no-commute empty state missing")
	}

	ctx := context.Background()
	me, _, err := st.UserByName(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	owner := me.ID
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
	if body := get("/"); !strings.Contains(body, "<h1>Today</h1>") || !strings.Contains(body, "not enough data") {
		t.Fatal("overview's empty state missing")
	}
	if body := get("/?commute=1"); !strings.Contains(body, "No recommendation yet") || !strings.Contains(body, "<h1>To work</h1>") {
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
	for _, want := range []string{"<h1>Today</h1>", "6 observed drives", "<b>07:00</b> Tuesday", "Football", `href="c/2"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("overview: missing %q", want)
		}
	}
	body = get("/?commute=1")
	for _, want := range []string{"Next trip · today, Wed 2 Dec", `<time class="next__time" datetime="2026-12-02T07:00:00`, `data-leave-at="2026-12-02T07:00:00`, "% of Wednesdays", "<svg", "Dec 2026", "Winter",
		"Provider prediction", "4 observed drives", `aria-current="page"><span class="side__name">Work</span>`, `href="c/2"`, `<base href="../">`, `fill="url(c/1#fill`,
		`<a href="c/1#trends" data-spy="trends">Trends</a>`, `<a href="roadworks">`, `data-sheet-open="account"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q", want)
		}
	}
	body = get("/?commute=2")
	for _, want := range []string{"<h1>Football</h1>", "2 observed drives", `datetime="2026-12-02T17:10:00`, `href="c/2#trends"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("football: missing %q", want)
		}
	}

	// visitors get the public summary: only commutes marked public, nothing private
	anon := client(t)
	if code, body := do(t, anon, srv, "GET", "/", nil); code != 200 || !strings.Contains(body, "Nothing shared yet") {
		t.Fatalf("new commutes start hidden: %d", code)
	}
	if err := st.SetPublic(ctx, owner, []int64{work.ID}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/", "/c/1"} {
		code, body := do(t, anon, srv, "GET", p, nil)
		if code != 200 {
			t.Fatalf("public %s: %d", p, code)
		}
		for _, want := range []string{"<h1>To work</h1>", "Public view", `name="robots" content="noindex`, `<span class="day__time">07:00</span>`, "% on time", "<svg", "Sign in"} {
			if !strings.Contains(body, want) {
				t.Fatalf("public %s: missing %q", p, want)
			}
		}
		for _, leak := range []string{"Home Street 1", "52.5", "13.4", "observed drives", "Arrive by", "last drive", "Google", "Football", "side__"} {
			if strings.Contains(body, leak) {
				t.Fatalf("public %s shows %q", p, leak)
			}
		}
	}
	for p, want := range map[string]string{"/c/2": "/", "/roadworks": "/"} {
		if code, loc := do(t, anon, srv, "GET", p, nil); code != http.StatusFound || loc != want {
			t.Fatalf("visitor %s: %d %s", p, code, loc)
		}
	}
	if body := get("/?public"); !strings.Contains(body, "this is what visitors see") || !strings.Contains(body, "End preview") {
		t.Fatal("admin preview of the public report")
	}
	if body := get("/c/1"); !strings.Contains(body, "Next trip") {
		t.Fatal("signed in, the report is the full one")
	}
	if code, body := do(t, anon, srv, "GET", "/robots.txt", nil); code != 200 || !strings.Contains(body, "Disallow: /") {
		t.Fatalf("robots.txt: %d %s", code, body)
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
	for _, name := range []string{"layout.tmpl", "page.tmpl", "settings.tmpl", "auth.tmpl", "commute.tmpl", "roadworks.tmpl", "setup.tmpl", "public.tmpl"} {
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

func TestDayCards(t *testing.T) {
	fast := []Recommendation{{Weekday: time.Monday, Slot: "06:30"}, {Weekday: time.Tuesday, Slot: "06:40"}}
	recs := []Recommendation{{Weekday: time.Monday, Slot: "07:20", ArrivalLimit: "08:30"}, {Weekday: time.Tuesday, Slot: "07:30", ArrivalLimit: "08:30"}}
	heat := &heatmap{Rows: []heatRow{{Name: "Mon", Cells: []heatCell{{Has: true}}}, {Name: "Tue", Cells: []heatCell{{Has: true}, {}}}}}
	v := &commuteView{Fast: fast, Recs: recs, Heat: heat, Next: &nextView{Day: "Tuesday"}}
	days := v.Days()
	if len(days) != 2 || days[0].Slot != "06:30" || days[1].Short() != "Tue" || len(days[1].Heat) != 2 {
		t.Fatalf("without a target the cards show the fastest starts and their heat rows: %+v", days)
	}
	if days[0].Next || !days[1].Next {
		t.Fatalf("next trip is on Tuesday: %+v", days)
	}
	v.Target = "08:30"
	if days := v.Days(); days[0].Slot != "07:20" || days[1].Slot != "07:30" {
		t.Fatalf("with a target the cards show the leave-by picks: %+v", days)
	}
	v.MonthRows = []MonthStat{{Month: "2026-11"}, {Month: "2026-12"}}
	if v.LastMonth().Month != "2026-12" || v.PrevMonth().Month != "2026-11" {
		t.Fatal("last and previous month")
	}
	v.MonthRows = v.MonthRows[1:]
	if v.PrevMonth() != nil {
		t.Fatal("no previous month with one month of data")
	}
}

// Near either end of a route a roadwork's junctions would name where the trip starts or ends.
func TestPublicWorksHideTheEnds(t *testing.T) {
	stop := func(from, to int, title string) rwStop {
		return rwStop{rwView: rwView{Roadwork: store.Roadwork{Road: "A7", Title: "A7 | " + title}, Status: "active"}, FromM: from, ToM: to, Placed: true}
	}
	tl := rwTimeline{lengthM: 50000, Stops: []rwStop{stop(2000, 4000, "Home - Elm"), stop(30000, 31000, "Elm - Hill"), stop(45000, 47000, "Hill - Work")}}
	got := publicWorks(tl)
	if len(got) != 3 || got[0].Section != "Near the start" || got[1].Section != "Elm – Hill" || got[2].Section != "Near the destination" {
		t.Fatalf("%+v", got)
	}
	tl.From = "Elm"
	if got := publicWorks(tl); got[1].Section != "On the way" {
		t.Fatalf("a junction named after the start town is hidden: %+v", got)
	}
	tl.From, tl.lengthM = "", 0
	if got := publicWorks(tl); got[1].Section != "On the way" {
		t.Fatalf("without a known route no junction is shown: %+v", got)
	}
}
