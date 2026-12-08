package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/samumatic/wannlos/internal/slots"
)

// Trip is a one-off drive on one day: the app forecasts it when it is planned, again as the day
// comes closer, and checks live traffic on the day. Its answers live in trip_samples, apart from the
// commutes' samples, so a trip never mixes into a commute's curves.
type Trip struct {
	ID                            int64
	UserID                        int64
	CommuteID                     int64 // the commute it was planned from, 0 if none
	Name                          string
	Origin, OriginLabel           string
	Destination, DestinationLabel string
	Day                           string // YYYY-MM-DD in the app's time zone
	Window                        slots.Window
	Created                       time.Time
	LastCheck                     time.Time // the last forecast check that ran; zero = none yet
	Note                          string    // why the last check was held back or failed, "" when fine
}

// Date is the trip's day at midnight in loc.
func (t Trip) Date(loc *time.Location) time.Time {
	d, err := time.ParseInLocation("2006-01-02", t.Day, loc)
	if err != nil {
		return time.Time{}
	}
	return d
}

// TripSample is one answer for a trip: a forecast for a start (predicted) or a live drive time at a
// start on the day (observed).
type TripSample struct {
	TripID    int64
	CheckAt   time.Time // when the check ran; groups the answers of one forecast
	Kind      string    // predicted | observed
	Provider  string
	Slot      slots.Clock
	DurationS int
	DistanceM int
	Polyline  string
	Error     string
}

var ErrNoTrip = errors.New("no such trip")

const tripCols = `id, user_id, COALESCE(commute_id, 0), name, origin, origin_label, destination, destination_label,
	day, departure_window, created_at, last_check, note`

func scanTrip(sc interface{ Scan(...any) error }) (Trip, error) {
	var t Trip
	var win, created, last string
	if err := sc.Scan(&t.ID, &t.UserID, &t.CommuteID, &t.Name, &t.Origin, &t.OriginLabel, &t.Destination,
		&t.DestinationLabel, &t.Day, &win, &created, &last, &t.Note); err != nil {
		return t, err
	}
	t.Window, _ = slots.ParseWindow(win)
	t.Created, _ = time.Parse(time.RFC3339, created)
	if last != "" {
		t.LastCheck, _ = time.Parse(time.RFC3339, last)
	}
	return t, nil
}

func (s *Store) trips(ctx context.Context, q string, args ...any) ([]Trip, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+tripCols+` FROM trips `+q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Trip
	for rows.Next() {
		t, err := scanTrip(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// CreateTrip stores a new trip and returns its id.
func (s *Store) CreateTrip(ctx context.Context, t Trip) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO trips(user_id, commute_id, name, origin, origin_label, destination,
		destination_label, day, departure_window, created_at) VALUES (?,?,?,?,?,?,?,?,?,?)`,
		t.UserID, nullInt64(t.CommuteID), t.Name, t.Origin, t.OriginLabel, t.Destination, t.DestinationLabel, t.Day,
		t.Window.From.String()+"-"+t.Window.To.String(), t.Created.UTC().Format(time.RFC3339))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// TripsOf lists a user's trips, soonest day first.
func (s *Store) TripsOf(ctx context.Context, uid int64) ([]Trip, error) {
	return s.trips(ctx, `WHERE user_id=? ORDER BY day, id`, uid)
}

// TripOf returns trip id if it belongs to user uid.
func (s *Store) TripOf(ctx context.Context, uid, id int64) (Trip, error) {
	t, err := scanTrip(s.db.QueryRowContext(ctx, `SELECT `+tripCols+` FROM trips WHERE id=? AND user_id=?`, id, uid))
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNoTrip
	}
	return t, err
}

// UpcomingTrips lists every user's trips on day (YYYY-MM-DD) or later, for the collector.
func (s *Store) UpcomingTrips(ctx context.Context, day string) ([]Trip, error) {
	return s.trips(ctx, `WHERE day >= ? ORDER BY day, id`, day)
}

// DeleteTrip removes a user's trip and its answers.
func (s *Store) DeleteTrip(ctx context.Context, uid, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM trips WHERE id=? AND user_id=?`, id, uid)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoTrip
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM trip_samples WHERE trip_id=?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// SetTripCheck records that a forecast check ran at (or was held back, with a note).
func (s *Store) SetTripCheck(ctx context.Context, id int64, at time.Time, note string) error {
	last := ""
	if !at.IsZero() {
		last = at.UTC().Format(time.RFC3339)
	}
	_, err := s.db.ExecContext(ctx, `UPDATE trips SET last_check = CASE WHEN ? = '' THEN last_check ELSE ? END, note=? WHERE id=?`,
		last, last, note, id)
	return err
}

// InsertTripSample stores one answer for a trip.
func (s *Store) InsertTripSample(ctx context.Context, x TripSample) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO trip_samples(trip_id, check_at, kind, provider, slot, duration_s, distance_m, polyline, error)
		VALUES (?,?,?,?,?,?,?,?,?)`, x.TripID, x.CheckAt.UTC().Format(time.RFC3339), x.Kind, x.Provider, x.Slot.String(),
		nullInt(x.DurationS), nullInt(x.DistanceM), x.Polyline, x.Error)
	return err
}

// TripSamples returns a trip's answers in the order they were taken.
func (s *Store) TripSamples(ctx context.Context, id int64) ([]TripSample, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT check_at, kind, provider, slot, COALESCE(duration_s, 0), COALESCE(distance_m, 0),
		COALESCE(polyline, ''), COALESCE(error, '') FROM trip_samples WHERE trip_id=? ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TripSample
	for rows.Next() {
		x := TripSample{TripID: id}
		var at, slot string
		if err := rows.Scan(&at, &x.Kind, &x.Provider, &slot, &x.DurationS, &x.DistanceM, &x.Polyline, &x.Error); err != nil {
			return nil, err
		}
		x.CheckAt, _ = time.Parse(time.RFC3339, at)
		x.Slot, _ = slots.ParseClock(slot)
		out = append(out, x)
	}
	return out, rows.Err()
}
