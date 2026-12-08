package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/samumatic/wannlos/internal/holidays"
	"github.com/samumatic/wannlos/internal/slots"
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
	UserID                        int64
	Place                         string // the route's name in the sidebar (a pair shares one); empty = derived
	// PerDay holds each weekday's own times when they differ per day; nil = Window and Target on every day.
	PerDay map[time.Weekday]DayTimes
	// EveryMin samples the commute every N minutes, a multiple of the app's step; 0 = the step.
	// A coarser interval needs fewer requests; its departures sit on a grid from midnight.
	EveryMin int
	// Public shows the commute on the public report, when that is on. New commutes start hidden.
	Public bool
}

// Every is how often the commute is sampled: its own interval when coarser than the app's step.
func (c Commute) Every(step time.Duration) time.Duration {
	if e := time.Duration(c.EveryMin) * time.Minute; e > step {
		return e
	}
	return step
}

// Slots are the departures sampled on weekday d.
func (c Commute) Slots(d time.Weekday, step time.Duration) []slots.Clock {
	return c.grid(c.On(d).Window, step)
}

// SpanSlots are the departures over all days' windows together, the axis of the report's charts.
func (c Commute) SpanSlots(step time.Duration) []slots.Clock {
	return c.grid(c.Span(), step)
}

func (c Commute) grid(w slots.Window, step time.Duration) []slots.Clock {
	if e := c.Every(step); e > step {
		return w.Grid(e)
	}
	return w.Clocks(step)
}

// DayTimes is the departure window and arrival target of one weekday.
type DayTimes struct {
	Window    slots.Window
	Target    slots.Clock
	HasTarget bool
}

// On returns the times that apply on weekday d.
func (c Commute) On(d time.Weekday) DayTimes {
	if t, ok := c.PerDay[d]; ok {
		return t
	}
	return DayTimes{c.Window, c.Target, c.HasTarget}
}

// Span is the earliest start to the latest end of the departure windows over the commute's days.
func (c Commute) Span() slots.Window {
	if len(c.PerDay) == 0 {
		return c.Window
	}
	var out slots.Window
	first := true
	for _, d := range c.Weekdays {
		w := c.On(d).Window
		if first || w.From < out.From {
			out.From = w.From
		}
		if first || w.To > out.To {
			out.To = w.To
		}
		first = false
	}
	return out
}

// Holiday is the public holiday on day (a date in the commute's time zone) at either end of the
// route, "" on a normal day.
func (c Commute) Holiday(day time.Time) string {
	return holidays.Route(c.Origin, c.Destination).Holiday(day)
}

// Runs reports whether the commute drives on day: one of its weekdays and not a public holiday.
func (c Commute) Runs(day time.Time) bool {
	return slots.HasDay(c.Weekdays, day.Weekday()) && c.Holiday(day) == ""
}

