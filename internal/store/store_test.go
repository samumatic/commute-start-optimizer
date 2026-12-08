package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestSettings(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	if err := st.SaveSettings(ctx, map[string]string{"A": "1", "B": "2"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSettings(ctx, map[string]string{"A": "", "B": "3"}); err != nil {
		t.Fatal(err)
	}
	got, err := st.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["B"] != "3" {
		t.Fatalf("got %v", got)
	}
}

// A database from before commutes: one home <-> work route in settings, untagged samples.
func TestMigrateLegacyRoute(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE samples (id INTEGER PRIMARY KEY, fetched_at TEXT NOT NULL, departure_at TEXT NOT NULL,
			local_date TEXT NOT NULL, weekday INTEGER NOT NULL, slot TEXT NOT NULL, kind TEXT NOT NULL,
			direction TEXT NOT NULL, provider TEXT NOT NULL, duration_s INTEGER, static_duration_s INTEGER,
			distance_m INTEGER, polyline TEXT, raw TEXT, error TEXT)`,
		`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		`INSERT INTO settings VALUES ('COMMUTE_HOME','52.5,13.4'),('COMMUTE_HOME_LABEL','Home St 1'),
			('COMMUTE_WORK','48.1,11.6'),('COMMUTE_WEEKDAYS','Mon,Wed'),('COMMUTE_EVENING','16:00-18:00'),
			('COMMUTE_TARGET_ARRIVAL','08:15'),('COMMUTE_STEP','15m')`,
		`INSERT INTO samples(fetched_at, departure_at, local_date, weekday, slot, kind, direction, provider, duration_s)
			VALUES ('x','x','2026-12-02',3,'07:00','observed','to_work','google',3600),
			       ('x','x','2026-12-02',3,'17:00','observed','to_home','google',4000),
			       ('x','x','2026-12-02',3,'17:10','observed','to_home','google',4100)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	for range 2 { // the second open must not migrate again
		st, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		cs, err := st.Commutes(ctx)
		if err != nil || len(cs) != 2 {
			t.Fatalf("commutes %+v %v", cs, err)
		}
		w, h := cs[0], cs[1]
		if w.Name != "To work" || w.Origin != "52.5,13.4" || w.OriginLabel != "Home St 1" || w.Destination != "48.1,11.6" ||
			WeekdayList(w.Weekdays) != "Mon,Wed" || w.Window.From.String() != "05:00" || !w.HasTarget || w.Target.String() != "08:15" || !w.Enabled {
			t.Fatalf("to work %+v", w)
		}
		if h.Name != "Back home" || h.Origin != "48.1,11.6" || h.Destination != "52.5,13.4" || h.DestinationLabel != "Home St 1" ||
			h.Window.String() != "16:00-18:00" || h.HasTarget {
			t.Fatalf("back home %+v", h)
		}
		n, _ := st.SampleCounts(ctx)
		if n[w.ID] != 1 || n[h.ID] != 2 {
			t.Fatalf("counts %v", n)
		}
		if _, err := st.Query(ctx, 1, "SELECT traffic_known FROM samples", 1); err != nil { // v3
			t.Fatalf("traffic_known: %v", err)
		}
		saved, _ := st.Settings(ctx)
		// an install with data keeps the time zone it ran with (v2)
		if len(saved) != 2 || saved["COMMUTE_STEP"] != "15m" || saved["COMMUTE_TZ"] != "Europe/Berlin" {
			t.Fatalf("settings left %v", saved)
		}
		st.Close()
	}
}

func TestFreshDatabaseHasNoTimeZone(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if saved, _ := st.Settings(context.Background()); saved["COMMUTE_TZ"] != "" {
		t.Fatalf("fresh install got a zone: %v", saved)
	}
}

func TestFreshDatabaseHasNoCommutes(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	if cs, _ := st.Commutes(ctx); len(cs) != 0 {
		t.Fatalf("got %+v", cs)
	}
	a, b := newUser(t, st, "alice"), newUser(t, st, "bob")
	id, err := st.SaveCommute(ctx, Commute{UserID: a, Name: "Football", Origin: "a", Destination: "b", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	c, err := st.CommuteOf(ctx, a, id)
	if err != nil || c.Name != "Football" || c.Position != 1 {
		t.Fatalf("%+v %v", c, err)
	}
	if _, err := st.CommuteOf(ctx, b, id); err != ErrNoCommute {
		t.Fatalf("bob reads alice's commute: %v", err)
	}
	if _, err := st.SaveCommute(ctx, Commute{ID: id, UserID: b, Name: "Taken", Origin: "a", Destination: "b"}); err == nil {
		t.Fatal("bob saved over alice's commute")
	}
	if err := st.DeleteCommute(ctx, b, id); err != ErrNoCommute {
		t.Fatalf("bob deletes alice's commute: %v", err)
	}
	if _, err := st.CommuteOf(ctx, a, id); err != nil {
		t.Fatalf("bob deleted alice's commute: %v", err)
	}
	if err := st.DeleteCommute(ctx, a, id); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CommuteOf(ctx, a, id); err != ErrNoCommute {
		t.Fatalf("after delete: %v", err)
	}
}

// A v3 database as it ran in production: one local account, the same person signed in by single
// sign-on (a profile row), commutes and a token owned by nobody.
func TestMigrateV4Users(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v3.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		// back to the v3 shape
		`DROP INDEX IF EXISTS users_sso`,
		`DROP TABLE users`,
		`CREATE TABLE users (id INTEGER PRIMARY KEY, username TEXT NOT NULL UNIQUE COLLATE NOCASE,
			password_hash TEXT NOT NULL, created_at TEXT NOT NULL)`,
		`ALTER TABLE commutes DROP COLUMN user_id`, `ALTER TABLE commutes DROP COLUMN place`, `ALTER TABLE commutes DROP COLUMN every_min`, `ALTER TABLE commutes DROP COLUMN public`, `ALTER TABLE api_tokens DROP COLUMN user_id`,
		`DROP TABLE commute_days`,
		`CREATE TABLE profiles (user TEXT PRIMARY KEY, display_name TEXT NOT NULL)`,
		`PRAGMA user_version = 3`,
		`INSERT INTO users(username, password_hash, created_at) VALUES ('admin', 'h', '2026-01-01T00:00:00Z')`,
		`INSERT INTO profiles VALUES ('admin', 'Pat Example'), ('pat@example.com (SSO)', 'Pat Example')`,
		`INSERT INTO commutes(name, origin, destination, weekdays, departure_window, enabled, position)
			VALUES ('To work', '1,1', '2,2', 'Mon', '07:00-08:00', 1, 1), ('Back', '2,2', '1,1', 'Mon', '16:00-17:00', 1, 2)`,
		`INSERT INTO api_tokens(name, hash, hint, created_at) VALUES ('Car', 'abc', '…abcd', '2026-01-01T00:00:00Z')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()

	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	us, err := st.Users(ctx)
	if err != nil || len(us) != 1 {
		t.Fatalf("users %+v %v", us, err)
	}
	u := us[0]
	if !u.Admin() || u.DisplayName != "Pat Example" || u.SSO != "pat@example.com (SSO)" || !u.HasPassword {
		t.Fatalf("admin %+v", u)
	}
	var orphans int
	if err := st.db.QueryRow(`SELECT (SELECT COUNT(*) FROM commutes WHERE COALESCE(user_id,0) != ?) +
		(SELECT COUNT(*) FROM api_tokens WHERE COALESCE(user_id,0) != ?)`, u.ID, u.ID).Scan(&orphans); err != nil || orphans != 0 {
		t.Fatalf("rows not owned by the admin: %d %v", orphans, err)
	}
	cs, _ := st.CommutesOf(ctx, u.ID)
	if len(cs) != 2 {
		t.Fatalf("commutes %+v", cs)
	}
	// v8: the public report showed every commute before, so migrated ones stay public; SetPublic picks
	if !cs[0].Public || !cs[1].Public {
		t.Fatalf("migrated commutes not public: %+v", cs)
	}
	if err := st.SetPublic(ctx, u.ID, []int64{cs[1].ID}); err != nil {
		t.Fatal(err)
	}
	if cs, _ = st.CommutesOf(ctx, u.ID); cs[0].Public || !cs[1].Public {
		t.Fatalf("set public: %+v", cs)
	}
	// a new commute starts hidden, and saving one keeps its public flag
	nc := cs[0]
	nc.ID = 0
	if nc.ID, err = st.SaveCommute(ctx, nc); err != nil {
		t.Fatal(err)
	}
	if c, _ := st.CommuteOf(ctx, u.ID, nc.ID); c.Public {
		t.Fatal("new commute public")
	}
	if _, err := st.SaveCommute(ctx, cs[1]); err != nil {
		t.Fatal(err)
	}
	if c, _ := st.CommuteOf(ctx, u.ID, cs[1].ID); !c.Public {
		t.Fatal("editing a commute hid it")
	}
	// v5: the place name column is added and saved
	cs[0].Place = "Office"
	if _, err := st.SaveCommute(ctx, cs[0]); err != nil {
		t.Fatal(err)
	}
	if c, err := st.CommuteOf(ctx, u.ID, cs[0].ID); err != nil || c.Place != "Office" {
		t.Fatalf("place %+v %v", c, err)
	}
	var profiles int
	st.db.QueryRow(`SELECT COUNT(*) FROM sqlite_schema WHERE name='profiles'`).Scan(&profiles)
	if profiles != 0 {
		t.Fatal("profiles table left")
	}
}

func TestUserNameNeverEmail(t *testing.T) {
	for in, want := range map[User]string{
		{Username: "kim"}:                       "kim",
		{Username: "kim", DisplayName: "Kim L"}: "Kim L",
		{Username: "mira@example.org"}:          "mira",
		{Username: "@odd"}:                      "@odd",
	} {
		if got := in.Name(); got != want {
			t.Errorf("%+v: %q, want %q", in, got, want)
		}
	}
}
