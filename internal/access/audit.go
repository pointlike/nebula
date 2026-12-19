package access

import (
	"context"
	"database/sql"
	"time"

	"nebula/internal/postgres"
)

const auditSchema = `
CREATE TABLE IF NOT EXISTS access_audit (
 id INTEGER PRIMARY KEY AUTOINCREMENT, at INTEGER NOT NULL, actor TEXT NOT NULL,
 action TEXT NOT NULL, target TEXT NOT NULL, result TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS audit_time ON access_audit(at);`

type Event struct {
	ID     int64  `json:"id"`
	At     int64  `json:"at"`
	Actor  string `json:"actor"`
	Action string `json:"action"`
	Target string `json:"target"`
	Result string `json:"result"`
}

type writer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func record(ctx context.Context, w writer, actor, action, target, result string) error {
	_, err := w.ExecContext(ctx, `INSERT INTO access_audit(at,actor,action,target,result) VALUES(?,?,?,?,?)`,
		time.Now().UnixMicro(), actor, action, target, result)
	return err
}

func (s *Service) Audit(ctx context.Context, actor, action, target, result string) error {
	return record(ctx, s.db, actor, action, target, result)
}

type AuditFilter struct {
	Before, From, To                     int64
	Query, Actor, Action, Target, Result string
}

func (s *Service) Events(ctx context.Context, f AuditFilter) ([]Event, error) {
	// Only add active predicates. In particular unfiltered paging can seek
	// directly on the primary key without folding or concatenating row text.
	query := `SELECT id,at,actor,action,target,result FROM access_audit WHERE 1=1`
	var args []any
	add := func(condition string, value any) {
		query += " AND " + condition
		args = append(args, value)
	}
	if f.Before > 0 {
		add("id<?", f.Before)
	}
	if f.From > 0 {
		add("at>=?", f.From)
	}
	if f.To > 0 {
		add("at<?", f.To)
	}
	pg := postgres.IsDB(s.readers)
	match := func(column, value string) {
		if value == "" {
			return
		}
		// SQLite's lower() folds ASCII only. Treat wildcards literally on both.
		if pg {
			add(`strpos(lower((`+column+`) COLLATE "C"),lower(? COLLATE "C"))>0`, value)
		} else {
			add(`instr(lower(`+column+`),lower(?))>0`, value)
		}
	}
	match(`actor||' '||action||' '||target||' '||result`, f.Query)
	match("actor", f.Actor)
	match("action", f.Action)
	match("target", f.Target)
	match("result", f.Result)
	rows, err := s.readers.QueryContext(ctx, query+` ORDER BY id DESC LIMIT 100`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.At, &e.Actor, &e.Action, &e.Target, &e.Result); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Service) Expire(ctx context.Context, before time.Time) error {
	for {
		res, err := s.db.ExecContext(ctx, `DELETE FROM access_audit WHERE id IN (SELECT id FROM access_audit WHERE at<? LIMIT 500)`, before.UnixMicro())
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n < 500 {
			return err
		}
	}
}