// Workdays drops the points taken on public holidays, which would pass for unusually quick normal
// weekdays; dropped is how many went.
func (c Commute) Workdays(points []Point) (kept []Point, dropped int) {
	cal := holidays.Route(c.Origin, c.Destination)
	if len(cal.States) == 0 {
		return points, 0
	}
	kept = points[:0:0]
	for _, p := range points {
		if cal.HolidayOn(p.LocalDate) != "" {
			dropped++
			continue
		}
		kept = append(kept, p)
	}
	return kept, dropped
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

const commuteCols = `id, name, origin, origin_label, destination, destination_label, weekdays, departure_window, target_arrival, provider, enabled, position, COALESCE(user_id, 0), place, every_min, public`

func scanCommute(sc interface{ Scan(...any) error }) (Commute, error) {
	var c Commute
	var days, win, target string
	var enabled, public int
	if err := sc.Scan(&c.ID, &c.Name, &c.Origin, &c.OriginLabel, &c.Destination, &c.DestinationLabel,
		&days, &win, &target, &c.Provider, &enabled, &c.Position, &c.UserID, &c.Place, &c.EveryMin, &public); err != nil {
		return c, err
	}
	c.Enabled, c.Public = enabled != 0, public != 0
	c.Weekdays, _ = slots.ParseWeekdays(days) // validated on save
	c.Window, _ = slots.ParseWindow(win)
	if target != "" {
		if t, err := slots.ParseClock(target); err == nil {
			c.Target, c.HasTarget = t, true
		}
	}
	return c, nil
}

// Commutes lists every commute of every user in display order (for sampling).
func (s *Store) Commutes(ctx context.Context) ([]Commute, error) {
	return s.commutes(ctx, `SELECT `+commuteCols+` FROM commutes ORDER BY position, id`)
}

// SetPublic shows exactly the commutes in ids of user uid on the public report and hides the rest.
func (s *Store) SetPublic(ctx context.Context, uid int64, ids []int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE commutes SET public=0 WHERE user_id=?`, uid); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `UPDATE commutes SET public=1 WHERE id=? AND user_id=?`, id, uid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// CommutesOf lists one user's commutes in display order.
func (s *Store) CommutesOf(ctx context.Context, uid int64) ([]Commute, error) {
	return s.commutes(ctx, `SELECT `+commuteCols+` FROM commutes WHERE user_id=? ORDER BY position, id`, uid)
}

func (s *Store) commutes(ctx context.Context, q string, args ...any) ([]Commute, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	var out []Commute
	for rows.Next() {
		c, err := scanCommute(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].PerDay, err = s.perDay(ctx, out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Store) perDay(ctx context.Context, id int64) (map[time.Weekday]DayTimes, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT weekday, departure_window, target_arrival FROM commute_days WHERE commute_id=?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out map[time.Weekday]DayTimes
	for rows.Next() {
		var d int
		var win, target string
		if err := rows.Scan(&d, &win, &target); err != nil {
			return nil, err
		}
		var t DayTimes
		var perr error
		if t.Window, perr = slots.ParseWindow(win); perr != nil {
			continue
		}
		if target != "" {
			if c, err := slots.ParseClock(target); err == nil {
				t.Target, t.HasTarget = c, true
			}
		}
		if out == nil {
			out = map[time.Weekday]DayTimes{}
		}
		out[time.Weekday(d)] = t
	}
	return out, rows.Err()
}

// ErrNoCommute is returned for an unknown commute id, or one of another user.
var ErrNoCommute = errors.New("no such commute")

// CommuteOf returns one of the user's commutes.
func (s *Store) CommuteOf(ctx context.Context, uid, id int64) (Commute, error) {
	c, err := scanCommute(s.db.QueryRowContext(ctx, `SELECT `+commuteCols+` FROM commutes WHERE id=? AND user_id=?`, id, uid))
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNoCommute
	}
	if err != nil {
		return c, err
	}
	c.PerDay, err = s.perDay(ctx, c.ID)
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
		c.Window.String(), target, c.Provider, enabled, c.Place, c.EveryMin}
}

// SaveCommute inserts c (ID 0, appended at the end of its owner's list) or updates it when it
// belongs to c.UserID, and returns its id.
func (s *Store) SaveCommute(ctx context.Context, c Commute) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	id := c.ID
	if id == 0 {
		res, err := tx.ExecContext(ctx, `INSERT INTO commutes(name, origin, origin_label, destination, destination_label,
			weekdays, departure_window, target_arrival, provider, enabled, place, every_min, user_id, public, position)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?, (SELECT COALESCE(MAX(position),0)+1 FROM commutes))`, append(commuteArgs(c), nullInt64(c.UserID), boolInt(c.Public))...)
		if err != nil {
			return 0, err
		}
		if id, err = res.LastInsertId(); err != nil {
			return 0, err
		}
	} else {
		res, err := tx.ExecContext(ctx, `UPDATE commutes SET name=?, origin=?, origin_label=?, destination=?, destination_label=?,
			weekdays=?, departure_window=?, target_arrival=?, provider=?, enabled=?, place=?, every_min=? WHERE id=? AND user_id=?`, append(commuteArgs(c), c.ID, c.UserID)...)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return 0, ErrNoCommute
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM commute_days WHERE commute_id=?`, id); err != nil {
		return 0, err
	}
	for d, t := range c.PerDay {
		if !slots.HasDay(c.Weekdays, d) {
			continue
		}
		target := ""
		if t.HasTarget {
			target = t.Target.String()
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO commute_days(commute_id, weekday, departure_window, target_arrival) VALUES (?,?,?,?)`,
			id, int(d), t.Window.String(), target); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

// DeleteCommute removes one of the user's commutes with its samples.
func (s *Store) DeleteCommute(ctx context.Context, uid, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM commutes WHERE id=? AND user_id=?`, id, uid)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoCommute
	}
	for _, q := range []string{
		`DELETE FROM commute_days WHERE commute_id=?`,
		`DELETE FROM roadwork_routes WHERE commute_id=?`,
		`DELETE FROM slowdowns WHERE sample_id IN (SELECT id FROM samples WHERE commute_id=?)`,
		`DELETE FROM samples WHERE commute_id=?`,
	} {
		if _, err := tx.ExecContext(ctx, q, id); err != nil {
			return err
		}
	}
	return tx.Commit()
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
const schemaVersion = 8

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
	if v < 4 {
		if err := migrateV4(ctx, tx); err != nil {
			return err
		}
	}
	if v < 5 {
		if err := migrateV5(ctx, tx); err != nil {
			return err
		}
	}
	if v < 6 {
		if err := migrateV6(ctx, tx); err != nil {
			return err
		}
	}
	if v < 7 {
		if err := migrateV7(ctx, tx); err != nil {
			return err
		}
	}
	if v < 8 {
		if err := migrateV8(ctx, tx); err != nil {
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

// v5: commutes get an optional place name, the route's name in the sidebar (a fresh database has it).
func migrateV5(ctx context.Context, tx *sql.Tx) error {
	cols, err := columns(ctx, tx, "commutes")
	if err != nil || cols["place"] {
		return err
	}
	_, err = tx.ExecContext(ctx, `ALTER TABLE commutes ADD COLUMN place TEXT NOT NULL DEFAULT ''`)
	return err
}

// v6: accounts remember their last signed-in visit (a fresh database has the column).
func migrateV6(ctx context.Context, tx *sql.Tx) error {
	cols, err := columns(ctx, tx, "users")
	if err != nil || cols["last_seen"] {
		return err
	}
	_, err = tx.ExecContext(ctx, `ALTER TABLE users ADD COLUMN last_seen TEXT`)
	return err
}

// v7: commutes can be sampled less often than the app's step (a fresh database has the column).
func migrateV7(ctx context.Context, tx *sql.Tx) error {
	cols, err := columns(ctx, tx, "commutes")
	if err != nil || cols["every_min"] {
		return err
	}
	_, err = tx.ExecContext(ctx, `ALTER TABLE commutes ADD COLUMN every_min INTEGER NOT NULL DEFAULT 0`)
	return err
}

// v8: each commute says whether the public report shows it (a fresh database has the column). The
// public report showed every commute before, so the existing ones stay public; new ones start hidden.
func migrateV8(ctx context.Context, tx *sql.Tx) error {
	cols, err := columns(ctx, tx, "commutes")
	if err != nil || cols["public"] {
		return err
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE commutes ADD COLUMN public INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE commutes SET public=1`)
	return err
}

// v4: accounts get roles, display names and a single sign-on link; commutes and API tokens get an
// owner. Before, every signed-in person managed everything, so the existing commutes and tokens go
// to the first account, which becomes the admin. Single sign-on identities known by their display
// name become accounts (admins, as before), linked to the local account when that is unambiguous.
func migrateV4(ctx context.Context, tx *sql.Tx) error {
	for table, cols := range map[string][]string{
		"users": {"role TEXT NOT NULL DEFAULT 'user'", "display_name TEXT NOT NULL DEFAULT ''", "sso TEXT",
			"time_format TEXT NOT NULL DEFAULT 'auto'", "units TEXT NOT NULL DEFAULT 'metric'"},
		"commutes":   {"user_id INTEGER"},
		"api_tokens": {"user_id INTEGER"},
	} {
		have, err := columns(ctx, tx, table)
		if err != nil {
			return err
		}
		for _, col := range cols {
			if name, _, _ := strings.Cut(col, " "); !have[name] {
				if _, err := tx.ExecContext(ctx, `ALTER TABLE `+table+` ADD COLUMN `+col); err != nil {
					return err
				}
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `CREATE UNIQUE INDEX IF NOT EXISTS users_sso ON users(sso)`); err != nil {
		return err
	}
	var owner sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT MIN(id) FROM users`).Scan(&owner); err != nil {
		return err
	}
	if owner.Valid {
		for _, q := range []string{
			`UPDATE users SET role='admin' WHERE id=?`,
			`UPDATE commutes SET user_id=? WHERE user_id IS NULL`,
			`UPDATE api_tokens SET user_id=? WHERE user_id IS NULL`,
		} {
			if _, err := tx.ExecContext(ctx, q, owner.Int64); err != nil {
				return err
			}
		}
	}
	var profiles int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type='table' AND name='profiles'`).Scan(&profiles); err != nil {
		return err
	}
	if profiles == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET display_name = COALESCE((SELECT display_name FROM profiles p WHERE p.user = users.username), display_name)`); err != nil {
		return err
	}
	type ident struct{ key, name string }
	var ssos []ident
	rows, err := tx.QueryContext(ctx, `SELECT user, display_name FROM profiles WHERE user LIKE '% (SSO)' ORDER BY user`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var i ident
		if err := rows.Scan(&i.key, &i.name); err != nil {
			rows.Close()
			return err
		}
		ssos = append(ssos, i)
	}
	rows.Close()
	var locals int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&locals); err != nil {
		return err
	}
	for _, i := range ssos {
		login := strings.TrimSuffix(i.key, " (SSO)")
		var id int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE username=? AND sso IS NULL`, login).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) && locals == 1 && len(ssos) == 1 {
			id, err = owner.Int64, nil // one person, two ways in
		}
		switch {
		case err == nil:
			_, err = tx.ExecContext(ctx, `UPDATE users SET sso=? WHERE id=?`, i.key, id)
		case errors.Is(err, sql.ErrNoRows):
			name := login
			var taken int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE username=?`, name).Scan(&taken); err != nil {
				return err
			}
			if taken > 0 {
				name = i.key
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO users(username, password_hash, created_at, role, display_name, sso)
				VALUES (?, '', ?, 'admin', ?, ?)`, name, time.Now().UTC().Format(time.RFC3339), i.name, i.key)
		}
		if err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `DROP TABLE profiles`)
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
				weekdays, departure_window, target_arrival, provider, enabled, place, position) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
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
