// Package identity stores accounts and credentials in the caller's
// transactions. Authentication reads committed state without updating it.
package identity

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"errors"
	"regexp"
	"strings"
)

const Schema = `
CREATE TABLE IF NOT EXISTS identity_accounts (
	name TEXT PRIMARY KEY, disabled INTEGER NOT NULL,
	issuer TEXT, subject TEXT, salt BLOB, password_hash BLOB, rounds INTEGER NOT NULL,
	UNIQUE(issuer,subject)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS identity_tokens (
	id TEXT PRIMARY KEY, digest BLOB NOT NULL UNIQUE,
	name TEXT NOT NULL, label TEXT NOT NULL, expires INTEGER NOT NULL, session INTEGER NOT NULL
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS identity_owner ON identity_tokens(name,expires);
CREATE INDEX IF NOT EXISTS identity_expiry ON identity_tokens(expires);
`

var (
	ErrInvalid  = errors.New("invalid credentials")
	accountName = regexp.MustCompile(`^(user|service):[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
)

type Account struct {
	Name        string `json:"name"`
	Disabled    bool   `json:"disabled"`
	Issuer      string `json:"issuer,omitempty"`
	Subject     string `json:"subject,omitempty"`
	HasPassword bool   `json:"hasPassword,omitempty"` // Read-only sign-in metadata.
}

const passwordRounds = 600_000

// PasswordHash is prepared before acquiring the coordinator's write fence
// or the database writer. Its zero value represents a passwordless identity.
type PasswordHash struct{ salt, key []byte }

func Hash(password string) (PasswordHash, error) {
	if password == "" || len(password) > 8192 {
		return PasswordHash{}, errors.New("expected a nonempty password up to 8192 bytes")
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	key, err := pbkdf2.Key(sha256.New, password, salt, passwordRounds, sha256.Size)
	return PasswordHash{salt, key}, err
}

// Create binds a user to a local password, an external identity, or both.
// Service accounts authenticate only with tokens.
func Create(ctx context.Context, tx *sql.Tx, a Account, password PasswordHash) error {
	if !accountName.MatchString(a.Name) {
		return errors.New("invalid account name")
	}
	if (a.Issuer == "") != (a.Subject == "") {
		return errors.New("issuer and subject must be supplied together")
	}
	if strings.HasPrefix(a.Name, "service:") {
		if password.key != nil || a.Issuer != "" {
			return errors.New("service accounts cannot have login credentials")
		}
	} else if password.key == nil && a.Issuer == "" {
		return errors.New("user requires a password or external identity")
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO identity_accounts
		(name,disabled,issuer,subject,salt,password_hash,rounds)
		VALUES(?,?,NULLIF(?,''),NULLIF(?,''),?,?,?)`,
		a.Name, a.Disabled, a.Issuer, a.Subject, password.salt, password.key, passwordRounds)
	return err
}

func Accounts(ctx context.Context, tx *sql.Tx) ([]Account, error) {
	rows, err := tx.QueryContext(ctx, `SELECT name,disabled,COALESCE(issuer,''),COALESCE(subject,''),password_hash IS NOT NULL
		FROM identity_accounts ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Account{}
	for rows.Next() {
		var a Account
		if err := rows.Scan(&a.Name, &a.Disabled, &a.Issuer, &a.Subject, &a.HasPassword); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func changed(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return sql.ErrNoRows
	}
	return err
}

// Disable revokes all credentials issued to the account on disable, so
// re-enabling it cannot revive a previous token or session.
func Disable(ctx context.Context, tx *sql.Tx, name string, disabled bool) error {
	err := changed(tx.ExecContext(ctx, `UPDATE identity_accounts SET disabled=? WHERE name=?`, disabled, name))
	if err != nil || !disabled {
		return err
	}
	return revokeAll(ctx, tx, name)
}

// Password sets a fresh local password and invalidates all tokens and sessions.
func Password(ctx context.Context, tx *sql.Tx, name string, password PasswordHash) error {
	if !strings.HasPrefix(name, "user:") || password.key == nil {
		return errors.New("expected a user and nonempty password")
	}
	if err := changed(tx.ExecContext(ctx, `UPDATE identity_accounts SET salt=?,password_hash=?,rounds=?
		WHERE name=?`, password.salt, password.key, passwordRounds, name)); err != nil {
		return err
	}
	return revokeAll(ctx, tx, name)
}

func Login(ctx context.Context, db *sql.DB, name, password string) (string, error) {
	var salt, hash []byte
	var rounds int
	err := db.QueryRowContext(ctx, `SELECT salt,password_hash,rounds FROM identity_accounts
		WHERE name=? AND disabled=0 AND password_hash IS NOT NULL`, name).Scan(&salt, &hash, &rounds)
	if err == sql.ErrNoRows {
		// Do the same work for unknown, disabled and passwordless accounts.
		salt, rounds = make([]byte, 16), passwordRounds
	} else if err != nil {
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, rounds, sha256.Size)
	if err != nil {
		return "", err
	}
	if subtle.ConstantTimeCompare(key, hash) != 1 {
		return "", ErrInvalid
	}
	return name, nil
}

// External resolves the exact issuer and subject from an already verified
// OIDC identity. Unbound accounts store NULL, never a pair of empty strings.
func External(ctx context.Context, db *sql.DB, issuer, subject string) (string, error) {
	var name string
	err := db.QueryRowContext(ctx, `SELECT name FROM identity_accounts
		WHERE issuer=? AND subject=? AND disabled=0`, issuer, subject).Scan(&name)
	if err == sql.ErrNoRows {
		return "", ErrInvalid
	}
	return name, err
}
