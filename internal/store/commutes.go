package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/slots"
)

// Commute is one trip to optimise: where from, where to, on which days and in which departure window.
type Commute struct {
	ID                            int64
	Name                          string
	Origin, OriginLabel           string // "lat,lon" or free text; label as picked in the address search
	Destination, DestinationLabel string
	Weekdays                      []time.Weekday
	Window                        slots.Window
	Target                        slots.Clock // latest acceptable arrival, when HasTarget
	HasTarget                     bool
	Provider                      string // google | tomtom | "" = every configured provider
	Enabled                       bool
	Position                      int
}

// Ready reports whether the commute can be sampled (it may still be paused).
func (c Commute) Ready() bool { return c.Origin != "" && c.Destination != "" && len(c.Weekdays) > 0 }

var dayAbbr = [...]string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}

// WeekdayList is the stored form of days, Monday first.
func WeekdayList(days []time.Weekday) string {
	var out []string
	for _, d := range []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday, time.Saturday, time.Sunday} {
		if slots.HasDay(days, d) {
			out = append(out, dayAbbr[d])
		}
	}
	return strings.Join(out, ",")
}

const commuteCols = `id, name, origin, origin_label, destination, destination_label, weekdays, departure_window, target_arrival, provider, enabled, position`

func scanCommute(sc interface{ Scan(...any) error }) (Commute, error) {
	var c Commute
	var days, win, target string
	var enabled int
	if err := sc.Scan(&c.ID, &c.Name, &c.Origin, &c.OriginLabel, &c.Destination, &c.DestinationLabel,
		&days, &win, &target, &c.Provider, &enabled, &c.Position); err != nil {
		return c, err
	}
	c.Enabled = enabled != 0
	c.Weekdays, _ = slots.ParseWeekdays(days) // validated on save
	c.Window, _ = slots.ParseWindow(win)
	if target != "" {
		if t, err := slots.ParseClock(target); err == nil {
			c.Target, c.HasTarget = t, true
		}
	}
	return c, nil
}

// Commutes lists every commute in display order.
func (s *Store) Commutes(ctx context.Context) ([]Commute, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+commuteCols+` FROM commutes ORDER BY position, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Commute
	for rows.Next() {
		c, err := scanCommute(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ErrNoCommute is returned for an unknown commute id.
var ErrNoCommute = errors.New("no such commute")

func (s *Store) Commute(ctx context.Context, id int64) (Commute, error) {
	c, err := scanCommute(s.db.QueryRowContext(ctx, `SELECT `+commuteCols+` FROM commutes WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNoCommute
	}
	return c, err
}

func commuteArgs(c Commute) []any {
	target := ""
	if c.HasTarget {
		target = c.Target.String()
	}
	enabled := 0
	if c.Enabled {
		enabled = 1
	}
	return []any{c.Name, c.Origin, c.OriginLabel, c.Destination, c.DestinationLabel, WeekdayList(c.Weekdays),
		c.Window.String(), target, c.Provider, enabled}
}

// SaveCommute inserts c (ID 0, appended at the end) or updates it, and returns its id.
func (s *Store) SaveCommute(ctx context.Context, c Commute) (int64, error) {
	if c.ID == 0 {
		res, err := s.db.ExecContext(ctx, `INSERT INTO commutes(name, origin, origin_label, destination, destination_label,
			weekdays, departure_window, target_arrival, provider, enabled, position)
			VALUES (?,?,?,?,?,?,?,?,?,?, (SELECT COALESCE(MAX(position),0)+1 FROM commutes))`, commuteArgs(c)...)
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	}
	res, err := s.db.ExecContext(ctx, `UPDATE commutes SET name=?, origin=?, origin_label=?, destination=?, destination_label=?,
		weekdays=?, departure_window=?, target_arrival=?, provider=?, enabled=? WHERE id=?`, append(commuteArgs(c), c.ID)...)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, ErrNoCommute
	}
	return c.ID, nil
}

