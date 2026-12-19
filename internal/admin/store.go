package admin

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"nebula/internal/postgres"
)

const schema = `
CREATE TABLE IF NOT EXISTS admin_state (
	id INTEGER PRIMARY KEY CHECK(id=1), installation TEXT NOT NULL, version INTEGER NOT NULL,
	config TEXT NOT NULL, owners TEXT NOT NULL
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS admin_history (
	version INTEGER PRIMARY KEY, at INTEGER NOT NULL, actor TEXT NOT NULL, owner TEXT NOT NULL
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS admin_changes (
	version INTEGER NOT NULL, ordinal INTEGER NOT NULL, resource TEXT NOT NULL, detail TEXT NOT NULL,
	PRIMARY KEY(version,ordinal)
) WITHOUT ROWID;
CREATE UNIQUE INDEX IF NOT EXISTS admin_changes_by_resource ON admin_changes(resource,version);
`

// Open initializes exactly one installation. A restart or leadership change
// always uses the persisted snapshot, independent of the new bootstrap file.
func Open(ctx context.Context, db *sql.DB, seed Config) (State, error) {
	ddl := schema
	if postgres.IsDB(db) {
		ddl = postgres.DDL(ddl)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return State{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, ddl); err != nil {
		return State{}, err
	}
	initial, err := json.Marshal(seed)
	if err != nil {
		return State{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO admin_state(id,installation,version,config,owners)
		VALUES(1,?,1,?,'{}') ON CONFLICT(id) DO NOTHING`, rand.Text(), string(initial)); err != nil {
		return State{}, err
	}
	var s State
	var config, owners []byte
	err = tx.QueryRowContext(ctx, `SELECT installation,version,config,owners FROM admin_state WHERE id=1`).
		Scan(&s.ID, &s.Version, &config, &owners)
	if err != nil {
		return State{}, err
	}
	if err := json.Unmarshal(config, &s.Config); err != nil {
		return State{}, err
	}
	if err := json.Unmarshal(owners, &s.Owners); err != nil {
		return State{}, err
	}
	if s.ID == "" || s.Version < 1 || s.Owners == nil {
		return State{}, errors.New("invalid stored admin state")
	}
	if err := Validate(s.Config); err != nil {
		return State{}, err
	}
	if err := references(s.Config); err != nil {
		return State{}, err
	}
	if err := tx.Commit(); err != nil {
		return State{}, err
	}
	return s, nil
}

// Save writes a verified candidate and its audit trail in the caller's
// transaction, alongside any access changes. Publish only after commit.
func Save(ctx context.Context, tx *sql.Tx, plan Plan, next State, actor string) error {
	if len(plan.Changes) == 0 {
		var current bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM admin_state WHERE installation=? AND version=?)`,
			next.ID, plan.Version).Scan(&current)
		if err == nil && (!current || next.Version != plan.Version) {
			return fmt.Errorf("%w: stale plan", ErrConflict)
		}
		return err
	}
	if next.Version != plan.Version+1 {
		return fmt.Errorf("%w: invalid next version", ErrConflict)
	}
	config, err := json.Marshal(next.Config)
	if err != nil {
		return err
	}
	owners, err := json.Marshal(next.Owners)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE admin_state SET version=?,config=?,owners=?
		WHERE installation=? AND version=?`, next.Version, string(config), string(owners), next.ID, plan.Version)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return fmt.Errorf("%w: stale plan", ErrConflict)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO admin_history(version,at,actor,owner) VALUES(?,?,?,?)`,
		next.Version, time.Now().UnixMicro(), actor, plan.Request.Owner)
	if err != nil {
		return err
	}
	// Keep the write fence short for large deployments: one round trip per
	// batch, well below either database's parameter limit.
	ordinal := 0
	for batch := range slices.Chunk(plan.Changes, 128) {
		args := make([]any, 0, len(batch)*4)
		for _, change := range batch {
			raw, err := json.Marshal(change)
			if err != nil {
				return err
			}
			args = append(args, next.Version, ordinal, change.Key, string(raw))
			ordinal++
		}
		query := `INSERT INTO admin_changes(version,ordinal,resource,detail) VALUES(?,?,?,?)` + strings.Repeat(",(?,?,?,?)", len(batch)-1)
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return err
		}
	}
	return nil
}

type Entry struct {
	Version int64    `json:"version"`
	At      int64    `json:"at"`
	Actor   string   `json:"actor"`
	Owner   string   `json:"owner"`
	Changes []Change `json:"changes"`
}

// History returns the latest 50 matching revisions. Applying the key filter
// before the limit keeps even infrequently changed resources discoverable.
func History(ctx context.Context, db *sql.DB, key string) ([]Entry, error) {
	query := `SELECT h.version,h.at,h.actor,h.owner,c.detail
		FROM (SELECT * FROM admin_history ORDER BY version DESC LIMIT 50) h
		JOIN admin_changes c ON c.version=h.version ORDER BY h.version DESC,c.ordinal`
	var args []any
	if key != "" {
		query = `SELECT h.version,h.at,h.actor,h.owner,c.detail FROM admin_changes c
			JOIN admin_history h ON h.version=c.version WHERE c.resource=? ORDER BY c.version DESC LIMIT 50`
		args = []any{key}
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var e Entry
		var raw []byte
		if err := rows.Scan(&e.Version, &e.At, &e.Actor, &e.Owner, &raw); err != nil {
			return nil, err
		}
		var change Change
		if err := json.Unmarshal(raw, &change); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].Version != e.Version {
			out = append(out, e)
		}
		last := &out[len(out)-1]
		last.Changes = append(last.Changes, change)
	}
	return out, rows.Err()
}
