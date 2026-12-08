package report

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/samumatic/wannlos/internal/slots"
	"github.com/samumatic/wannlos/internal/store"
)

func TestTripFlow(t *testing.T) {
	srv, live, st := settingsServer(t)
	ctx := context.Background()
	c := client(t)
	register(t, c, srv)
	if code, _ := do(t, c, srv, "POST", "/settings", baseForm()); code != 200 {
		t.Fatalf("settings: %d", code)
	}
	if code, _ := do(t, c, srv, "POST", "/commute", commuteValues()); code != http.StatusSeeOther {
		t.Fatalf("commute: %d", code)
	}
	if code, _ := do(t, client(t), srv, "GET", "/trips", nil); code != http.StatusSeeOther {
		t.Fatalf("anonymous trips page: %d", code)
	}
	code, body := do(t, c, srv, "GET", "/trips", nil)
	if code != 200 || !strings.Contains(body, "Plan a trip") || !strings.Contains(body, `data-from="06:00" data-to="08:00">To work</option>`) ||
		!strings.Contains(body, "No trip coming up") {
		t.Fatalf("trips page: %d\n%s", code, body)
	}

	loc := live.Get().Location
	tomorrow := time.Now().In(loc).AddDate(0, 0, 1).Format("2006-01-02")
	bad := url.Values{"commute": {"1"}, "day": {"2020-01-01"}, "from": {"21:00"}, "to": {"12:00"}}
	code, body = do(t, c, srv, "POST", "/trips", bad)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Pick today or a day ahead.") || !strings.Contains(body, "Give a start and a later end") {
		t.Fatalf("bad trip: %d", code)
	}
	if code, body := do(t, c, srv, "POST", "/trips", url.Values{"commute": {"1"}, "day": {tomorrow}, "from": {"05:00"}, "to": {"19:00"}}); code != http.StatusUnprocessableEntity ||
		!strings.Contains(body, "12 hours or less") {
		t.Fatalf("long window: %d", code)
	}
	good := url.Values{"commute": {"1"}, "day": {tomorrow}, "from": {"12:00"}, "to": {"21:00"}}
	code, where := do(t, c, srv, "POST", "/trips", good)
	if code != http.StatusSeeOther || where != "/trips/1" {
		t.Fatalf("plan: %d %s", code, where)
	}
	tr, err := st.TripOf(ctx, 1, 1)
	if err != nil || tr.Day != tomorrow || tr.Window.String() != "12:00-21:00" || tr.Name != "To work" || tr.Origin != "52.500000,13.400000" {
		t.Fatalf("stored %+v %v", tr, err)
	}
	if code, body := do(t, c, srv, "GET", "/trips/1", nil); code != 200 || !strings.Contains(body, "First forecast on its way") || !strings.Contains(body, `<base href="../">`) {
		t.Fatalf("trip page: %d\n%s", code, body)
	}

	// someone else's trip: not shown, not deleted
	w, _ := slots.ParseWindow("12:00-21:00")
	other, err := st.CreateTrip(ctx, store.Trip{UserID: 99, Name: "Theirs", Origin: "a", Destination: "b", Day: tomorrow, Window: w, Created: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	path := "/trips/" + strconv.FormatInt(other, 10)
	if code, _ := do(t, c, srv, "GET", path, nil); code != http.StatusNotFound {
		t.Fatalf("other's trip: %d", code)
	}
	if code, _ := do(t, c, srv, "POST", path+"/delete", url.Values{}); code != http.StatusNotFound {
		t.Fatalf("delete other's trip: %d", code)
	}
	if _, err := st.TripOf(ctx, 99, other); err != nil {
		t.Fatalf("other's trip gone: %v", err)
	}

	// at most five coming up
	for range 4 {
		if code, _ := do(t, c, srv, "POST", "/trips", good); code != http.StatusSeeOther {
			t.Fatalf("plan more: %d", code)
		}
	}
	if code, body := do(t, c, srv, "POST", "/trips", good); code != http.StatusUnprocessableEntity || !strings.Contains(body, "the most at a time") {
		t.Fatalf("sixth trip: %d", code)
	}

	if code, where := do(t, c, srv, "POST", "/trips/1/delete", url.Values{}); code != http.StatusSeeOther || where != "/trips" {
		t.Fatalf("delete: %d %s", code, where)
	}
	if _, err := st.TripOf(ctx, 1, 1); err != store.ErrNoTrip {
		t.Fatalf("deleted trip still there: %v", err)
	}
}

func TestTripAnswers(t *testing.T) {
	at1 := time.Date(2026, 12, 7, 22, 0, 0, 0, time.UTC)
	at2 := at1.Add(48 * time.Hour)
	var xs []store.TripSample
	add := func(at time.Time, kind, clock string, min int) {
		c, _ := slots.ParseClock(clock)
		xs = append(xs, store.TripSample{CheckAt: at, Kind: kind, Slot: c, DurationS: min * 60})
	}
	// first check: quickest at 12:00; second: quickest at 19:30, 12:00 now 2 min slower
	for _, p := range []struct {
		c    string
		a, b int
	}{{"12:00", 50, 51}, {"13:00", 52, 56}, {"15:00", 80, 82}, {"16:00", 90, 92}, {"17:00", 78, 80}, {"19:30", 51, 49}, {"21:00", 53, 52}} {
		add(at1, "predicted", p.c, p.a)
		add(at2, "predicted", p.c, p.b)
	}
	add(at2, "observed", "19:30", 53)
	a := analyse(xs)
	f := a.Latest
	if len(a.Checks) != 2 || f.Best().String() != "19:30" || f.Worst().String() != "16:00" {
		t.Fatalf("checks %d best %s worst %s", len(a.Checks), f.Best(), f.Worst())
	}
	if from, to, ok := f.Avoid(); !ok || from.String() != "15:00" || to.String() != "17:00" {
		t.Fatalf("avoid %s–%s %v", from, to, ok)
	}
	if e, ok := f.Earlier(); !ok || e.String() != "12:00" {
		t.Fatalf("earlier %s %v", e, ok)
	}
	if got := a.Changed(); got != "The best start moved from 12:00 to 19:30 since the check before." {
		t.Fatalf("changed %q", got)
	}
	if acc := a.Accuracy(); acc == nil || acc.Badge() != "4\u00a0min over the forecast" {
		t.Fatalf("accuracy %+v", acc)
	}
}
