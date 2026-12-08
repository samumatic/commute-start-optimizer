package report

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/samumatic/wannlos/internal/store"
)

func TestUsersAndRoles(t *testing.T) {
	srv, live, st := settingsServer(t)
	ctx := context.Background()
	admin := client(t)
	register(t, admin, srv)

	// sign-up is closed by default
	anon := client(t)
	if code, loc := do(t, anon, srv, "GET", "/register", nil); code != http.StatusSeeOther || loc != "/login" {
		t.Fatalf("closed sign-up: %d %s", code, loc)
	}
	if code, loc := do(t, anon, srv, "POST", "/register", url.Values{"username": {"eve"}, "password": {"12345678"}, "password2": {"12345678"}}); code != http.StatusSeeOther || loc != "/login" {
		t.Fatalf("closed sign-up post: %d %s", code, loc)
	}
	if _, body := do(t, anon, srv, "GET", "/login", nil); strings.Contains(body, "Create one") {
		t.Fatal("sign-up link while closed")
	}

	// the admin adds an account
	if code, _ := do(t, admin, srv, "POST", "/users", url.Values{"action": {"create"}, "username": {"kim"}, "name": {"Kim"},
		"password": {"kims-pass-1"}, "password2": {"kims-pass-1"}, "role": {"user"}}); code != http.StatusSeeOther {
		t.Fatalf("create: %d", code)
	}
	if code, _ := do(t, admin, srv, "POST", "/users", url.Values{"action": {"create"}, "username": {"KIM"},
		"password": {"kims-pass-1"}, "password2": {"kims-pass-1"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("duplicate: %d", code)
	}
	kim := client(t)
	if code, _ := do(t, kim, srv, "POST", "/login", url.Values{"username": {"kim"}, "password": {"kims-pass-1"}}); code != http.StatusSeeOther {
		t.Fatalf("kim login: %d", code)
	}
	for _, p := range []string{"/settings", "/users"} {
		if code, _ := do(t, kim, srv, "GET", p, nil); code != http.StatusForbidden {
			t.Fatalf("user opens %s: %d", p, code)
		}
	}
	if code, _ := do(t, kim, srv, "POST", "/settings", baseForm()); code != http.StatusForbidden {
		t.Fatalf("user saves settings: %d", code)
	}
	if _, body := do(t, kim, srv, "GET", "/commutes", nil); strings.Contains(body, `href="users"`) || strings.Contains(body, `href="settings"`) {
		t.Fatal("admin links shown to a user")
	}

	// commutes are per account: the admin's is invisible and untouchable for kim
	if code, _ := do(t, admin, srv, "POST", "/settings", baseForm()); code != 200 {
		t.Fatalf("key: %d", code)
	}
	if code, _ := do(t, admin, srv, "POST", "/commute", commuteValues()); code != http.StatusSeeOther {
		t.Fatalf("admin commute: %d", code)
	}
	if _, body := do(t, kim, srv, "GET", "/commutes", nil); strings.Contains(body, "To work") {
		t.Fatal("kim sees the admin's commute")
	}
	if _, body := do(t, kim, srv, "GET", "/commute?id=1", nil); strings.Contains(body, "To work") {
		t.Fatal("kim opens the admin's commute")
	}
	do(t, kim, srv, "POST", "/commute-delete", url.Values{"id": {"1"}})
	if _, err := st.CommuteOf(ctx, 1, 1); err != nil {
		t.Fatal("kim deleted the admin's commute")
	}
	f := commuteValues()
	f.Set("id", "1")
	f.Set("name", "Hijacked")
	do(t, kim, srv, "POST", "/commute", f)
	if c, _ := st.CommuteOf(ctx, 1, 1); c.Name != "To work" {
		t.Fatal("kim edited the admin's commute")
	}
	if _, body := do(t, kim, srv, "GET", "/", nil); strings.Contains(body, "To work") {
		t.Fatal("kim's report shows the admin's commute")
	}

	// password reset by the admin; the old one stops working
	if code, _ := do(t, admin, srv, "POST", "/users", url.Values{"action": {"password"}, "id": {"2"}, "password": {"new-pass-22"}}); code != http.StatusSeeOther {
		t.Fatalf("reset: %d", code)
	}
	if code, _ := do(t, client(t), srv, "POST", "/login", url.Values{"username": {"kim"}, "password": {"kims-pass-1"}}); code != http.StatusUnauthorized {
		t.Fatalf("old password: %d", code)
	}
	// the last admin can't be demoted; promoting kim makes it possible, and applies at once
	if code, _ := do(t, admin, srv, "POST", "/users", url.Values{"action": {"role"}, "id": {"1"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("demote last admin: %d", code)
	}
	do(t, admin, srv, "POST", "/users", url.Values{"action": {"role"}, "id": {"2"}})
	if code, _ := do(t, kim, srv, "GET", "/settings", nil); code != 200 {
		t.Fatalf("promoted kim: %d", code)
	}
	do(t, admin, srv, "POST", "/users", url.Values{"action": {"role"}, "id": {"2"}})

	// open sign-up
	form := baseForm()
	form.Set("signup", "1")
	do(t, admin, srv, "POST", "/settings", form)
	if !live.Get().SignUp {
		t.Fatal("sign-up not saved")
	}
	if _, body := do(t, anon, srv, "GET", "/login", nil); !strings.Contains(body, "Create one") {
		t.Fatal("no sign-up link")
	}
	if code, loc := do(t, anon, srv, "POST", "/register", url.Values{"username": {"eve"}, "password": {"12345678"}, "password2": {"12345678"}}); code != http.StatusSeeOther || loc != "/setup" {
		t.Fatalf("open sign-up: %d %s", code, loc)
	}
	if code, _ := do(t, anon, srv, "GET", "/settings", nil); code != http.StatusForbidden {
		t.Fatalf("signed-up user is admin: %d", code)
	}
	if _, body := do(t, anon, srv, "GET", "/setup", nil); strings.Contains(body, "Connect a traffic data source") {
		t.Fatal("user sent to the key step")
	}

	// a user deletes their own account; its session ends
	if code, _ := do(t, anon, srv, "POST", "/profile", url.Values{"action": {"delete"}, "confirm": {"wrong"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("delete unconfirmed: %d", code)
	}
	if code, _ := do(t, anon, srv, "POST", "/profile", url.Values{"action": {"delete"}, "confirm": {"eve"}}); code != http.StatusSeeOther {
		t.Fatalf("delete: %d", code)
	}
	if code, _ := do(t, anon, srv, "GET", "/profile", nil); code != http.StatusSeeOther {
		t.Fatalf("deleted account still signed in: %d", code)
	}
	// the only admin can't
	if code, _ := do(t, admin, srv, "POST", "/profile", url.Values{"action": {"delete"}, "confirm": {"admin"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("last admin deleted: %d", code)
	}

	// password change needs the current one
	if code, _ := do(t, admin, srv, "POST", "/profile", url.Values{"action": {"password"}, "current": {"nope"}, "password": {"another-1"}, "password2": {"another-1"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("wrong current: %d", code)
	}
	if code, _ := do(t, admin, srv, "POST", "/profile", url.Values{"action": {"password"}, "current": {"correct horse"}, "password": {"another-1"}, "password2": {"another-1"}}); code != http.StatusSeeOther {
		t.Fatalf("change: %d", code)
	}

	// data export holds only the signed-in user's samples
	if code, body := do(t, admin, srv, "GET", "/profile/export.csv", nil); code != 200 || !strings.HasPrefix(body, "fetched_at,") {
		t.Fatalf("export: %d %.40s", code, body)
	}
}

// The Users page shows each person's commutes, requests and last visit, opens one person in a
// panel, and never shows an email-like user name.
func TestUsersAtAGlance(t *testing.T) {
	srv, _, st := settingsServer(t)
	ctx := context.Background()
	admin := client(t)
	register(t, admin, srv)
	do(t, admin, srv, "POST", "/settings", baseForm())
	if code, _ := do(t, admin, srv, "POST", "/commute", commuteValues()); code != http.StatusSeeOther {
		t.Fatalf("commute: %d", code)
	}
	if _, err := st.CreateUser(ctx, store.User{Username: "mira@example.org", SSO: "iss|mira"}, "", false); err != nil {
		t.Fatal(err)
	}

	code, body := do(t, admin, srv, "GET", "/users", nil)
	if code != 200 {
		t.Fatalf("users: %d", code)
	}
	if strings.Contains(body, "mira@example.org") || !strings.Contains(body, "<b>mira</b>") {
		t.Fatal("email shown instead of the name")
	}
	for _, want := range []string{"Active this week", "1 <small>of 2</small>", "mira never signed in", "Busiest day", "Today "} {
		if !strings.Contains(body, want) {
			t.Fatalf("list lacks %q", want)
		}
	}
	if strings.Contains(body, `<aside class="drawer"`) {
		t.Fatal("panel open without a pick")
	}

	// a person's panel; an unknown id shows just the list
	if _, body := do(t, admin, srv, "GET", "/users?u=2", nil); !strings.Contains(body, `<aside class="drawer"`) || !strings.Contains(body, "never signed in") || !strings.Contains(body, "Delete mira") {
		t.Fatal("panel for mira")
	}
	if _, body := do(t, admin, srv, "GET", "/users?u=1", nil); strings.Contains(body, `value="delete"`) {
		t.Fatal("own account deletable from Users")
	}
	if _, body := do(t, admin, srv, "GET", "/users?u=99", nil); strings.Contains(body, `<aside class="drawer"`) {
		t.Fatal("panel for an unknown id")
	}

	// a failed action reopens the person's panel with the error; success returns to it
	if code, body := do(t, admin, srv, "POST", "/users", url.Values{"action": {"unlink"}, "id": {"2"}}); code != http.StatusUnprocessableEntity || !strings.Contains(body, "Set a password first") || !strings.Contains(body, `<aside class="drawer"`) {
		t.Fatalf("unlink without password: %d", code)
	}
	if code, loc := do(t, admin, srv, "POST", "/users", url.Values{"action": {"password"}, "id": {"2"}, "password": {"miras-pass"}}); code != http.StatusSeeOther || !strings.Contains(loc, "u=2") {
		t.Fatalf("password: %d %s", code, loc)
	}
	// a create error keeps the add panel open
	if code, body := do(t, admin, srv, "POST", "/users", url.Values{"action": {"create"}, "username": {"x"}, "password": {"short"}, "password2": {"short"}}); code != http.StatusUnprocessableEntity || !strings.Contains(body, "Add an account") {
		t.Fatalf("create error: %d", code)
	}
	// the first visit was recorded
	if u, _ := st.User(ctx, 1); u.LastSeen.IsZero() {
		t.Fatal("last visit not stored")
	}
}

func TestChangeUsername(t *testing.T) {
	srv, _, st := settingsServer(t)
	ctx := context.Background()
	c := client(t)
	register(t, c, srv)
	if _, err := st.CreateUser(ctx, store.User{Username: "taken@example.com"}, "x", false); err != nil {
		t.Fatal(err)
	}
	change := func(name, pw string) (int, string) {
		return do(t, c, srv, "POST", "/profile", url.Values{"action": {"username"}, "new_username": {name}, "current": {pw}})
	}
	if code, body := change("sam@example.com", "wrong"); code != http.StatusUnprocessableEntity || !strings.Contains(body, "Your current password is wrong.") || !strings.Contains(body, `value="sam@example.com"`) {
		t.Fatalf("wrong password: %d", code)
	}
	if code, body := change("TAKEN@example.com", "correct horse"); code != http.StatusUnprocessableEntity || !strings.Contains(body, "Another account already signs in with that.") {
		t.Fatalf("taken: %d", code)
	}
	if code, body := change("", "correct horse"); code != http.StatusUnprocessableEntity || !strings.Contains(body, "Pick a user name or email") {
		t.Fatalf("empty: %d", code)
	}
	if code, loc := change("sam@example.com", "correct horse"); code != http.StatusSeeOther || !strings.HasSuffix(loc, "#signin") {
		t.Fatalf("change: %d %s", code, loc)
	}
	// still signed in; the sidebar never shows the email
	if code, body := do(t, c, srv, "GET", "/profile", nil); code != 200 || !strings.Contains(body, "password sign-in") {
		t.Fatalf("profile after change: %d", code)
	}
	// the new name signs in, the old one no longer does
	if code, _ := do(t, client(t), srv, "POST", "/login", url.Values{"username": {"admin"}, "password": {"correct horse"}}); code != http.StatusUnauthorized {
		t.Fatalf("old name: %d", code)
	}
	if code, _ := do(t, client(t), srv, "POST", "/login", url.Values{"username": {"sam@example.com"}, "password": {"correct horse"}}); code != http.StatusSeeOther {
		t.Fatalf("new name: %d", code)
	}
	// a change in case alone is fine
	if code, _ := change("Sam@example.com", "correct horse"); code != http.StatusSeeOther {
		t.Fatalf("case change: %d", code)
	}
}
