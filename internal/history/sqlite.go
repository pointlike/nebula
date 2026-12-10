// Package history stores the engine's append-only event stream in SQLite.
package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"

	_ "modernc.org/sqlite"

	"nebula/internal/engine"
)

type SQLite struct {
	db *sql.DB
}

func Open(ctx context.Context, path string) (*SQLite, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	file := url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}
	db, err := sql.Open("sqlite", file.String()+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS events (
		run TEXT NOT NULL,
		seq INTEGER NOT NULL,
		body BLOB NOT NULL,
		PRIMARY KEY (run, seq)
	) WITHOUT ROWID;
	CREATE INDEX IF NOT EXISTS starts ON events(run) WHERE seq = 1;
	CREATE TABLE IF NOT EXISTS activity (
		run TEXT PRIMARY KEY, at INTEGER NOT NULL, progress BLOB NOT NULL,
		cancel INTEGER NOT NULL DEFAULT 0
	) WITHOUT ROWID;
	CREATE TABLE IF NOT EXISTS logs (
		seq INTEGER PRIMARY KEY, run TEXT NOT NULL, body BLOB NOT NULL
	);
	CREATE INDEX IF NOT EXISTS run_logs ON logs(run, seq)`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &SQLite{db: db}, nil
}

func (s *SQLite) Close() error { return s.db.Close() }

func (s *SQLite) Append(ctx context.Context, id string, version int, event engine.Event) error {
	body, err := json.Marshal(event)
	if err != nil {
		return err
	}
	// One statement is one atomic compare-and-append, even across processes.
	res, err := s.db.ExecContext(ctx, `INSERT INTO events(run, seq, body)
		SELECT ?1, ?2 + 1, ?3
		WHERE ?2 = (SELECT COALESCE(MAX(seq), 0) FROM events WHERE run = ?1)`, id, version, body)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return engine.ErrConflict
	}
	return err
}

func (s *SQLite) Load(ctx context.Context, id string) ([]engine.Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT seq, body FROM events WHERE run = ? ORDER BY seq`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []engine.Event
	for rows.Next() {
		var seq int
		var body sql.RawBytes
		if err := rows.Scan(&seq, &body); err != nil {
			return nil, err
		}
		if seq != len(events)+1 {
			return nil, fmt.Errorf("run %q: history gap before event %d", id, seq)
		}
		var event engine.Event
		if err := json.Unmarshal(body, &event); err != nil {
			return nil, fmt.Errorf("run %q event %d: %w", id, seq, err)
		}
		events = append(events, event)
	}
	return events, rows.Err()
}
