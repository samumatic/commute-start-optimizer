package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// QueryTables are the tables API queries may read, each narrowed to the caller's own rows.
// Accounts, sessions, tokens and settings (which hold the provider keys and the OIDC secret)
// stay out of reach.
var QueryTables = []string{"samples", "commutes", "commute_days", "roadworks", "roadwork_routes", "slowdowns", "api_calls"}

// scoped is the per-user view of each table; %d is the user id. Roadworks and API use are
// instance-wide facts, not anyone's personal data.
var scoped = map[string]string{
	"commutes":        `SELECT * FROM main.commutes WHERE user_id = %d`,
	"commute_days":    `SELECT * FROM main.commute_days WHERE commute_id IN (SELECT id FROM main.commutes WHERE user_id = %d)`,
	"samples":         `SELECT * FROM main.samples WHERE commute_id IN (SELECT id FROM main.commutes WHERE user_id = %d)`,
	"roadwork_routes": `SELECT * FROM main.roadwork_routes WHERE commute_id IN (SELECT id FROM main.commutes WHERE user_id = %d)`,
	"slowdowns": `SELECT * FROM main.slowdowns WHERE sample_id IN (SELECT id FROM main.samples
		WHERE commute_id IN (SELECT id FROM main.commutes WHERE user_id = %d))`,
	"roadworks": `SELECT * FROM main.roadworks`,
	"api_calls": `SELECT * FROM main.api_calls`,
}

// schema lets queries look up table and view definitions.
var schemaTables = map[string]bool{"sqlite_schema": true, "sqlite_master": true, "sqlite_temp_schema": true, "sqlite_temp_master": true}

// authorize allows only SELECTs (with functions and CTEs). A table in the database file may be
// read only through one of the per-user views above (SQLite then names the view in arg4), so a
// query that names main.samples, or reaches it any other way, is refused.
func authorize(action sqlite.AuthorizerActionCode, table, _, db, view string) sqlite.AuthorizerReturnCode {
	switch action {
	case sqlite.AuthSelect, sqlite.AuthFunction, sqlite.AuthRecursive:
		return sqlite.AuthorizerOK
	case sqlite.AuthRead:
		t := strings.ToLower(table)
		if schemaTables[t] {
			return sqlite.AuthorizerOK
		}
		if _, ok := scoped[t]; ok && db == "temp" { // the view itself
			return sqlite.AuthorizerOK
		}
		if _, ok := scoped[strings.ToLower(view)]; ok && db == "main" { // a table, through a view
			return sqlite.AuthorizerOK
		}
	}
	return sqlite.AuthorizerDeny
}

// scope (re)creates the per-user temp views on the connection. They shadow the tables of the
// same name, so plain "FROM samples" reads the caller's rows. Fails closed: any error refuses
// the query.
func scope(ctx context.Context, conn *sql.Conn, uid int64) error {
	if uid <= 0 {
		return errors.New("query needs a user")
	}
	if _, err := conn.ExecContext(ctx, `PRAGMA query_only = 0`); err != nil {
		return err
	}
	for name, def := range scoped {
		if _, err := conn.ExecContext(ctx, `DROP VIEW IF EXISTS temp.`+name); err != nil {
			return err
		}
		if strings.Contains(def, "%d") {
			def = fmt.Sprintf(def, uid)
		}
		if _, err := conn.ExecContext(ctx, `CREATE TEMP VIEW `+name+` AS `+def); err != nil {
			return err
		}
	}
	_, err := conn.ExecContext(ctx, `PRAGMA query_only = 1`)
	return err
}

func unscope(conn *sql.Conn) error {
	ctx := context.Background()
	if _, err := conn.ExecContext(ctx, `PRAGMA query_only = 0`); err != nil {
		return err
	}
	for name := range scoped {
		if _, err := conn.ExecContext(ctx, `DROP VIEW IF EXISTS temp.`+name); err != nil {
			return err
		}
	}
	_, err := conn.ExecContext(ctx, `PRAGMA query_only = 1`)
	return err
}

// openReadOnly opens a second handle that cannot write: read-only file mode, query_only,
// and the authorizer above on its single connection.
func openReadOnly(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetConnMaxIdleTime(0)
	return db, nil
}

// QueryResult is the outcome of one API query.
type QueryResult struct {
	Columns   []string `json:"columns"`
	Rows      [][]any  `json:"rows"`
	Truncated bool     `json:"truncated"` // more rows matched than maxRows
}

// ErrQueryDenied is returned when a query is not a plain read of the allowed tables.
var ErrQueryDenied = errors.New("only SELECT queries on " + strings.Join(QueryTables, ", ") + " are allowed")

// Query runs one read-only SQL statement over the user's own data and returns at most maxRows rows.
func (s *Store) Query(ctx context.Context, uid int64, query string, maxRows int) (*QueryResult, error) {
	conn, err := s.ro.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	setAuth := func(a sqlite.AuthorizerFn) error {
		return conn.Raw(func(dc any) error {
			r, ok := dc.(sqlite.AuthorizerRegisterer)
			if !ok {
				return errors.New("driver has no authorizer")
			}
			return r.RegisterAuthorizer(a)
		})
	}
	if err := setAuth(nil); err != nil {
		return nil, err
	}
	if err := scope(ctx, conn, uid); err != nil {
		return nil, fmt.Errorf("scope query: %w", err)
	}
	defer func() {
		setAuth(nil)
		if err := unscope(conn); err != nil {
			// A connection that still holds someone's views must not be reused.
			conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()
	if err := setAuth(authorize); err != nil {
		return nil, err
	}
	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		var se *sqlite.Error
		if errors.As(err, &se) && se.Code() == sqlite3.SQLITE_AUTH {
			return nil, fmt.Errorf("%w (%v)", ErrQueryDenied, err)
		}
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	res := &QueryResult{Columns: cols, Rows: [][]any{}}
	for rows.Next() {
		if len(res.Rows) == maxRows {
			res.Truncated = true
			break
		}
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		for i, v := range vals {
			if b, ok := v.([]byte); ok {
				vals[i] = string(b)
			}
		}
		res.Rows = append(res.Rows, vals)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query: %w", err)
	}
	return res, nil
}
