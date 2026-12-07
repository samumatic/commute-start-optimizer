package report

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/slots"
	"github.com/samumatic/commute-start-optimizer/internal/store"
)

func TestAPI(t *testing.T) {
	srv, live, st := settingsServer(t)
	ctx := context.Background()
	days, _ := slots.ParseWeekdays("Mon,Tue,Wed,Thu,Fri")
	win, _ := slots.ParseWindow("07:00-08:00")
	id, err := st.SaveCommute(ctx, store.Commute{Name: "To work", Origin: "52.5,13.4", Destination: "48.1,11.6", Weekdays: days, Window: win, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	dep, _ := time.ParseInLocation("2006-01-02 15:04", "2026-12-02 07:00", live.Get().Location)
	for date, d := range map[string]int{"2026-12-02": 3600, "2026-12-09": 3900} {
		if err := st.InsertSample(ctx, store.Sample{FetchedAt: dep, DepartureAt: dep, LocalDate: date,
			Weekday: time.Wednesday, Slot: "07:00", Kind: "observed", Provider: "tomtom", CommuteID: id,
			Origin: "52.5,13.4", Destination: "48.1,11.6", DurationS: d}); err != nil {
			t.Fatal(err)
		}
	}

	call := func(method, path, token, body string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		var out map[string]any
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatalf("%s %s: not JSON: %s", method, path, b)
		}
		return resp.StatusCode, out
	}

	if code, _ := call("GET", "/api/v1/status", "", ""); code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", code)
	}
	if code, _ := call("GET", "/api/v1/status", "cso_wrong", ""); code != http.StatusUnauthorized {
		t.Fatalf("wrong token: %d", code)
	}

	// create a token in settings; it is shown once
	c := client(t)
	register(t, c, srv)
	if code, loc := do(t, c, srv, "POST", "/profile/tokens", url.Values{"token_name": {"Laptop"}}); code != http.StatusSeeOther || loc != "/profile#api" {
		t.Fatalf("create: %d %s", code, loc)
	}
	_, page := do(t, c, srv, "GET", "/profile", nil)
	tok := regexp.MustCompile(`id="new-token">(cso_[0-9a-f]+)<`).FindStringSubmatch(page)
	if tok == nil || !strings.Contains(page, "<b>Laptop</b>") {
		t.Fatal("new token not shown")
	}
	if _, again := do(t, c, srv, "GET", "/profile", nil); strings.Contains(again, tok[1]) {
		t.Fatal("token shown twice")
	}

	code, status := call("GET", "/api/v1/status", tok[1], "")
	if code != 200 || status["time_zone"] != "Europe/Berlin" || len(status["commutes"].([]any)) != 1 {
		t.Fatalf("status: %d %v", code, status)
	}
	if strings.Contains(fmtJSON(status), "secret-key") {
		t.Fatal("status leaks a key")
	}

	code, rep := call("GET", "/api/v1/report?commute=1&provider=tomtom", tok[1], "")
	if code != 200 || rep["observed_samples"].(float64) != 2 {
		t.Fatalf("report: %d %v", code, rep)
	}
	best := rep["days"].([]any)[2].(map[string]any)["best"].(map[string]any)
	if best["slot"] != "07:00" || best["median_min"].(float64) != 62.5 {
		t.Fatalf("best: %v", best)
	}
	if code, _ := call("GET", "/api/v1/report?commute=9", tok[1], ""); code != 404 {
		t.Fatalf("unknown commute: %d", code)
	}

	code, q := call("GET", "/api/v1/query?sql="+url.QueryEscape("SELECT COUNT(*) AS n FROM samples"), tok[1], "")
	if code != 200 || q["rows"].([]any)[0].([]any)[0].(float64) != 2 {
		t.Fatalf("query: %d %v", code, q)
	}
	if code, q := call("POST", "/api/v1/query", tok[1], "SELECT value FROM settings"); code != 400 || !strings.Contains(q["error"].(string), "only SELECT") {
		t.Fatalf("settings readable: %d %v", code, q)
	}
	if code, _ := call("POST", "/api/v1/query", tok[1], "DELETE FROM samples"); code != 400 {
		t.Fatalf("delete: %d", code)
	}

	// the signed-in browser session works too; revoking stops the token at once
	if code, _ := do(t, c, srv, "GET", "/api/v1/status", nil); code != 200 {
		t.Fatalf("session: %d", code)
	}
	// another account's token reads only that account's (empty) data
	bob, err := st.CreateUser(ctx, store.User{Username: "bob"}, "x", false)
	if err != nil {
		t.Fatal(err)
	}
	bobTok, err := st.CreateToken(ctx, bob, "Bob")
	if err != nil {
		t.Fatal(err)
	}
	if code, s := call("GET", "/api/v1/status", bobTok, ""); code != 200 || s["commutes"] != nil {
		t.Fatalf("bob's status: %d %v", code, s["commutes"])
	}
	if code, q := call("GET", "/api/v1/query?sql="+url.QueryEscape("SELECT COUNT(*) FROM samples"), bobTok, ""); code != 200 || q["rows"].([]any)[0].([]any)[0].(float64) != 0 {
		t.Fatalf("bob's query: %d %v", code, q)
	}
	if code, _ := call("GET", "/api/v1/report?commute=1", bobTok, ""); code != 404 {
		t.Fatalf("bob reads commute 1: %d", code)
	}
	ts, _ := st.Tokens(ctx, 1)
	if len(ts) != 1 || ts[0].Week < 1 || ts[0].LastUsed.IsZero() {
		t.Fatalf("token use not counted: %+v", ts)
	}
	// Revoke asks first, in the token's own row, without JavaScript.
	if _, p := do(t, c, srv, "GET", "/profile?revoke=1", nil); !strings.Contains(p, "Revoke <b>Laptop</b>?") || !strings.Contains(p, `name="id" value="1"`) {
		t.Fatal("no revoke confirmation")
	}
	if code, _ := do(t, c, srv, "POST", "/profile/token-delete", url.Values{"id": {"1"}}); code != http.StatusSeeOther || len(ts) != 1 {
		t.Fatalf("revoke: %d", code)
	}
	if code, _ := call("GET", "/api/v1/status", tok[1], ""); code != http.StatusUnauthorized {
		t.Fatalf("revoked token: %d", code)
	}
}

func TestTokenAges(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		d    time.Duration
		want string
	}{{63 * 24 * time.Hour, "unused 9 weeks"}, {30 * 24 * time.Hour, "unused 4 weeks"}, {120 * 24 * time.Hour, "unused 4 months"}} {
		if got := unusedFor(c.d); got != c.want {
			t.Errorf("unusedFor(%v) = %q, want %q", c.d, got, c.want)
		}
	}
	for _, c := range []struct {
		ago  time.Duration
		want string
	}{{20 * time.Second, "just now"}, {25 * time.Minute, "25 min ago"}, {3 * time.Hour, "07:00"}} {
		if got := tokenUsed(now.Add(-c.ago), now); got != c.want {
			t.Errorf("tokenUsed(-%v) = %q, want %q", c.ago, got, c.want)
		}
	}
}

func fmtJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
