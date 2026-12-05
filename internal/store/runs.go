package store

import (
	"context"
	"time"
)

// Run is the last outcome of a background job or key check.
type Run struct {
	At     time.Time
	OK     bool
	Detail string
}

// SetRun records the outcome of the job or check called name, replacing the previous one.
func (s *Store) SetRun(ctx context.Context, name string, r Run) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO runs(name, at, ok, detail) VALUES (?,?,?,?)
		ON CONFLICT(name) DO UPDATE SET at=excluded.at, ok=excluded.ok, detail=excluded.detail`,
		name, r.At.UTC().Format(time.RFC3339), r.OK, r.Detail)
	return err
}

// Runs returns the last outcome of every job and check, by name.
func (s *Store) Runs(ctx context.Context) (map[string]Run, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, at, ok, detail FROM runs`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Run{}
	for rows.Next() {
		var name, at string
		var r Run
		if err := rows.Scan(&name, &at, &r.OK, &r.Detail); err != nil {
			return nil, err
		}
		r.At, _ = time.Parse(time.RFC3339, at)
		out[name] = r
	}
	return out, rows.Err()
}

// CallsOn returns how many API calls each provider used on day (YYYY-MM-DD, local).
func (s *Store) CallsOn(ctx context.Context, day string) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT provider, n FROM api_calls WHERE day=?`, day)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var p string
		var n int
		if err := rows.Scan(&p, &n); err != nil {
			return nil, err
		}
		out[p] = n
	}
	return out, rows.Err()
}

// LastSamples returns each provider's newest sample of kind (observed | predicted) as a Run:
// when it was asked, and whether the provider answered.
func (s *Store) LastSamples(ctx context.Context, kind string) (map[string]Run, error) {
	// SQLite takes the bare columns from the row that holds the MAX.
	rows, err := s.db.QueryContext(ctx, `SELECT provider, MAX(fetched_at), COALESCE(error, '')
		FROM samples WHERE kind=? GROUP BY provider`, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Run{}
	for rows.Next() {
		var p, at, e string
		if err := rows.Scan(&p, &at, &e); err != nil {
			return nil, err
		}
		t, _ := time.Parse(time.RFC3339, at)
		out[p] = Run{At: t, OK: e == "", Detail: e}
	}
	return out, rows.Err()
}

// DeleteRun forgets the outcome recorded under name, e.g. a key check once the key is replaced.
func (s *Store) DeleteRun(ctx context.Context, name string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM runs WHERE name=?`, name)
	return err
}
