package report

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/samumatic/wannlos/internal/collector"
	"github.com/samumatic/wannlos/internal/store"
)

// Accounts: /profile is each user's own page (name, display preferences, password, API tokens,
// their data); /users is the admin's list of accounts.

type profileView struct {
	shell
	Me          store.User
	DisplayName string
	TimeFormat  string
	Units       string
	Errors      map[string]string
	Done        string // what was just saved
	Tokens      []profileToken
	NewToken    string // shown once, right after creation, in its own row
	NewShown    bool   // the new token found its row
	Stale       int    // tokens unused for staleAfter or longer
	APIBase     string
	Min         int
	LastAdmin   bool // the only admin can't delete their account
	Commutes    int
	Samples     int
	SSOName     string // the single sign-on the account is linked to, "" if none
	Since       string // when the account was made
	NewUsername string // the user name as typed, after a failed change
}

// profileToken is one API token as the profile lists it.
type profileToken struct {
	ID         int64
	Name, Hint string
	Created    string
	LastUsed   string // "" = never
	Week       int    // requests in the last 7 days
	Unused     string // "unused 9 weeks" or "never used" once stale, else ""
	New        bool   // just created: its secret is shown in the row, once
	Confirm    bool   // asking whether to revoke it (profile?revoke=ID)
}

// staleAfter is how long a token may go unused before the profile suggests revoking it.
const staleAfter = 30 * 24 * time.Hour

// ShowUsername says whether the user name can be shown: a single sign-on user name that is an
// email address is not.
func (v profileView) ShowUsername() bool { return !strings.Contains(v.Me.Username, "@") }

// TimeExample is how a time looks with the chosen format; "" when it follows the browser.
func (v profileView) TimeExample() string {
	switch v.Me.TimeFormat {
	case "24":
		return "17:30"
	case "12":
		return "5:30 PM"
	}
	return ""
}

// tokenUsed says when a token was last used: "12 min ago" within the hour, else like when.
func tokenUsed(t, now time.Time) string {
	if d := now.Sub(t); d < time.Hour {
		if d < time.Minute {
			return "just now"
		}
		return strconv.Itoa(int(d/time.Minute)) + " min ago"
	}
	return when(t, now)
}

// unusedFor phrases how long a stale token has gone unused: "unused 9 weeks", "unused 4 months".
func unusedFor(d time.Duration) string {
	days := int(d / (24 * time.Hour))
	if days < 90 {
		return "unused " + strconv.Itoa(days/7) + " weeks"
	}
	return "unused " + strconv.Itoa(days/30) + " months"
}

func (s *Server) profileGet(w http.ResponseWriter, r *http.Request) {
	s.renderProfile(w, r, http.StatusOK, &profileView{Done: r.URL.Query().Get("done")})
}

func (s *Server) renderProfile(w http.ResponseWriter, r *http.Request, code int, v *profileView) {
	ctx := r.Context()
	u, _ := me(r)
	v.shell, v.Me, v.Min = s.frame(r, "profile"), u, minPassword
	if v.Errors == nil {
		v.Errors = map[string]string{}
		v.DisplayName, v.TimeFormat, v.Units = u.DisplayName, u.TimeFormat, u.Units
	}
	v.APIBase = strings.TrimSuffix(CallbackURL(r), "/auth/oidc/callback") + "/api/v1"
	v.NewToken = s.sm.PopString(ctx, "new_token")
	toks, err := s.Store.Tokens(ctx, u.ID)
	if err != nil {
		slog.Error("tokens", "err", err)
	}
	loc := s.Live.Get().Location
	now := time.Now().In(loc)
	confirm, _ := strconv.ParseInt(r.URL.Query().Get("revoke"), 10, 64)
	for _, t := range toks {
		row := profileToken{ID: t.ID, Name: t.Name, Hint: t.Hint, Created: fmtDate(t.CreatedAt.In(loc), now, false), Week: t.Week, Confirm: t.ID == confirm}
		last := t.CreatedAt
		if !t.LastUsed.IsZero() {
			row.LastUsed, last = tokenUsed(t.LastUsed.In(loc), now), t.LastUsed
		}
		if now.Sub(last) >= staleAfter {
			row.Unused = unusedFor(now.Sub(last))
			if t.LastUsed.IsZero() {
				row.Unused = "never used"
			}
			v.Stale++
		}
		// Tokens are listed newest first, so the first one ending like the new secret is it.
		if v.NewToken != "" && !v.NewShown && strings.HasSuffix(v.NewToken, strings.TrimPrefix(t.Hint, "…")) {
			row.New, v.NewShown = true, true
		}
		v.Tokens = append(v.Tokens, row)
	}
	if u.SSO != "" {
		v.SSOName = s.Live.Get().OIDCName
		if v.SSOName == "" {
			v.SSOName = "single sign-on"
		}
	}
	if !u.CreatedAt.IsZero() {
		v.Since = fmtDate(u.CreatedAt.In(loc), now, false)
	}
	if u.Admin() {
		v.LastAdmin = s.onlyAdmin(r, u.ID)
	}
	if cs, err := s.Store.CommutesOf(ctx, u.ID); err == nil {
		v.Commutes = len(cs)
		if n, err := s.Store.SampleCounts(ctx); err == nil {
			for _, c := range cs {
				v.Samples += n[c.ID]
			}
		}
	}
	render(w, profilePage, code, v)
}

