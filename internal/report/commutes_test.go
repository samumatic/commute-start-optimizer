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
	if code, loc := do(t, anon, srv, "GET", "/commutes", nil); code != http.StatusSeeOther || loc != "/login" {
		t.Fatalf("anon list: %d %s", code, loc)
	}
	if code, _ := do(t, anon, srv, "POST", "/commute", commuteValues()); code != http.StatusUnauthorized {
		t.Fatalf("anon save: %d", code)
	}

	// no key yet: the form says so before anyone types an address
	code, body := do(t, c, srv, "GET", "/commutes", nil)
	if code != 200 || !strings.Contains(body, "No commutes yet") || !strings.Contains(body, "Nothing is sampled until an API key is set") {
		t.Fatalf("empty list: %d", code)
	}
	if _, body := do(t, c, srv, "GET", "/commute", nil); !strings.Contains(body, "No traffic data key yet") || !strings.Contains(body, `value="Mon" checked`) {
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
	if code != http.StatusSeeOther || !strings.HasPrefix(loc, "/commutes?") {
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
	if !strings.Contains(body, "tomtom</b>") || !strings.Contains(body, "18 of 600 on the busiest day") {
		t.Fatal("budget missing: 9 slots at 15 min, live + forecast")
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
	if code, _ := do(t, c, srv, "POST", "/commute", back); code != http.StatusSeeOther {
		t.Fatalf("add back: %d", code)
	}
	if _, body := do(t, c, srv, "GET", "/commutes?saved=1&new=1", nil); strings.Contains(body, "commute?reverse=1") {
		t.Fatal("return trip offered although it exists")
	}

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

	// the report opens on all commutes; a picked one stays picked across the report and roadworks
	if _, body := do(t, c, srv, "GET", "/", nil); !strings.Contains(body, "<h1>All commutes</h1>") || !strings.Contains(body, `href="?commute=2"`) {
		t.Fatal("overview")
	}
	if _, body := do(t, c, srv, "GET", "/?commute=2", nil); !strings.Contains(body, "<h1>Back home</h1>") || !strings.Contains(body, `aria-current="true">Back home`) {
		t.Fatal("picker")
	}
	if _, body := do(t, c, srv, "GET", "/roadworks", nil); !strings.Contains(body, `class="picker__name">Back home<`) {
		t.Fatal("pick not kept on roadworks")
	}
	if _, body := do(t, c, srv, "GET", "/", nil); !strings.Contains(body, "<h1>Back home</h1>") {
		t.Fatal("pick not kept on the report")
	}
	if _, body := do(t, c, srv, "GET", "/?commute=all", nil); !strings.Contains(body, "<h1>All commutes</h1>") {
		t.Fatal("back to all")
	}

	if code, loc := do(t, c, srv, "POST", "/commute-delete", url.Values{"id": {"1"}}); code != http.StatusSeeOther || !strings.Contains(loc, "deleted=To+work") {
		t.Fatalf("delete: %d %s", code, loc)
	}
	if cs, _ := st.Commutes(ctx); len(cs) != 1 || cs[0].Name != "Back home" {
		t.Fatalf("after delete %+v", cs)
	}
	if code, loc := do(t, c, srv, "GET", "/commute?id=1", nil); code != http.StatusSeeOther || loc != "/commutes" {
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
	_, body := do(t, c, srv, "GET", "/commutes", nil)
	if !strings.Contains(body, "06:00–08:00 Mon, 09:00–09:30 Fri") || !strings.Contains(body, "08:30 Mon") {
		t.Fatal("list doesn't show the per-day times")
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
