package report

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/collector"
)

func commuteValues() url.Values {
	return url.Values{
		"name": {"To work"}, "origin_q": {"Picked Home"}, "origin_label": {"Picked Home"}, "origin_coords": {"52.500000,13.400000"},
		"dest_q": {"Some Street 2, Town"}, "weekday": {"Mon", "Wed"}, "from": {"06:00"}, "to": {"08:00"},
		"target": {"08:30"}, "provider": {""}, "enabled": {"1"},
	}
}

func TestCommuteFlow(t *testing.T) {
	srv, _, st := settingsServer(t)
	ctx := context.Background()
	anon := client(t)
	c := client(t)
	register(t, c, srv)
	if code, loc := do(t, anon, srv, "GET", "/c/1", nil); code != http.StatusSeeOther || loc != "/login" {
		t.Fatalf("anon report: %d %s", code, loc)
	}
	if code, loc := do(t, c, srv, "GET", "/commutes", nil); code != http.StatusMovedPermanently || loc != "/" {
		t.Fatalf("retired list: %d %s", code, loc)
	}
	if code, _ := do(t, anon, srv, "POST", "/commute", commuteValues()); code != http.StatusUnauthorized {
		t.Fatalf("anon save: %d", code)
	}

	// no key yet: the form says so before anyone types an address
	code, body := do(t, c, srv, "GET", "/", nil)
	if code != 200 || !strings.Contains(body, "No commutes yet") || !strings.Contains(body, "Sampling paused: no traffic data key.") {
		t.Fatalf("empty list: %d", code)
	}
	if _, body := do(t, c, srv, "GET", "/commute", nil); !strings.Contains(body, "Sampling paused: no traffic data key.") || !strings.Contains(body, `value="Mon" checked`) {
		t.Fatal("new form: key hint or default days missing")
	}
	if code, _ := do(t, c, srv, "POST", "/settings", baseForm()); code != 200 { // sets a TomTom key
		t.Fatalf("settings: %d", code)
	}

	// validation: every problem is reported, nothing is stored
	bad := commuteValues()
	bad.Set("name", "")
	bad.Del("weekday")
	bad.Set("to", "05:00")
	bad.Set("dest_q", "Nowhere 99")
	code, body = do(t, c, srv, "POST", "/commute", bad)
	for _, want := range []string{"Give the commute a name", "Pick at least one day", "window end before start", "no place found", `value="Nowhere 99"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("bad form %d: missing %q", code, want)
		}
	}
	if cs, _ := st.Commutes(ctx); code != http.StatusUnprocessableEntity || len(cs) != 0 {
		t.Fatalf("bad form: %d, %d stored", code, len(cs))
	}

	code, loc := do(t, c, srv, "POST", "/commute", commuteValues())
	if code != http.StatusSeeOther || !strings.HasPrefix(loc, "/c/1?") {
		t.Fatalf("add: %d %s", code, loc)
	}
	cs, _ := st.Commutes(ctx)
	if len(cs) != 1 {
		t.Fatalf("stored %d", len(cs))
	}
	w := cs[0]
	if w.Origin != "52.500000,13.400000" || w.Destination != "52.400000,13.400000" || w.DestinationLabel != "Resolved Some Street 2, Town" ||
		!w.HasTarget || w.Target.String() != "08:30" || w.Window.String() != "06:00-08:00" || len(w.Weekdays) != 2 || !w.Enabled {
		t.Fatalf("stored %+v", w)
	}
	code, body = do(t, c, srv, "GET", loc, nil)
	if code != 200 || !strings.Contains(body, "Added To work.") || !strings.Contains(body, "commute?reverse=1") || !strings.Contains(body, "matched Resolved Some Street 2, Town") {
		t.Fatalf("after add: %d", code)
	}
	if _, body := do(t, c, srv, "GET", "/settings", nil); !strings.Contains(body, "<h2>TomTom</h2>") || !strings.Contains(body, "Busiest day 18 of 600") {
		t.Fatal("budget missing from settings: 9 slots at 15 min, live + forecast")
	}

	// return trip: start and destination swapped, no target
	_, body = do(t, c, srv, "GET", "/commute?reverse=1", nil)
	if !strings.Contains(body, `value="Back home"`) || !strings.Contains(body, `name="origin_coords" value="52.400000,13.400000"`) ||
		!strings.Contains(body, `name="dest_coords" value="52.500000,13.400000"`) || strings.Contains(body, `name="target" value="08:30"`) {
		t.Fatal("reverse prefill wrong")
	}
	back := url.Values{"name": {"Back home"}, "origin_q": {"Resolved Some Street 2, Town"}, "origin_label": {"Resolved Some Street 2, Town"},
		"origin_coords": {"52.400000,13.400000"}, "dest_q": {"Picked Home"}, "dest_label": {"Picked Home"}, "dest_coords": {"52.500000,13.400000"},
		"weekday": {"Mon", "Wed"}, "from": {"16:00"}, "to": {"18:00"}, "provider": {"tomtom"}, "enabled": {"1"}}
	if code, loc := do(t, c, srv, "POST", "/commute", back); code != http.StatusSeeOther || !strings.HasPrefix(loc, "/c/2?") {
		t.Fatalf("add back: %d %s", code, loc)
	}
	// the form's summary: the commute in one sentence, its way back, no offer to add one
	if _, body := do(t, c, srv, "GET", "/commute?id=1", nil); !strings.Contains(body, "Leave Picked Home for Resolved Some Street 2 between 06:00 and 08:00 on Mon, Wed, to arrive by 08:30.") ||
		!strings.Contains(body, `href="commute?id=2"`) || !strings.Contains(body, "<b>Back home</b>") || strings.Contains(body, `name="also_back"`) {
		t.Fatal("form summary wrong")
	}
	if _, body := do(t, c, srv, "GET", "/c/1?saved=1&new=1", nil); strings.Contains(body, "commute?reverse=1") {
		t.Fatal("return trip offered although it exists")
	}

	// a trip and its return trip are one route, named after the place; the header switches direction
	_, body = do(t, c, srv, "GET", "/c/2", nil)
	for _, want := range []string{"<h1>Work</h1>", `aria-label="Direction"`, `href="c/1">To work</a>`, `href="c/2" aria-current="page">Back home</a>`,
		"commute-pause", `href="roadworks"`, "Add a commute", "<title>Work · Wannlos</title>", `class="side__subitem" href="c/2#trends"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("pair: missing %q", want)
		}
	}
	if strings.Contains(body, `class="side__row`) || strings.Contains(body, "Today</a>") {
		t.Fatal("one route lists no commutes and has no Today page")
	}
	if code, loc := do(t, c, srv, "GET", "/", nil); code != http.StatusFound || !strings.HasPrefix(loc, "/c/") {
		t.Fatalf("one route opens its report: %d %s", code, loc)
	}
	// a stored place name renames the route
	named := back
	named.Set("id", "2")
	named.Set("place", "Office")
	do(t, c, srv, "POST", "/commute", named)
	if _, body := do(t, c, srv, "GET", "/c/1", nil); !strings.Contains(body, "<h1>Office</h1>") {
		t.Fatal("place name not used")
	}
	named.Set("place", "")
	do(t, c, srv, "POST", "/commute", named)

	// moving the start warns that the report starts fresh; an unchanged destination label needs no lookup
	edit := commuteValues()
	edit.Set("id", "1")
	edit.Set("origin_q", "New Home")
	edit.Set("origin_label", "New Home")
	edit.Set("origin_coords", "52.600000,13.500000")
	edit.Set("dest_q", "Resolved Some Street 2, Town")
	edit.Del("enabled")
	_, loc = do(t, c, srv, "POST", "/commute", edit)
	if _, body := do(t, c, srv, "GET", loc, nil); !strings.Contains(body, "the report starts fresh for the new route") || !strings.Contains(body, "paused") {
		t.Fatalf("route change note or paused badge missing: %s\n%s", loc, body)
	}
	if w, _ := st.CommuteOf(ctx, 1, 1); w.Origin != "52.600000,13.500000" || w.Destination != "52.400000,13.400000" || w.Enabled {
		t.Fatalf("edited %+v", w)
	}

	// two routes now: Today lists both, each commute has its own link, old links move there
	if _, body := do(t, c, srv, "GET", "/", nil); !strings.Contains(body, "<h1>Today</h1>") || !strings.Contains(body, `href="c/2"`) ||
		!strings.Contains(body, `<span class="side__name">Back home</span>`) || !strings.Contains(body, `href="commute"`) {
		t.Fatal("today")
	}
	if code, loc := do(t, c, srv, "GET", "/?commute=2&provider=tomtom", nil); code != http.StatusMovedPermanently || loc != "/c/2?provider=tomtom" {
		t.Fatalf("old link: %d %s", code, loc)
	}
	for _, old := range []string{"/?commute=all", "/?commute=99"} {
		if code, loc := do(t, c, srv, "GET", old, nil); code != http.StatusMovedPermanently || loc != "/" {
			t.Fatalf("old link %s: %d %s", old, code, loc)
		}
	}
	if _, body := do(t, c, srv, "GET", "/c/2", nil); !strings.Contains(body, "<h1>Back home</h1>") || !strings.Contains(body, `aria-current="page"><span class="side__name">Back home</span>`) ||
		strings.Contains(body, `aria-label="Direction"`) || !strings.Contains(body, `href="roadworks?route=2"`) {
		t.Fatal("commute page")
	}
	if code, loc := do(t, c, srv, "GET", "/c/99", nil); code != http.StatusFound || loc != "/" {
		t.Fatalf("unknown commute: %d %s", code, loc)
	}
	// roadworks have their own filter, not the report's
	if _, body := do(t, c, srv, "GET", "/roadworks?route=2", nil); !strings.Contains(body, `href="roadworks?route=2" aria-current="true">Back home`) ||
		!strings.Contains(body, `href="roadworks">All</a>`) {
		t.Fatal("roadworks chips")
	}
	if _, body := do(t, c, srv, "GET", "/roadworks", nil); !strings.Contains(body, `href="roadworks" aria-current="true">All`) {
		t.Fatal("roadworks default")
	}
	// pause from the ⋯ menu
	if code, loc := do(t, c, srv, "POST", "/commute-pause", url.Values{"id": {"2"}, "enabled": {"0"}}); code != http.StatusSeeOther || loc != "/c/2" {
		t.Fatalf("pause: %d %s", code, loc)
	}
	if b, _ := st.CommuteOf(ctx, 1, 2); b.Enabled {
		t.Fatal("not paused")
	}

	if code, loc := do(t, c, srv, "POST", "/commute-delete", url.Values{"id": {"1"}}); code != http.StatusSeeOther || !strings.Contains(loc, "deleted=To+work") {
		t.Fatalf("delete: %d %s", code, loc)
	}
	if cs, _ := st.Commutes(ctx); len(cs) != 1 || cs[0].Name != "Back home" {
		t.Fatalf("after delete %+v", cs)
	}
	if code, loc := do(t, c, srv, "GET", "/commute?id=1", nil); code != http.StatusSeeOther || loc != "/" {
		t.Fatalf("deleted id: %d %s", code, loc)
	}
}

