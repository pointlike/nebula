package identity

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

type Token struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Label   string `json:"label"`
	Expires int64  `json:"expires"` // Unix microseconds
	Session bool   `json:"session"`
}

// Issue returns the secret once. Only its digest and an independent public
// revocation ID are persisted alongside the token metadata.
func Issue(ctx context.Context, tx *sql.Tx, name, label string, ttl time.Duration, session bool) (Token, string, error) {
	if ttl < time.Microsecond {
		return Token{}, "", errors.New("token lifetime must be at least one microsecond")
	}
	if session && !strings.HasPrefix(name, "user:") {
		return Token{}, "", errors.New("only users can have sessions")
	}
	var b [32]byte
	rand.Read(b[:])
	secret := hex.EncodeToString(b[:])
	digest := sha256.Sum256([]byte(secret))
	now := time.Now()
	t := Token{ID: rand.Text(), Name: name, Label: label, Expires: now.Add(ttl).UnixMicro(), Session: session}
	err := changed(tx.ExecContext(ctx, `INSERT INTO identity_tokens(id,digest,name,label,expires,session)
		SELECT ?,?,name,?,?,? FROM identity_accounts WHERE name=? AND disabled=0`,
		t.ID, digest[:], label, t.Expires, session, name))
	if err != nil {
		return Token{}, "", err
	}
	// Reclaim expired rows on issuance, keeping authentication read-only.
	if _, err := tx.ExecContext(ctx, `DELETE FROM identity_tokens WHERE expires<=?`, now.UnixMicro()); err != nil {
		return Token{}, "", err
	}
	return t, secret, nil
}

const tokenQuery = `SELECT t.id,t.name,t.label,t.expires,t.session
	FROM identity_tokens t JOIN identity_accounts a ON a.name=t.name WHERE a.disabled=0`

func Authenticate(ctx context.Context, db *sql.DB, secret string, session bool) (Token, error) {
	digest := sha256.Sum256([]byte(secret))
	var t Token
	err := db.QueryRowContext(ctx, tokenQuery+` AND t.digest=? AND t.session=?`, digest[:], session).
		Scan(&t.ID, &t.Name, &t.Label, &t.Expires, &t.Session)
	if err == sql.ErrNoRows || err == nil && t.Expires <= time.Now().UnixMicro() {
		return Token{}, ErrInvalid
	}
	return t, err
}

// Tokens lists active credentials for one account or, if name is empty, all accounts.
func Tokens(ctx context.Context, tx *sql.Tx, name string) ([]Token, error) {
	query := tokenQuery + ` AND t.expires>?`
	args := []any{time.Now().UnixMicro()}
	if name != "" {
		query += ` AND t.name=?`
		args = append(args, name)
	}
	rows, err := tx.QueryContext(ctx, query+` ORDER BY t.name,t.expires,t.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Token{}
	for rows.Next() {
		var t Token
		if err := rows.Scan(&t.ID, &t.Name, &t.Label, &t.Expires, &t.Session); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Revoke restricts the deletion to owner unless the caller supplies an empty owner.
func Revoke(ctx context.Context, tx *sql.Tx, id, owner string) error {
	return changed(tx.ExecContext(ctx, `DELETE FROM identity_tokens WHERE id=? AND (?='' OR name=?)`, id, owner, owner))
}

func revokeAll(ctx context.Context, tx *sql.Tx, name string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM identity_tokens WHERE name=?`, name)
	return err
}
