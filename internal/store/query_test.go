package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestQueryReadOnly(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	if err := st.SaveSettings(ctx, map[string]string{"GOOGLE_MAPS_API_KEY": "secret"}); err != nil {
		t.Fatal(err)
	}
	if err := st.InsertSample(ctx, Sample{LocalDate: "2026-12-02", Slot: "07:00", Kind: "observed", Provider: "tomtom", DurationS: 3600}); err != nil {
		t.Fatal(err)
	}

	res, err := st.Query(ctx, `WITH x AS (SELECT provider, duration_s FROM samples) SELECT provider, AVG(duration_s) / 60.0 AS m FROM x GROUP BY 1`, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows) != 1 || res.Rows[0][0] != "tomtom" || res.Rows[0][1] != 60.0 {
		t.Fatalf("rows: %v", res.Rows)
	}
	if res, err := st.Query(ctx, `SELECT name FROM sqlite_schema WHERE type='table'`, 2); err != nil || !res.Truncated || len(res.Rows) != 2 {
		t.Fatalf("schema/truncate: %v %v", res, err)
	}

	for _, q := range []string{
		`SELECT value FROM settings`,
		`SELECT * FROM users`,
		`SELECT hash FROM api_tokens`,
		`SELECT data FROM sessions`,
		`SELECT s.id FROM samples s JOIN settings k ON 1`,
		`SELECT (SELECT value FROM settings LIMIT 1)`,
		`DELETE FROM samples`,
		`UPDATE samples SET duration_s = 1`,
		`INSERT INTO commutes(name) VALUES ('x')`,
		`DROP TABLE samples`,
		`PRAGMA query_only = 0`,
		`ATTACH DATABASE ':memory:' AS m`,
		`CREATE TABLE t(x)`,
	} {
		if _, err := st.Query(ctx, q, 10); err == nil {
			t.Fatalf("%s: allowed", q)
		} else if !errors.Is(err, ErrQueryDenied) {
			t.Logf("%s: %v", q, err) // refused, with another error than the authorizer's
		}
	}
	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM samples`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("samples after refused writes: %d %v", n, err)
	}
}

func TestTokens(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	tok, err := st.CreateToken(ctx, "Laptop")
	if err != nil {
		t.Fatal(err)
	}
	for plain, want := range map[string]bool{tok: true, tok + "x": false, "": false, "cso_": false, tok[4:]: false} {
		if ok, err := st.CheckToken(ctx, plain); err != nil || ok != want {
			t.Fatalf("%q: %v %v", plain, ok, err)
		}
	}
	ts, _ := st.Tokens(ctx)
	if len(ts) != 1 || ts[0].Name != "Laptop" || ts[0].LastUsed.IsZero() || ts[0].Hint != "…"+tok[len(tok)-4:] {
		t.Fatalf("tokens: %+v", ts)
	}
	var stored string
	st.db.QueryRow(`SELECT hash FROM api_tokens`).Scan(&stored)
	if stored == tok {
		t.Fatal("token stored in plain text")
	}
	if err := st.DeleteToken(ctx, ts[0].ID); err != nil {
		t.Fatal(err)
	}
	if ok, _ := st.CheckToken(ctx, tok); ok {
		t.Fatal("revoked token still valid")
	}
}
