package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"
)

// tokenPrefix marks API tokens, so a leaked one is easy to recognise.
const tokenPrefix = "cso_"

// Token is one API token as listed in settings; the secret itself is never stored.
type Token struct {
	ID        int64
	Name      string
	Hint      string
	CreatedAt time.Time
	LastUsed  time.Time // zero if never used
	Week      int       // requests in the last 7 days
}

func hashToken(plain string) string {
	h := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(h[:])
}

// CreateToken stores a new token and returns its secret, which is shown once and then only its hash is kept.
func (s *Store) CreateToken(ctx context.Context, uid int64, name string) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	plain := tokenPrefix + hex.EncodeToString(b)
	_, err := s.db.ExecContext(ctx, `INSERT INTO api_tokens(name, hash, hint, created_at, user_id) VALUES (?,?,?,?,?)`,
		name, hashToken(plain), "…"+plain[len(plain)-4:], time.Now().UTC().Format(time.RFC3339), uid)
	if err != nil {
		return "", err
	}
	return plain, nil
}

// Tokens lists the user's tokens, newest first.
func (s *Store) Tokens(ctx context.Context, uid int64) ([]Token, error) {
	since := time.Now().UTC().AddDate(0, 0, -6).Format(time.DateOnly)
	rows, err := s.db.QueryContext(ctx, `SELECT t.id, t.name, t.hint, t.created_at, COALESCE(t.last_used,''),
		(SELECT COALESCE(SUM(n),0) FROM token_uses u WHERE u.token_id = t.id AND u.day >= ?)
		FROM api_tokens t WHERE t.user_id=? ORDER BY t.id DESC`, since, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Token
	for rows.Next() {
		var t Token
		var created, used string
		if err := rows.Scan(&t.ID, &t.Name, &t.Hint, &created, &used, &t.Week); err != nil {
			return nil, err
		}
		t.CreatedAt, _ = time.Parse(time.RFC3339, created)
		t.LastUsed, _ = time.Parse(time.RFC3339, used)
		out = append(out, t)
	}
	return out, rows.Err()
}

// DeleteToken revokes one of the user's tokens at once.
func (s *Store) DeleteToken(ctx context.Context, uid, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM api_tokens WHERE id=? AND user_id=?`, id, uid)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		_, err = s.db.ExecContext(ctx, `DELETE FROM token_uses WHERE token_id=?`, id)
	}
	return err
}

// CheckToken returns the owner of a valid token (0 if invalid) and records its use: the time, and
// one more request on today's count.
func (s *Store) CheckToken(ctx context.Context, plain string) (int64, error) {
	if len(plain) <= len(tokenPrefix) || plain[:len(tokenPrefix)] != tokenPrefix {
		return 0, nil
	}
	var id, uid int64
	err := s.db.QueryRowContext(ctx, `SELECT t.id, u.id FROM api_tokens t JOIN users u ON u.id = t.user_id WHERE t.hash=?`, hashToken(plain)).Scan(&id, &uid)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	now := time.Now().UTC()
	if _, err = s.db.ExecContext(ctx, `UPDATE api_tokens SET last_used=? WHERE id=?`, now.Format(time.RFC3339), id); err != nil {
		return uid, err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO token_uses(token_id, day, n) VALUES (?,?,1)
		ON CONFLICT(token_id, day) DO UPDATE SET n = n + 1`, id, now.Format(time.DateOnly))
	return uid, err
}
