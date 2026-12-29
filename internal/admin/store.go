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

// ManagedSQLite checks for the durable snapshot without creating or seeding it.
// Treat even a damaged or empty state table as managed.
func ManagedSQLite(ctx context.Context, db *sql.DB) (bool, error) {
	var managed bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='admin_state' COLLATE NOCASE)`).Scan(&managed)
	return managed, err
}

// Open initializes exactly one installation and restores it on every restart.
func Open(ctx context.Context, db *sql.DB, seed Config) (State, error) {
	s, _, err := OpenChecked(ctx, db, seed, nil)
	return s, err
}

// OpenChecked validates the effective snapshot against the deployment before
// commit. The check runs on the writer and must not query the database.
// The bool reports whether this transaction seeded the installation; a restart
// can still be at revision 1.
func OpenChecked(ctx context.Context, db *sql.DB, seed Config, check func(Config) error) (State, bool, error) {
	ddl := schema
	if postgres.IsDB(db) {
		ddl = postgres.DDL(ddl)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return State{}, false, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, ddl); err != nil {
		return State{}, false, err
	}
	initial, err := json.Marshal(seed)
	if err != nil {
		return State{}, false, err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO admin_state(id,installation,version,config,owners)
		VALUES(1,?,1,?,'{}') ON CONFLICT(id) DO NOTHING`, rand.Text(), string(initial))
	if err != nil {
		return State{}, false, err
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return State{}, false, err
	}
	var s State
	var config, owners []byte
	err = tx.QueryRowContext(ctx, `SELECT installation,version,config,owners FROM admin_state WHERE id=1`).
		Scan(&s.ID, &s.Version, &config, &owners)
	if err != nil {
		return State{}, false, err
	}
	if err := json.Unmarshal(config, &s.Config); err != nil {
		return State{}, false, err
	}
	if err := json.Unmarshal(owners, &s.Owners); err != nil {
		return State{}, false, err
	}
	if s.ID == "" || s.Version < 1 || s.Owners == nil {
		return State{}, false, errors.New("invalid stored admin state")
	}
	if err := Validate(s.Config); err != nil {
		return State{}, false, err
	}
	if err := references(s.Config); err != nil {
		return State{}, false, err
	}
	if check != nil {
		if err := check(s.Config); err != nil {
			return State{}, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return State{}, false, err
	}
	return s, inserted == 1, nil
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
