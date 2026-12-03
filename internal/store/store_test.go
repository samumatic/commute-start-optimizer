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
		if _, err := st.Query(ctx, "SELECT traffic_known FROM samples", 1); err != nil { // v3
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
	id, err := st.SaveCommute(ctx, Commute{Name: "Football", Origin: "a", Destination: "b", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	c, err := st.Commute(ctx, id)
	if err != nil || c.Name != "Football" || c.Position != 1 {
		t.Fatalf("%+v %v", c, err)
	}
	if err := st.DeleteCommute(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Commute(ctx, id); err != ErrNoCommute {
		t.Fatalf("after delete: %v", err)
	}
}