// onlyAdmin reports whether id is the instance's only admin.
func (s *Server) onlyAdmin(r *http.Request, id int64) bool {
	us, err := s.Store.Users(r.Context())
	if err != nil {
		return true
	}
	for _, o := range us {
		if o.Admin() && o.ID != id {
			return false
		}
	}
	return true
}

var (
	timeFormats = map[string]bool{"auto": true, "24": true, "12": true}
	unitSystems = map[string]bool{"metric": true, "imperial": true}
)

func (s *Server) profilePost(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u, _ := me(r)
	f := func(k string) string { return strings.TrimSpace(r.PostFormValue(k)) }
	v := &profileView{Errors: map[string]string{}, DisplayName: f("display_name"), TimeFormat: f("time_format"), Units: f("units")}
	fail := func(field, msg string) {
		v.Errors[field] = msg
		if v.TimeFormat == "" {
			v.DisplayName, v.TimeFormat, v.Units = u.DisplayName, u.TimeFormat, u.Units
		}
		s.renderProfile(w, r, http.StatusUnprocessableEntity, v)
	}
	done := func(what, anchor string) {
		http.Redirect(w, r, "profile?"+url.Values{"done": {what}}.Encode()+"#"+anchor, http.StatusSeeOther)
	}
	switch r.PostFormValue("action") {
	case "profile":
		switch {
		case len([]rune(v.DisplayName)) > 64:
			fail("display_name", "Keep it to 64 characters.")
			return
		case !timeFormats[v.TimeFormat] || !unitSystems[v.Units]:
			fail("prefs", "Pick a time format and units from the lists.")
			return
		}
		err := s.Store.SetDisplayName(ctx, u.ID, v.DisplayName)
		if err == nil {
			err = s.Store.SetPrefs(ctx, u.ID, v.TimeFormat, v.Units)
		}
		if err != nil {
			slog.Error("save profile", "err", err)
			http.Error(w, "saving failed", http.StatusInternalServerError)
			return
		}
		done("Profile saved.", "profile")
	case "username":
		name := f("new_username")
		v.NewUsername = name
		if u.HasPassword {
			_, hash, err := s.Store.UserByName(ctx, u.Username)
			if err != nil || bcrypt.CompareHashAndPassword([]byte(hash), []byte(r.PostFormValue("current"))) != nil {
				fail("username", "Your current password is wrong.")
				return
			}
		}
		switch {
		case name == "" || len(name) > 64:
			fail("username", "Pick a user name or email (up to 64 characters).")
			return
		case name == u.Username:
			done("Nothing changed.", "signin")
			return
		}
		err := s.Store.SetUsername(ctx, u.ID, name)
		if errors.Is(err, store.ErrUserExists) {
			fail("username", "Another account already signs in with that.")
			return
		}
		if err != nil {
			slog.Error("change user name", "err", err)
			http.Error(w, "saving failed", http.StatusInternalServerError)
			return
		}
		slog.Info("user name changed", "user", u.ID)
		done("You now sign in as "+name+".", "signin")
	case "password":
		cur, pw, pw2 := r.PostFormValue("current"), r.PostFormValue("password"), r.PostFormValue("password2")
		if u.HasPassword {
			_, hash, err := s.Store.UserByName(ctx, u.Username)
			if err != nil || bcrypt.CompareHashAndPassword([]byte(hash), []byte(cur)) != nil {
				fail("password", "Your current password is wrong.")
				return
			}
		}
		if msg := checkPassword(pw, pw2); msg != "" {
			fail("password", msg)
			return
		}
		if err := s.setPassword(r, u.ID, pw); err != nil {
			fail("password", err.Error())
			return
		}
		done("Password changed.", "password")
	case "delete":
		if f("confirm") != u.Username {
			fail("delete", "Type your user name to confirm.")
			return
		}
		err := s.Store.DeleteUser(ctx, u.ID)
		if errors.Is(err, store.ErrLastAdmin) {
			fail("delete", "You are the only admin. Make someone else admin first.")
			return
		}
		if err != nil {
			slog.Error("delete account", "err", err)
			http.Error(w, "deleting failed", http.StatusInternalServerError)
			return
		}
		slog.Info("account deleted by its owner", "user", u.Username)
		if err := s.sm.Destroy(ctx); err != nil {
			slog.Error("logout", "err", err)
		}
		http.Redirect(w, r, "login", http.StatusSeeOther)
	default:
		http.Error(w, "unknown action", http.StatusBadRequest)
	}
}

