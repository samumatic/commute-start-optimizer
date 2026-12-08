package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Roles. An admin manages the instance (keys, sampling, sign-in, accounts); every user has
// their own commutes, report, roadworks and API tokens. An admin sees no one else's commutes.
const (
	RoleAdmin = "admin"
	RoleUser  = "user"
)

// User is one account. A local account has a password; a single sign-on account has an SSO key
// (the identity the provider reported) and may have a password too.
type User struct {
	ID          int64
	Username    string
	DisplayName string
	Role        string
	SSO         string // "" for a local-only account
	HasPassword bool
	TimeFormat  string // auto | 24 | 12
	Units       string // metric | imperial
	CreatedAt   time.Time
	LastSeen    time.Time // last signed-in visit; zero = never
}

func (u User) Admin() bool { return u.Role == RoleAdmin }

// Name is how the user is shown: the display name, else the user name. A user name that is an
// email (single sign-on without a preferred user name) shows only the part before the @.
func (u User) Name() string {
	if u.DisplayName != "" {
		return u.DisplayName
	}
	if local, _, ok := strings.Cut(u.Username, "@"); ok && local != "" {
		return local
	}
	return u.Username
}

var (
	ErrUserExists = errors.New("user exists")
	ErrNoUser     = errors.New("no such user")
	ErrLastAdmin  = errors.New("the last admin can't be removed or demoted")
)

const userCols = `id, username, display_name, role, COALESCE(sso,''), password_hash != '', time_format, units, created_at, COALESCE(last_seen,'')`

func scanUser(sc interface{ Scan(...any) error }) (User, error) {
	var u User
	var created, seen string
	err := sc.Scan(&u.ID, &u.Username, &u.DisplayName, &u.Role, &u.SSO, &u.HasPassword, &u.TimeFormat, &u.Units, &created, &seen)
	if errors.Is(err, sql.ErrNoRows) {
		return u, ErrNoUser
	}
	u.CreatedAt, _ = time.Parse(time.RFC3339, created)
	u.LastSeen, _ = time.Parse(time.RFC3339, seen)
	return u, err
}

// UserCount is the number of accounts; zero means first start.
func (s *Store) UserCount(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

// Users lists all accounts, admins first.
func (s *Store) Users(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+userCols+` FROM users ORDER BY role != 'admin', username COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *Store) User(ctx context.Context, id int64) (User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id=?`, id))
}

// TouchUser records a signed-in visit of the account at t.
func (s *Store) TouchUser(ctx context.Context, id int64, t time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE users SET last_seen=? WHERE id=?`, t.UTC().Format(time.RFC3339), id)
	return err
}

// UserByName returns a local account and its password hash; ErrNoUser if unknown or without password.
func (s *Store) UserByName(ctx context.Context, username string) (User, string, error) {
	var hash string
	u, err := scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE username=? AND password_hash != ''`, username))
	if err != nil {
		return u, "", err
	}
	err = s.db.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id=?`, u.ID).Scan(&hash)
	return u, hash, err
}

// UserBySSO returns the account linked to a single sign-on identity.
func (s *Store) UserBySSO(ctx context.Context, key string) (User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE sso=?`, key))
}

// CreateUser adds an account. The very first account is always an admin. With first set, it
// fails with ErrUserExists once any account exists (the sign-up of a fresh install).
func (s *Store) CreateUser(ctx context.Context, u User, hash string, first bool) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
		return 0, err
	}
	if first && n > 0 {
		return 0, ErrUserExists
	}
	if n == 0 {
		u.Role = RoleAdmin
	}
	if u.Role != RoleAdmin {
		u.Role = RoleUser
	}
	var dup int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE username=?`, u.Username).Scan(&dup); err != nil {
		return 0, err
	}
	if dup > 0 {
		return 0, ErrUserExists
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO users(username, password_hash, created_at, role, display_name, sso) VALUES (?,?,?,?,?,?)`,
		u.Username, hash, time.Now().UTC().Format(time.RFC3339), u.Role, u.DisplayName, nullStr(u.SSO))
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	if n == 0 { // commutes and tokens from before any account (an upgraded install) go to the first one
		for _, q := range []string{`UPDATE commutes SET user_id=? WHERE COALESCE(user_id, 0) = 0`,
			`UPDATE api_tokens SET user_id=? WHERE COALESCE(user_id, 0) = 0`} {
			if _, err := tx.ExecContext(ctx, q, id); err != nil {
				return 0, err
			}
		}
	}
	return id, tx.Commit()
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// SetPassword replaces an account's password hash.
func (s *Store) SetPassword(ctx context.Context, id int64, hash string) error {
	return s.execOne(ctx, `UPDATE users SET password_hash=? WHERE id=?`, hash, id)
}

