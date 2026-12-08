// Package store keeps every API response in SQLite for long-term analysis.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS samples (
	id                INTEGER PRIMARY KEY,
	fetched_at        TEXT    NOT NULL, -- UTC RFC3339, when we asked
	departure_at      TEXT    NOT NULL, -- UTC RFC3339, departure the answer is for
	local_date        TEXT    NOT NULL, -- YYYY-MM-DD in COMMUTE_TZ
	weekday           INTEGER NOT NULL, -- 0=Sun .. 6=Sat
	slot              TEXT    NOT NULL, -- HH:MM local departure
	kind              TEXT    NOT NULL, -- observed (live, leave now) | predicted (future departure)
	direction         TEXT    NOT NULL, -- legacy (to_work | to_home); empty since commutes
	provider          TEXT    NOT NULL, -- google | tomtom
	duration_s        INTEGER,
	static_duration_s INTEGER,
	distance_m        INTEGER,
	polyline          TEXT,
	raw               TEXT,             -- provider response body, verbatim
	error             TEXT,
	commute_id        INTEGER,          -- commutes.id the sample was taken for
	origin            TEXT,             -- route the sample was taken for, so an address change
	destination       TEXT,             -- starts a fresh curve instead of mixing two routes
	traffic_known     INTEGER           -- 1: the provider reported slowdowns (rows in slowdowns, none = clear road)
);
CREATE INDEX IF NOT EXISTS samples_lookup ON samples(provider, kind, direction, local_date);

-- one row per trip the user wants optimised (home -> work, work -> home, home -> football, ...)
CREATE TABLE IF NOT EXISTS commutes (
	id                INTEGER PRIMARY KEY,
	name              TEXT    NOT NULL,
	origin            TEXT    NOT NULL, -- "lat,lon" or free text
	origin_label      TEXT    NOT NULL DEFAULT '',
	destination       TEXT    NOT NULL,
	destination_label TEXT    NOT NULL DEFAULT '',
	weekdays          TEXT    NOT NULL, -- Mon,Tue,...
	departure_window  TEXT    NOT NULL, -- HH:MM-HH:MM departures
	target_arrival    TEXT    NOT NULL DEFAULT '', -- HH:MM or empty
	provider          TEXT    NOT NULL DEFAULT '', -- google | tomtom | empty = every configured one
	enabled           INTEGER NOT NULL DEFAULT 1,
	position          INTEGER NOT NULL DEFAULT 0,
	user_id           INTEGER,          -- owner
	place             TEXT    NOT NULL DEFAULT '', -- name of the route in the sidebar; empty = derived
	every_min         INTEGER NOT NULL DEFAULT 0,  -- sample every N minutes; 0 = the app's step
	public            INTEGER NOT NULL DEFAULT 0   -- shown on the public report (when that is on)
);

-- per-weekday departure window and arrival target of a commute with "different times per day"
CREATE TABLE IF NOT EXISTS commute_days (
	commute_id       INTEGER NOT NULL,
	weekday          INTEGER NOT NULL, -- 0=Sun .. 6=Sat
	departure_window TEXT    NOT NULL,
	target_arrival   TEXT    NOT NULL DEFAULT '',
	PRIMARY KEY(commute_id, weekday)
);

CREATE TABLE IF NOT EXISTS api_calls (
	day      TEXT NOT NULL,
	provider TEXT NOT NULL,
	n        INTEGER NOT NULL,
	PRIMARY KEY(day, provider)
);

CREATE TABLE IF NOT EXISTS roadworks (
	identifier  TEXT PRIMARY KEY,
	road        TEXT NOT NULL,
	title       TEXT,
	subtitle    TEXT,
	description TEXT,
	lat         REAL,
	lon         REAL,
	start_ts    TEXT,
	distance_m  REAL,           -- distance to the route when last seen
	first_seen  TEXT NOT NULL,  -- UTC RFC3339
	last_seen   TEXT NOT NULL,
	raw         TEXT
);

-- stretches of a sampled route where traffic was slower than free flow (TomTom)
CREATE TABLE IF NOT EXISTS slowdowns (
	sample_id INTEGER NOT NULL,
	category  TEXT    NOT NULL, -- JAM | ROAD_WORK | ROAD_CLOSURE | OTHER
	delay_s   INTEGER NOT NULL,
	speed_kmh INTEGER,
	polyline  TEXT    NOT NULL
);
CREATE INDEX IF NOT EXISTS slowdowns_sample ON slowdowns(sample_id);