// checkPassword returns why a new password can't be used, or "".
func checkPassword(pw, pw2 string) string {
	switch {
	case len([]rune(pw)) < minPassword:
		return "The password needs at least " + strconv.Itoa(minPassword) + " characters."
	case pw != pw2:
		return "The two passwords don't match."
	}
	return ""
}

func (s *Server) setPassword(r *http.Request, id int64, pw string) error {
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		return errors.New("that password can't be used (at most 72 bytes)")
	}
	return s.Store.SetPassword(r.Context(), id, string(hash))
}

// --- admin: accounts ---

type usersView struct {
	shell
	Me      int64
	People  []person
	Sel     *person // the person whose panel is open (users?u=ID)
	New     bool    // the add-account panel is open (users?new=1)
	Errors  map[string]string
	Done    string
	Min     int
	SignUp  bool
	OIDC    bool
	SSOName string
	NewUser struct{ Username, Name, Role string }

	// tiles
	Admins, ActiveWeek int
	NeverIn            []string // names of people who never signed in
	Load               *usersLoad
}

// person is one account with what an admin wants to know at a glance.
type person struct {
	store.User
	Commutes, Paused int
	Calls, Pct       int    // requests on the busiest day of the most loaded provider, and that as % of its cap
	Seen             string // "Today 08:12", "Yesterday", "Wed 2 Dec"; "" = never
	Recent           bool   // seen in the last 7 days
	Tokens           int
	TokenUsed        string // when a token last read data, "" = never
}

// SeenPhrase is the last visit as a phrase: "seen today 08:12", "seen Wed 2 Dec", "never signed in".
func (p person) SeenPhrase() string {
	switch {
	case p.Seen == "":
		return "never signed in"
	case strings.HasPrefix(p.Seen, "Today"), p.Seen == "Yesterday":
		return "seen " + strings.ToLower(p.Seen)
	}
	return "seen " + p.Seen
}

// Initials for the person's avatar.
func (p person) Initials() string { return initials(p.Name()) }

// usersLoad is the projected requests of everyone on the busiest day of the provider closest to its cap.
type usersLoad struct {
	Provider       string
	Calls, Cap     int
	Pct            int
	Level, PeakDay string
}

func (s *Server) usersGet(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	v := &usersView{Done: q.Get("done"), New: q.Get("new") != ""}
	if id, err := strconv.ParseInt(q.Get("u"), 10, 64); err == nil {
		v.Sel = &person{User: store.User{ID: id}}
	}
	s.renderUsers(w, r, http.StatusOK, v)
}

// seenLabel says when, relative to now: "Today 08:12", "Yesterday", else the date.
func seenLabel(t, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	t = t.In(now.Location())
	switch daysAhead(time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, now.Location()), now) {
	case 0:
		return "Today " + t.Format("15:04")
	case -1:
		return "Yesterday"
	}
	return fmtDate(t, now, false)
}

