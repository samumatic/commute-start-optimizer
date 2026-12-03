package store

import (
	"context"
	"time"
)

// CommuteRoutes returns, per commute, the distinct route polylines sampled since t for its current
// origin and destination.
func (s *Store) CommuteRoutes(ctx context.Context, since time.Time) (map[int64][]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT c.id, s.polyline FROM samples s
		JOIN commutes c ON c.id = s.commute_id AND s.origin = c.origin AND s.destination = c.destination
		WHERE s.fetched_at >= ? AND s.polyline IS NOT NULL AND s.polyline != ''`, since.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]string{}
	for rows.Next() {
		var id int64
		var p string
		if err := rows.Scan(&id, &p); err != nil {
			return nil, err
		}
		out[id] = append(out[id], p)
	}
	return out, rows.Err()
}

// SetRoadworkRoutes replaces the commutes a roadwork lies on, with the metres it runs along each.
func (s *Store) SetRoadworkRoutes(ctx context.Context, identifier string, overlap map[int64]float64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM roadwork_routes WHERE identifier=?`, identifier); err != nil {
		return err
	}
	for id, m := range overlap {
		if _, err := tx.ExecContext(ctx, `INSERT INTO roadwork_routes(identifier, commute_id, overlap_m) VALUES (?,?,?)`,
			identifier, id, m); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RoadworkRoutes maps roadwork identifiers to the commutes they lie on.
func (s *Store) RoadworkRoutes(ctx context.Context) (map[string][]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT identifier, commute_id FROM roadwork_routes ORDER BY commute_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]int64{}
	for rows.Next() {
		var ident string
		var id int64
		if err := rows.Scan(&ident, &id); err != nil {
			return nil, err
		}
		out[ident] = append(out[ident], id)
	}
	return out, rows.Err()
}

// TrafficSample is an observed sample whose provider reported slowdowns, with those slowdowns.
type TrafficSample struct {
	ID, CommuteID int64
	DepartureAt   time.Time
	Slowdowns     []Slowdown
}

// TrafficSamples returns observed samples since t that carry slowdown information, for the
// commutes' current routes, oldest first.
func (s *Store) TrafficSamples(ctx context.Context, since time.Time) ([]TrafficSample, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT s.id, s.commute_id, s.departure_at, d.category, d.delay_s, COALESCE(d.speed_kmh, 0), d.polyline
		FROM samples s JOIN commutes c ON c.id = s.commute_id AND s.origin = c.origin AND s.destination = c.destination
		LEFT JOIN slowdowns d ON d.sample_id = s.id
		WHERE s.kind = 'observed' AND s.traffic_known = 1 AND s.duration_s IS NOT NULL AND s.fetched_at >= ?
		ORDER BY s.id`, since.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TrafficSample
	for rows.Next() {
		var id, cid int64
		var dep string
		var cat, poly *string
		var delay, speed *int
		if err := rows.Scan(&id, &cid, &dep, &cat, &delay, &speed, &poly); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].ID != id {
			t, _ := time.Parse(time.RFC3339, dep)
			out = append(out, TrafficSample{ID: id, CommuteID: cid, DepartureAt: t})
		}
		if cat != nil {
			last := &out[len(out)-1]
			last.Slowdowns = append(last.Slowdowns, Slowdown{Category: *cat, DelayS: *delay, SpeedKmh: *speed, Polyline: *poly})
		}
	}
	return out, rows.Err()
}

// RoadworksStale reports whether the roadworks need a sweep before the daily one: none was stored
// in the last 20 hours, or none has been matched to a commute's route yet (after an upgrade).
func (s *Store) RoadworksStale(ctx context.Context, now time.Time) (bool, error) {
	var recent, matched int
	err := s.db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM roadworks WHERE last_seen >= ?), (SELECT COUNT(*) FROM roadwork_routes)`,
		now.Add(-20*time.Hour).UTC().Format(time.RFC3339)).Scan(&recent, &matched)
	return recent == 0 || matched == 0, err
}

// MainRoutes returns, per commute, the route polyline sampled most often since t on its current
// origin and destination.
func (s *Store) MainRoutes(ctx context.Context, since time.Time) (map[int64]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.id, s.polyline FROM samples s
		JOIN commutes c ON c.id = s.commute_id AND s.origin = c.origin AND s.destination = c.destination
		WHERE s.fetched_at >= ? AND s.polyline IS NOT NULL AND s.polyline != ''
		GROUP BY c.id, s.polyline ORDER BY COUNT(*) ASC`, since.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var p string
		if err := rows.Scan(&id, &p); err != nil {
			return nil, err
		}
		out[id] = p // ascending count: the most used one is written last
	}
	return out, rows.Err()
}

// RouteDurations is each commute's average observed drive time in seconds since t, on its current
// origin and destination.
func (s *Store) RouteDurations(ctx context.Context, since time.Time) (map[int64]float64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.id, AVG(s.duration_s) FROM samples s
		JOIN commutes c ON c.id = s.commute_id AND s.origin = c.origin AND s.destination = c.destination
		WHERE s.kind = 'observed' AND s.duration_s IS NOT NULL AND s.fetched_at >= ?
		GROUP BY c.id`, since.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]float64{}
	for rows.Next() {
		var id int64
		var d float64
		if err := rows.Scan(&id, &d); err != nil {
			return nil, err
		}
		out[id] = d
	}
	return out, rows.Err()
}