// DeleteCommute removes the commute. Its samples stay in the database and the CSV export.
func (s *Store) DeleteCommute(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM commutes WHERE id=?`, id)
	return err
}

// SampleCount is the number of successful observed samples per commute, for its current route.
func (s *Store) SampleCounts(ctx context.Context) (map[int64]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.id, COUNT(s.id) FROM commutes c
		JOIN samples s ON s.commute_id = c.id AND s.origin = c.origin AND s.destination = c.destination
		WHERE s.kind = 'observed' AND s.duration_s IS NOT NULL GROUP BY c.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// schemaVersion is bumped with each migration in migrate.
const schemaVersion = 3

// legacyRoute holds the settings keys of the single home <-> work route used before commutes,
// with the defaults they had, so a database that never saved them migrates like the app behaved.
var legacyRoute = map[string]string{
	"COMMUTE_HOME": "", "COMMUTE_HOME_LABEL": "", "COMMUTE_WORK": "", "COMMUTE_WORK_LABEL": "",
	"COMMUTE_WEEKDAYS": "Mon,Tue,Wed,Thu,Fri", "COMMUTE_MORNING": "05:00-09:00",
	"COMMUTE_EVENING": "15:30-19:30", "COMMUTE_TARGET_ARRIVAL": "08:30",
}

func (s *Store) migrate(ctx context.Context) error {
	var v int
	if err := s.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	if v >= schemaVersion {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if v < 1 {
		if err := migrateV1(ctx, tx); err != nil {
			return err
		}
	}
	if v < 2 {
		if err := migrateV2(ctx, tx); err != nil {
			return err
		}
	}
	if v < 3 {
		if err := migrateV3(ctx, tx); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, schemaVersion)); err != nil {
		return err
	}
	return tx.Commit()
}

// v3: samples record whether the provider reported slowdowns (a fresh database has the column already).
func migrateV3(ctx context.Context, tx *sql.Tx) error {
	cols, err := columns(ctx, tx, "samples")
	if err != nil || cols["traffic_known"] {
		return err
	}
	_, err = tx.ExecContext(ctx, `ALTER TABLE samples ADD COLUMN traffic_known INTEGER`)
	return err
}

func columns(ctx context.Context, tx *sql.Tx, table string) (map[string]bool, error) {
	have := map[string]bool{}
	rows, err := tx.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		have[n] = true
	}
	return have, rows.Err()
}

// legacyTZ was the built-in time zone before it was taken from the browser at sign-up.
const legacyTZ = "Europe/Berlin"

// v2: the time zone no longer has a built-in default. An install that already has an account or
// samples keeps the zone it ran with, so its slots and local dates don't shift.
func migrateV2(ctx context.Context, tx *sql.Tx) error {
	var used int
	if err := tx.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM users) + (SELECT COUNT(*) FROM samples)`).Scan(&used); err != nil {
		return err
	}
	if used == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO settings(key, value) VALUES ('COMMUTE_TZ', ?) ON CONFLICT(key) DO NOTHING`, legacyTZ)
	return err
}

// v1: samples are tagged with their commute and route; the home <-> work settings become two commutes.
func migrateV1(ctx context.Context, tx *sql.Tx) error {
	have, err := columns(ctx, tx, "samples")
	if err != nil {
		return err
	}
	for _, col := range []string{"commute_id INTEGER", "origin TEXT", "destination TEXT"} {
		if name, _, _ := strings.Cut(col, " "); !have[name] {
			if _, err := tx.ExecContext(ctx, `ALTER TABLE samples ADD COLUMN `+col); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS samples_commute ON samples(commute_id, provider, kind, local_date)`); err != nil {
		return err
	}

	get := func(k string) string {
		var val string
		if err := tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, k).Scan(&val); err == nil && strings.TrimSpace(val) != "" {
			return strings.TrimSpace(val)
		}
		return legacyRoute[k]
	}
	var commutes, untagged int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM commutes`).Scan(&commutes); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM samples WHERE commute_id IS NULL`).Scan(&untagged); err != nil {
		return err
	}
	home, work := get("COMMUTE_HOME"), get("COMMUTE_WORK")
	if commutes == 0 && (home != "" || work != "" || untagged > 0) {
		days, err := slots.ParseWeekdays(get("COMMUTE_WEEKDAYS"))
		if err != nil {
			days, _ = slots.ParseWeekdays(legacyRoute["COMMUTE_WEEKDAYS"])
		}
		window := func(k string) slots.Window {
			w, err := slots.ParseWindow(get(k))
			if err != nil {
				w, _ = slots.ParseWindow(legacyRoute[k])
			}
			return w
		}
		out := Commute{Name: "To work", Origin: home, OriginLabel: get("COMMUTE_HOME_LABEL"), Destination: work,
			DestinationLabel: get("COMMUTE_WORK_LABEL"), Weekdays: days, Window: window("COMMUTE_MORNING"), Enabled: true}
		if t, err := slots.ParseClock(get("COMMUTE_TARGET_ARRIVAL")); err == nil {
			out.Target, out.HasTarget = t, true
		}
		back := Commute{Name: "Back home", Origin: work, OriginLabel: out.DestinationLabel, Destination: home,
			DestinationLabel: out.OriginLabel, Weekdays: days, Window: window("COMMUTE_EVENING"), Enabled: true}
		for i, c := range []Commute{out, back} {
			res, err := tx.ExecContext(ctx, `INSERT INTO commutes(name, origin, origin_label, destination, destination_label,
				weekdays, departure_window, target_arrival, provider, enabled, position) VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
				append(commuteArgs(c), i+1)...)
			if err != nil {
				return err
			}
			id, _ := res.LastInsertId()
			dir := []string{"to_work", "to_home"}[i]
			// Samples never recorded their address; they belong to the route set when they were taken,
			// which the app cannot tell from the current one, so they are taken as the current route.
			if _, err := tx.ExecContext(ctx, `UPDATE samples SET commute_id=?, origin=?, destination=?
				WHERE commute_id IS NULL AND direction=?`, id, c.Origin, c.Destination, dir); err != nil {
				return err
			}
		}
	}
	for k := range legacyRoute {
		if _, err := tx.ExecContext(ctx, `DELETE FROM settings WHERE key=?`, k); err != nil {
			return err
		}
	}
	return nil
}