// SetUsername changes the name an account signs in with. Names are unique regardless of case; a
// change in case alone is allowed.
func (s *Store) SetUsername(ctx context.Context, id int64, name string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var dup int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE username=? AND id<>?`, name, id).Scan(&dup); err != nil {
		return err
	}
	if dup > 0 {
		return ErrUserExists
	}
	res, err := tx.ExecContext(ctx, `UPDATE users SET username=? WHERE id=?`, name, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoUser
	}
	return tx.Commit()
}

// SetDisplayName stores the name shown for the user; empty falls back to the user name.
func (s *Store) SetDisplayName(ctx context.Context, id int64, name string) error {
	return s.execOne(ctx, `UPDATE users SET display_name=? WHERE id=?`, strings.TrimSpace(name), id)
}

// SetPrefs stores how times and distances are shown to the user.
func (s *Store) SetPrefs(ctx context.Context, id int64, timeFormat, units string) error {
	return s.execOne(ctx, `UPDATE users SET time_format=?, units=? WHERE id=?`, timeFormat, units, id)
}

// LinkSSO ties a single sign-on identity to the account ("" unlinks it).
func (s *Store) LinkSSO(ctx context.Context, id int64, key string) error {
	return s.execOne(ctx, `UPDATE users SET sso=? WHERE id=?`, nullStr(key), id)
}

// SetRole changes an account's role; the last admin can't be demoted.
func (s *Store) SetRole(ctx context.Context, id int64, role string) error {
	if role != RoleAdmin {
		role = RoleUser
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if role == RoleUser {
		if err := lastAdmin(ctx, tx, id); err != nil {
			return err
		}
	}
	res, err := tx.ExecContext(ctx, `UPDATE users SET role=? WHERE id=?`, role, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoUser
	}
	return tx.Commit()
}

// lastAdmin fails when id is the only admin.
func lastAdmin(ctx context.Context, tx *sql.Tx, id int64) error {
	var others int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role='admin' AND id != ?`, id).Scan(&others); err != nil {
		return err
	}
	var self int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role='admin' AND id = ?`, id).Scan(&self); err != nil {
		return err
	}
	if self > 0 && others == 0 {
		return ErrLastAdmin
	}
	return nil
}

// DeleteUser removes an account with everything it owns: commutes, their samples and slowdowns,
// API tokens and sessions are left to expire (they resolve to no user).
func (s *Store) DeleteUser(ctx context.Context, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lastAdmin(ctx, tx, id); err != nil {
		return err
	}
	for _, q := range []string{
		`DELETE FROM slowdowns WHERE sample_id IN (SELECT id FROM samples WHERE commute_id IN (SELECT id FROM commutes WHERE user_id=?))`,
		`DELETE FROM samples WHERE commute_id IN (SELECT id FROM commutes WHERE user_id=?)`,
		`DELETE FROM roadwork_routes WHERE commute_id IN (SELECT id FROM commutes WHERE user_id=?)`,
		`DELETE FROM commute_days WHERE commute_id IN (SELECT id FROM commutes WHERE user_id=?)`,
		`DELETE FROM commutes WHERE user_id=?`,
		`DELETE FROM trip_samples WHERE trip_id IN (SELECT id FROM trips WHERE user_id=?)`,
		`DELETE FROM trips WHERE user_id=?`,
		`DELETE FROM token_uses WHERE token_id IN (SELECT id FROM api_tokens WHERE user_id=?)`,
		`DELETE FROM api_tokens WHERE user_id=?`,
	} {
		if _, err := tx.ExecContext(ctx, q, id); err != nil {
			return err
		}
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM users WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoUser
	}
	return tx.Commit()
}

// Owner is the account an anonymous visitor's public report shows: the oldest admin.
func (s *Store) Owner(ctx context.Context) (User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE role='admin' ORDER BY id LIMIT 1`))
}

func (s *Store) execOne(ctx context.Context, q string, args ...any) error {
	res, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoUser
	}
	return nil
}