func (s *Server) renderUsers(w http.ResponseWriter, r *http.Request, code int, v *usersView) {
	ctx := r.Context()
	cfg := s.Live.Get()
	v.shell, v.Me, v.Min, v.SignUp, v.OIDC, v.SSOName = s.frame(r, "users"), uid(r), minPassword, cfg.SignUp, cfg.OIDCEnabled(), cfg.OIDCName
	if v.Errors == nil {
		v.Errors = map[string]string{}
	}
	fail := func(err error) {
		slog.Error("users", "err", err)
		http.Error(w, "loading accounts failed", http.StatusInternalServerError)
	}
	us, err := s.Store.Users(ctx)
	if err != nil {
		fail(err)
		return
	}
	all, err := s.Store.Commutes(ctx)
	if err != nil {
		fail(err)
		return
	}
	now := s.now().In(cfg.Location)

	// The provider closest to its cap on its busiest day, and each person's part of that day.
	var peak *collector.Budget
	bs := collector.Budgets(cfg, all)
	for i := range bs {
		if peak == nil || bs[i].Peak*max(peak.Cap, 1) > peak.Peak*max(bs[i].Cap, 1) {
			peak = &bs[i]
		}
	}
	if peak != nil {
		v.Load = &usersLoad{Provider: providerName(peak.Provider), Calls: peak.Peak, Cap: peak.Cap, PeakDay: peak.PeakDay.String(), Level: "ok"}
		v.Load.Pct = pct(peak.Peak, peak.Cap)
		if peak.Over() {
			v.Load.Level = "over"
		} else if v.Load.Pct >= 80 {
			v.Load.Level = "warn"
		}
	}
	mine := map[int64][]store.Commute{}
	for _, c := range all {
		mine[c.UserID] = append(mine[c.UserID], c)
	}
	for _, u := range us {
		p := person{User: u, Seen: seenLabel(u.LastSeen, now), Recent: !u.LastSeen.IsZero() && now.Sub(u.LastSeen) < 7*24*time.Hour}
		for _, c := range mine[u.ID] {
			p.Commutes++
			if !c.Enabled {
				p.Paused++
			}
		}
		if peak != nil {
			for _, b := range collector.Budgets(cfg, mine[u.ID]) {
				if b.Provider == peak.Provider {
					p.Calls = b.PerDay[peak.PeakDay]
				}
			}
			p.Pct = pct(p.Calls, peak.Cap)
		}
		if u.Admin() {
			v.Admins++
		}
		if p.Recent {
			v.ActiveWeek++
		}
		if u.LastSeen.IsZero() {
			v.NeverIn = append(v.NeverIn, u.Name())
		}
		if v.Sel != nil && v.Sel.ID == u.ID {
			ts, err := s.Store.Tokens(ctx, u.ID)
			if err != nil {
				fail(err)
				return
			}
			p.Tokens = len(ts)
			var last time.Time
			for _, t := range ts {
				if t.LastUsed.After(last) {
					last = t.LastUsed
				}
			}
			p.TokenUsed = strings.ToLower(seenLabel(last, now))
			sel := p
			v.Sel = &sel
		}
		v.People = append(v.People, p)
	}
	if v.Sel != nil && v.Sel.Username == "" { // unknown id
		v.Sel = nil
	}
	if v.Sel != nil {
		v.New = false
	}
	render(w, usersPage, code, v)
}

func pct(n, cap int) int {
	if cap <= 0 {
		if n > 0 {
			return 100
		}
		return 0
	}
	return min(100, n*100/cap)
}