-- roadworks lying on a commute's route in its driving direction, refreshed by each sweep
CREATE TABLE IF NOT EXISTS roadwork_routes (
	identifier TEXT    NOT NULL,
	commute_id INTEGER NOT NULL,
	overlap_m  REAL    NOT NULL,
	PRIMARY KEY(identifier, commute_id)
);

-- one-off drives on one day, checked as the day comes closer (Trips page)
CREATE TABLE IF NOT EXISTS trips (
	id                INTEGER PRIMARY KEY,
	user_id           INTEGER NOT NULL,
	commute_id        INTEGER,          -- the commute it was planned from, if any
	name              TEXT    NOT NULL,
	origin            TEXT    NOT NULL,
	origin_label      TEXT    NOT NULL DEFAULT '',
	destination       TEXT    NOT NULL,
	destination_label TEXT    NOT NULL DEFAULT '',
	day               TEXT    NOT NULL, -- YYYY-MM-DD in COMMUTE_TZ
	departure_window  TEXT    NOT NULL, -- HH:MM-HH:MM
	created_at        TEXT    NOT NULL, -- UTC RFC3339
	last_check        TEXT    NOT NULL DEFAULT '', -- UTC RFC3339 of the last forecast check
	note              TEXT    NOT NULL DEFAULT ''  -- why the last check was held back or failed
);

-- a trip's answers: forecasts per start (predicted) and live drive times on the day (observed)
CREATE TABLE IF NOT EXISTS trip_samples (
	id         INTEGER PRIMARY KEY,
	trip_id    INTEGER NOT NULL,
	check_at   TEXT    NOT NULL, -- UTC RFC3339 when the check ran; groups one forecast
	kind       TEXT    NOT NULL, -- predicted | observed
	provider   TEXT    NOT NULL,
	slot       TEXT    NOT NULL, -- HH:MM local start
	duration_s INTEGER,
	distance_m INTEGER,
	polyline   TEXT,
	error      TEXT
);
CREATE INDEX IF NOT EXISTS trip_samples_trip ON trip_samples(trip_id);

