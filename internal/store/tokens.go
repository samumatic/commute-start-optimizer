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
}

func hashToken(plain string) string {
	h := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(h[:])
}

// CreateToken stores a new token and returns its secret, which is shown once and then only its hash is kept.
func (s *Store) CreateToken(ctx context.Context, name string) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	plain := tokenPrefix + hex.EncodeToString(b)
	_, err := s.db.ExecContext(ctx, `INSERT INTO api_tokens(name, hash, hint, created_at) VALUES (?,?,?,?)`,
		name, hashToken(plain), "…"+plain[len(plain)-4:], time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return "", err
	}
	return plain, nil
}

// Tokens lists all tokens, newest first.
func (s *Store) Tokens(ctx context.Context) ([]Token, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, hint, created_at, COALESCE(last_used,'') FROM api_tokens ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Token
	for rows.Next() {
		var t Token
		var created, used string
		if err := rows.Scan(&t.ID, &t.Name, &t.Hint, &created, &used); err != nil {
			return nil, err
		}
		t.CreatedAt, _ = time.Parse(time.RFC3339, created)
		t.LastUsed, _ = time.Parse(time.RFC3339, used)
		out = append(out, t)
	}
	return out, rows.Err()
}

// DeleteToken revokes a token at once.
func (s *Store) DeleteToken(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM api_tokens WHERE id=?`, id)
	return err
}

// CheckToken reports whether plain is a valid token and records its use.
func (s *Store) CheckToken(ctx context.Context, plain string) (bool, error) {
	if len(plain) <= len(tokenPrefix) || plain[:len(tokenPrefix)] != tokenPrefix {
		return false, nil
	}
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT id FROM api_tokens WHERE hash=?`, hashToken(plain)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE api_tokens SET last_used=? WHERE id=?`, time.Now().UTC().Format(time.RFC3339), id)
	return true, err
}