func (s *Server) usersPost(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	f := func(k string) string { return strings.TrimSpace(r.PostFormValue(k)) }
	v := &usersView{Errors: map[string]string{}}
	fail := func(field, msg string) {
		v.Errors[field] = msg
		if id, err := strconv.ParseInt(field, 10, 64); err == nil {
			v.Sel = &person{User: store.User{ID: id}}
		} else {
			v.New = true
		}
		s.renderUsers(w, r, http.StatusUnprocessableEntity, v)
	}
	// done goes back to the list, or to the person's panel when they are still there
	done := func(msg string, id int64) {
		q := url.Values{"done": {msg}}
		if id != 0 {
			q.Set("u", strconv.FormatInt(id, 10))
		}
		http.Redirect(w, r, "users?"+q.Encode(), http.StatusSeeOther)
	}
	if f("action") == "create" {
		v.NewUser.Username, v.NewUser.Name, v.NewUser.Role = f("username"), f("name"), f("role")
		switch {
		case v.NewUser.Username == "" || len(v.NewUser.Username) > 64:
			fail("create", "Pick a user name (up to 64 characters).")
			return
		case len([]rune(v.NewUser.Name)) > 64:
			fail("create", "Keep the display name to 64 characters.")
			return
		}
		if msg := checkPassword(r.PostFormValue("password"), r.PostFormValue("password2")); msg != "" {
			fail("create", msg)
			return
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(r.PostFormValue("password")), bcrypt.DefaultCost)
		if err != nil {
			fail("create", "That password can't be used (at most 72 bytes).")
			return
		}
		nu := store.User{Username: v.NewUser.Username, DisplayName: v.NewUser.Name, Role: v.NewUser.Role}
		_, err = s.Store.CreateUser(ctx, nu, string(hash), false)
		if errors.Is(err, store.ErrUserExists) {
			fail("create", "That user name is taken.")
			return
		}
		if err != nil {
			slog.Error("create user", "err", err)
			http.Error(w, "creating the account failed", http.StatusInternalServerError)
			return
		}
		slog.Info("account created by admin", "user", v.NewUser.Username, "role", v.NewUser.Role)
		msg := nu.Name() + " can sign in now"
		if nu.Name() != nu.Username {
			msg += " as " + nu.Username
		}
		done(msg+". Pass on the password; they can change it on their profile.", 0)
		return
	}

	id, err := strconv.ParseInt(f("id"), 10, 64)
	if err != nil {
		http.Error(w, "bad account id", http.StatusBadRequest)
		return
	}
	u, err := s.Store.User(ctx, id)
	if err != nil {
		http.Redirect(w, r, "users", http.StatusSeeOther)
		return
	}
	key := strconv.FormatInt(id, 10)
	switch f("action") {
	case "password":
		if msg := checkPassword(r.PostFormValue("password"), r.PostFormValue("password")); msg != "" {
			fail(key, msg)
			return
		}
		if err := s.setPassword(r, id, r.PostFormValue("password")); err != nil {
			fail(key, err.Error())
			return
		}
		slog.Info("password reset by admin", "user", u.Username)
		done("New password set for "+u.Name()+".", id)
	case "role":
		role := store.RoleUser
		if !u.Admin() {
			role = store.RoleAdmin
		}
		err := s.Store.SetRole(ctx, id, role)
		if errors.Is(err, store.ErrLastAdmin) {
			fail(key, "This is the only admin. Make someone else admin first.")
			return
		}
		if err != nil {
			slog.Error("set role", "err", err)
			http.Error(w, "saving failed", http.StatusInternalServerError)
			return
		}
		slog.Info("role changed", "user", u.Username, "role", role)
		done(u.Name()+" is now "+map[string]string{store.RoleAdmin: "an admin", store.RoleUser: "a user"}[role]+".", id)
	case "unlink":
		if !u.HasPassword {
			fail(key, "Set a password first, or this account can't sign in any more.")
			return
		}
		if err := s.Store.LinkSSO(ctx, id, ""); err != nil {
			slog.Error("unlink sso", "err", err)
			http.Error(w, "saving failed", http.StatusInternalServerError)
			return
		}
		done("Single sign-on unlinked from "+u.Name()+".", id)
	case "delete":
		if id == uid(r) {
			fail(key, "Delete your own account from your profile.")
			return
		}
		err := s.Store.DeleteUser(ctx, id)
		if errors.Is(err, store.ErrLastAdmin) {
			fail(key, "This is the only admin.")
			return
		}
		if err != nil {
			slog.Error("delete user", "err", err)
			http.Error(w, "deleting failed", http.StatusInternalServerError)
			return
		}
		slog.Info("account deleted by admin", "user", u.Username)
		done(u.Name()+"'s account and commutes deleted.", 0)
	default:
		http.Error(w, "unknown action", http.StatusBadRequest)
	}
}