-- values saved from the settings page; override the built-in defaults
CREATE TABLE IF NOT EXISTS settings (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS users (
	id            INTEGER PRIMARY KEY,
	username      TEXT NOT NULL UNIQUE COLLATE NOCASE,
	password_hash TEXT NOT NULL, -- bcrypt; empty for a single sign-on account without password
	created_at    TEXT NOT NULL,
	role          TEXT NOT NULL DEFAULT 'user', -- admin | user
	display_name  TEXT NOT NULL DEFAULT '',
	sso           TEXT UNIQUE,                  -- single sign-on identity linked to the account
	time_format   TEXT NOT NULL DEFAULT 'auto', -- auto | 24 | 12
	units         TEXT NOT NULL DEFAULT 'metric', -- metric | imperial
	last_seen     TEXT                          -- UTC RFC3339 of the last signed-in visit; NULL = never
);

-- web sessions, managed by alexedwards/scs (sqlite3store layout)
CREATE TABLE IF NOT EXISTS sessions (
	token  TEXT PRIMARY KEY,
	data   BLOB NOT NULL,
	expiry REAL NOT NULL
);
CREATE INDEX IF NOT EXISTS sessions_expiry_idx ON sessions(expiry);

-- the last outcome of each background job and key check, for the Settings overview
CREATE TABLE IF NOT EXISTS runs (
	name   TEXT PRIMARY KEY, -- roadworks | check:google | check:tomtom
	at     TEXT    NOT NULL, -- UTC RFC3339
	ok     INTEGER NOT NULL,
	detail TEXT    NOT NULL
);

-- read-only API tokens; only the SHA-256 of a token is kept
CREATE TABLE IF NOT EXISTS api_tokens (
	id         INTEGER PRIMARY KEY,
	name       TEXT NOT NULL,
	hash       TEXT NOT NULL UNIQUE, -- hex SHA-256 of the token
	hint       TEXT NOT NULL,        -- last characters, to tell tokens apart
	created_at TEXT NOT NULL,        -- UTC RFC3339
	last_used  TEXT,                 -- UTC RFC3339
	user_id    INTEGER               -- owner; the token reads only their data
);

-- requests per API token per UTC day, so the profile can show which tokens are still in use
CREATE TABLE IF NOT EXISTS token_uses (
	token_id INTEGER NOT NULL,
	day      TEXT    NOT NULL, -- YYYY-MM-DD, UTC
	n        INTEGER NOT NULL,
	PRIMARY KEY (token_id, day)
);
`

type Store struct {
	db *sql.DB
	ro *sql.DB // read-only handle for API queries, see query.go
}

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // SQLite: one writer; keeps things simple and safe
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema: %w", err)
	}
	st := &Store{db: db}
	if err := st.migrate(context.Background()); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if st.ro, err = openReadOnly(path); err != nil {
		db.Close()
		return nil, fmt.Errorf("read-only handle: %w", err)
	}
	return st, nil
}

func (s *Store) Close() error {
	s.ro.Close()
	return s.db.Close()
}

// DB exposes the handle for the session store.
func (s *Store) DB() *sql.DB { return s.db }

type Sample struct {
	FetchedAt, DepartureAt time.Time
	LocalDate              string
	Weekday                time.Weekday
	Slot                   string
	Kind                   string
	Provider               string
	CommuteID              int64
	Origin, Destination    string
	DurationS              int
	StaticDurationS        int
	DistanceM              int
	Polyline               string
	Raw                    []byte
	Error                  string
	Traffic                []Slowdown
	TrafficKnown           bool
}

// Slowdown is one slow stretch of a sampled route.
type Slowdown struct {
	Category string
	DelayS   int
	SpeedKmh int
	Polyline string
}

func nullInt(v int) any {
	if v == 0 {
		return nil
	}
	return v
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullInt64(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}

func (s *Store) InsertSample(ctx context.Context, x Sample) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var known any
	if x.TrafficKnown {
		known = 1
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO samples
		(fetched_at, departure_at, local_date, weekday, slot, kind, direction, provider,
		 duration_s, static_duration_s, distance_m, polyline, raw, error, commute_id, origin, destination, traffic_known)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		x.FetchedAt.UTC().Format(time.RFC3339), x.DepartureAt.UTC().Format(time.RFC3339),
		x.LocalDate, int(x.Weekday), x.Slot, x.Kind, "", x.Provider,
		nullInt(x.DurationS), nullInt(x.StaticDurationS), nullInt(x.DistanceM),
		x.Polyline, string(x.Raw), x.Error, nullInt64(x.CommuteID), x.Origin, x.Destination, known)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	for _, sd := range x.Traffic {
		if _, err := tx.ExecContext(ctx, `INSERT INTO slowdowns(sample_id, category, delay_s, speed_kmh, polyline) VALUES (?,?,?,?,?)`,
			id, sd.Category, sd.DelayS, nullInt(sd.SpeedKmh), sd.Polyline); err != nil {
			return err
		}
	}
	return tx.Commit()
}

var ErrCapReached = errors.New("daily request cap reached")

// TakeCall reserves one API call for provider on day, failing once cap is reached.
func (s *Store) TakeCall(ctx context.Context, day, provider string, cap int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n int
	err = tx.QueryRowContext(ctx, `SELECT n FROM api_calls WHERE day=? AND provider=?`, day, provider).Scan(&n)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if n >= cap {
		return ErrCapReached
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO api_calls(day, provider, n) VALUES (?,?,1)
		ON CONFLICT(day, provider) DO UPDATE SET n = n + 1`, day, provider); err != nil {
		return err
	}
	return tx.Commit()
}

// Point is one successful sample, as used by the report.
type Point struct {
	LocalDate string
	Weekday   time.Weekday
	Slot      string
	DurationS int
}