func TestCommuteTestNeedsAddresses(t *testing.T) {
	srv, _, _ := settingsServer(t)
	c := client(t)
	register(t, c, srv)
	if _, body := do(t, c, srv, "POST", "/commute-test", url.Values{}); !strings.Contains(body, "set a Google and/or TomTom API key") {
		t.Fatalf("no key: %s", body)
	}
	do(t, c, srv, "POST", "/settings", baseForm())
	if _, body := do(t, c, srv, "POST", "/commute-test", url.Values{"origin_q": {"a"}}); !strings.Contains(body, "enter a start and a destination") {
		t.Fatalf("no dest: %s", body)
	}
	if _, body := do(t, c, srv, "POST", "/commute-test", url.Values{"origin_q": {"a"}, "dest_q": {"b"}, "provider": {"google"}}); !strings.Contains(body, "no API key for google") {
		t.Fatalf("pinned provider without key: %s", body)
	}
}

// Different times per day: Friday leaves later and has its own arrival target.
func TestCommutePerDayTimes(t *testing.T) {
	srv, live, st := settingsServer(t)
	ctx := context.Background()
	c := client(t)
	register(t, c, srv)
	do(t, c, srv, "POST", "/settings", baseForm())
	f := commuteValues()
	f["weekday"] = []string{"Mon", "Fri"}
	f.Set("per_day", "1")
	for k, v := range map[string]string{"d_Mon_from": "06:00", "d_Mon_to": "08:00", "d_Mon_target": "08:30",
		"d_Fri_from": "09:00", "d_Fri_to": "09:30", "d_Fri_target": "", "d_Tue_from": "bogus"} {
		f.Set(k, v)
	}
	if code, _ := do(t, c, srv, "POST", "/commute", f); code != http.StatusSeeOther {
		t.Fatalf("save: %d", code)
	}
	cm, err := st.CommuteOf(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	fri, mon := cm.On(time.Friday), cm.On(time.Monday)
	if fri.Window.String() != "09:00-09:30" || fri.HasTarget || mon.Window.String() != "06:00-08:00" || mon.Target.String() != "08:30" {
		t.Fatalf("per day: %+v", cm.PerDay)
	}
	if cm.Span().String() != "06:00-09:30" {
		t.Fatalf("span %s", cm.Span())
	}
	cfg := live.Get()
	if n := collector.Calls(cfg, cm, time.Friday); n != 3+3 { // 09:00, 09:15, 09:30, live and forecast
		t.Fatalf("friday calls %d", n)
	}
	_, body := do(t, c, srv, "GET", "/c/1", nil)
	if !strings.Contains(body, "06:00–08:00 Mon</span>") || !strings.Contains(body, "09:00–09:30 Fri</span>") || !strings.Contains(body, "Arrive by 08:30 Mon") {
		t.Fatal("report doesn't show the per-day times")
	}
	if _, body := do(t, c, srv, "GET", "/commute?id=1", nil); !strings.Contains(body, `name="per_day" value="1" data-perday checked`) || !strings.Contains(body, `name="d_Fri_from" value="09:00"`) {
		t.Fatal("form doesn't show the per-day times")
	}
	// a bad day time is refused with the day marked
	f.Set("d_Fri_to", "08:00")
	if code, body := do(t, c, srv, "POST", "/commute", f); code != http.StatusUnprocessableEntity || !strings.Contains(body, "Fix the times marked below") {
		t.Fatalf("bad day: %d", code)
	}
	// switching it off goes back to one set of times
	f.Del("per_day")
	f.Set("id", "1")
	do(t, c, srv, "POST", "/commute", f)
	if cm, _ := st.CommuteOf(ctx, 1, 1); len(cm.PerDay) != 0 {
		t.Fatalf("per day left: %+v", cm.PerDay)
	}
}

func TestCommuteAddWithWayBack(t *testing.T) {
	srv, _, st := settingsServer(t)
	ctx := context.Background()
	c := client(t)
	register(t, c, srv)
	if _, body := do(t, c, srv, "GET", "/commute", nil); !strings.Contains(body, `name="also_back" value="1" checked`) {
		t.Fatal("new commute should offer the way back, ticked")
	}
	v := commuteValues()
	v.Set("also_back", "1")
	code, loc := do(t, c, srv, "POST", "/commute", v)
	if code != http.StatusSeeOther || !strings.HasPrefix(loc, "/c/1?") {
		t.Fatalf("add: %d %s", code, loc)
	}
	cs, _ := st.Commutes(ctx)
	if len(cs) != 2 {
		t.Fatalf("stored %d, want the commute and its way back", len(cs))
	}
	w, b := cs[0], cs[1]
	if b.Name != "Back home" || b.Origin != w.Destination || b.Destination != w.Origin || b.OriginLabel != w.DestinationLabel ||
		b.Window.String() != "15:30-19:30" || b.HasTarget || len(b.Weekdays) != 2 || !b.Enabled || b.Place != "" {
		t.Fatalf("way back %+v", b)
	}
	if _, body := do(t, c, srv, "GET", loc, nil); !strings.Contains(body, "Added the way back too: Back home, 15:30–19:30.") {
		t.Fatal("way back note missing")
	}
	// a failed form keeps the choice
	bad := commuteValues()
	bad.Del("name")
	if code, body := do(t, c, srv, "POST", "/commute", bad); code != http.StatusUnprocessableEntity || strings.Contains(body, `name="also_back" value="1" checked`) {
		t.Fatalf("unticked way back should stay unticked: %d", code)
	}
}

func TestCommuteSampleEvery(t *testing.T) {
	srv, _, st := settingsServer(t)
	ctx := context.Background()
	c := client(t)
	register(t, c, srv)
	v := commuteValues()
	v.Set("every", "30") // the app samples every 10 minutes: the form offers 10, 20, 30 and 60
	if code, _ := do(t, c, srv, "POST", "/commute", v); code != http.StatusSeeOther {
		t.Fatalf("add: %d", code)
	}
	cs, _ := st.Commutes(ctx)
	if len(cs) != 1 || cs[0].EveryMin != 30 {
		t.Fatalf("stored %+v", cs)
	}
	if _, body := do(t, c, srv, "GET", "/commute?id=1", nil); !strings.Contains(body, `name="every" value="30" checked`) || !strings.Contains(body, "departures, every 30 min") {
		t.Fatal("interval not shown in the form")
	}
	v.Set("id", "1")
	v.Set("every", "10") // the app's own step is stored as "the step"
	do(t, c, srv, "POST", "/commute", v)
	if cs, _ := st.Commutes(ctx); cs[0].EveryMin != 0 {
		t.Fatalf("step stored as %d", cs[0].EveryMin)
	}
	v.Set("every", "7")
	if code, body := do(t, c, srv, "POST", "/commute", v); code != http.StatusUnprocessableEntity || !strings.Contains(body, "Pick one of the offered intervals.") {
		t.Fatalf("odd interval: %d", code)
	}
}
