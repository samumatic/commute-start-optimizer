package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// QueryTables are the tables API queries may read. Accounts, sessions, tokens and
// settings (which hold the provider keys and the OIDC secret) stay out of reach.
var QueryTables = []string{"samples", "commutes", "roadworks", "roadwork_routes", "slowdowns", "api_calls"}

// readable also lets queries look up the schema.
var readable = map[string]bool{"sqlite_schema": true, "sqlite_master": true}

func init() {
	for _, t := range QueryTables {
		readable[t] = true
	}
}

// authorize allows only SELECTs (with functions and CTEs) that read the tables above.
func authorize(action sqlite.AuthorizerActionCode, arg1, _, _, _ string) sqlite.AuthorizerReturnCode {
	switch action {
	case sqlite.AuthSelect, sqlite.AuthFunction, sqlite.AuthRecursive:
		return sqlite.AuthorizerOK
	case sqlite.AuthRead:
		if readable[strings.ToLower(arg1)] {
			return sqlite.AuthorizerOK
		}
	}
	return sqlite.AuthorizerDeny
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

// Query runs one read-only SQL statement and returns at most maxRows rows.
func (s *Store) Query(ctx context.Context, query string, maxRows int) (*QueryResult, error) {
	conn, err := s.ro.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if err := conn.Raw(func(dc any) error {
		r, ok := dc.(sqlite.AuthorizerRegisterer)
		if !ok {
			return errors.New("driver has no authorizer")
		}
		return r.RegisterAuthorizer(authorize)
	}); err != nil {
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