// Points returns the successful samples of one commute, for its current route only:
// samples taken before an address change stay in the database but no longer count.
func (s *Store) Points(ctx context.Context, c Commute, provider, kind string) ([]Point, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT local_date, weekday, slot, duration_s
		FROM samples WHERE commute_id=? AND origin=? AND destination=? AND provider=? AND kind=?
		AND duration_s IS NOT NULL ORDER BY local_date, slot`, c.ID, c.Origin, c.Destination, provider, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Point
	for rows.Next() {
		var p Point
		var wd int
		if err := rows.Scan(&p.LocalDate, &wd, &p.Slot, &p.DurationS); err != nil {
			return nil, err
		}
		p.Weekday = time.Weekday(wd)
		out = append(out, p)
	}
	return out, rows.Err()
}

// Providers lists providers that have data, most samples first.
func (s *Store) Providers(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT provider FROM samples GROUP BY provider ORDER BY COUNT(*) DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// RecentPolylines returns route polylines seen since t (any provider or commute), deduplicated.
func (s *Store) RecentPolylines(ctx context.Context, since time.Time) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT polyline FROM samples
		WHERE fetched_at >= ? AND polyline IS NOT NULL AND polyline != ''`, since.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

type Roadwork struct {
	Identifier, Road, Title, Subtitle, Description string
	Lat, Lon                                       float64
	StartTS                                        string
	DistanceM                                      float64
	FirstSeen, LastSeen                            time.Time
	Raw                                            []byte
}

func (s *Store) UpsertRoadwork(ctx context.Context, r Roadwork) error {
	now := r.LastSeen.UTC().Format(time.RFC3339)
	_, err := s.db.ExecContext(ctx, `INSERT INTO roadworks
		(identifier, road, title, subtitle, description, lat, lon, start_ts, distance_m, first_seen, last_seen, raw)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(identifier) DO UPDATE SET
			title=excluded.title, subtitle=excluded.subtitle, description=excluded.description,
			lat=excluded.lat, lon=excluded.lon, start_ts=excluded.start_ts,
			distance_m=excluded.distance_m, last_seen=excluded.last_seen, raw=excluded.raw`,
		r.Identifier, r.Road, r.Title, r.Subtitle, r.Description, r.Lat, r.Lon, r.StartTS,
		r.DistanceM, now, now, string(r.Raw))
	return err
}

// Roadworks returns entries last seen at or after since, newest first-seen first.
func (s *Store) Roadworks(ctx context.Context, since time.Time) ([]Roadwork, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT identifier, road, title, subtitle, description,
		lat, lon, start_ts, distance_m, first_seen, last_seen, COALESCE(raw, '')
		FROM roadworks WHERE last_seen >= ? ORDER BY first_seen DESC`, since.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Roadwork
	for rows.Next() {
		var r Roadwork
		var fs, ls string
		var start, title, sub, desc sql.NullString
		var raw string
		if err := rows.Scan(&r.Identifier, &r.Road, &title, &sub, &desc, &r.Lat, &r.Lon,
			&start, &r.DistanceM, &fs, &ls, &raw); err != nil {
			return nil, err
		}
		r.Raw = []byte(raw)
		r.Title, r.Subtitle, r.Description, r.StartTS = title.String, sub.String, desc.String, start.String
		r.FirstSeen, _ = time.Parse(time.RFC3339, fs)
		r.LastSeen, _ = time.Parse(time.RFC3339, ls)
		out = append(out, r)
	}
	return out, rows.Err()
}

// ExportRows streams all samples without raw bodies or addresses.
func (s *Store) ExportRows(ctx context.Context, uid int64, fn func(rec []string) error) error {
	rows, err := s.db.QueryContext(ctx, `SELECT s.fetched_at, s.departure_at, s.local_date, s.weekday, s.slot, s.kind,
		COALESCE(s.commute_id,''), COALESCE(c.name,''), s.provider, COALESCE(s.duration_s,''),
		COALESCE(s.static_duration_s,''), COALESCE(s.distance_m,''), COALESCE(s.error,'')
		FROM samples s JOIN commutes c ON c.id = s.commute_id WHERE c.user_id = ? ORDER BY s.id`, uid)
	if err != nil {
		return err
	}
	defer rows.Close()
	if err := fn([]string{"fetched_at", "departure_at", "local_date", "weekday", "slot", "kind",
		"commute_id", "commute", "provider", "duration_s", "static_duration_s", "distance_m", "error"}); err != nil {
		return err
	}
	rec := make([]string, 13)
	ptrs := make([]any, 13)
	for i := range rec {
		ptrs[i] = &rec[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		if err := fn(rec); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Settings returns all values saved from the settings page.
func (s *Store) Settings(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

// SaveSettings sets the non-empty values and deletes the keys whose value is empty, in one transaction.
func (s *Store) SaveSettings(ctx context.Context, kv map[string]string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for k, v := range kv {
		if v == "" {
			_, err = tx.ExecContext(ctx, `DELETE FROM settings WHERE key=?`, k)
		} else {
			_, err = tx.ExecContext(ctx, `INSERT INTO settings(key, value) VALUES (?,?)
				ON CONFLICT(key) DO UPDATE SET value=excluded.value`, k, v)
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// NewRoadworks counts roadworks on a commute's route, still listed (last seen at or after since), that first appeared at or after newSince.
// The first day's sweep finds everything there already, so nothing from it counts as new.
func (s *Store) NewRoadworks(ctx context.Context, uid int64, since, newSince time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM roadworks WHERE last_seen >= ? AND first_seen >= ?
		AND identifier IN (SELECT r.identifier FROM roadwork_routes r JOIN commutes c ON c.id = r.commute_id WHERE c.user_id = ?)
		AND first_seen >= strftime('%Y-%m-%dT%H:%M:%SZ', (SELECT MIN(first_seen) FROM roadworks), '+1 day')`,
		since.UTC().Format(time.RFC3339), newSince.UTC().Format(time.RFC3339), uid).Scan(&n)
	return n, err
}
