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

func (s *Service) Events(ctx context.Context, before int64, q string) ([]Event, error) {
	if before == 0 {
		before = 1<<63 - 1
	}
	const fields = `actor||' '||action||' '||target||' '||result`
	match := `instr(lower(` + fields + `),lower(?2))`
	if postgres.IsDB(s.readers) {
		// SQLite's lower() folds ASCII only. Treat wildcards literally on both.
		match = `strpos(lower((` + fields + `) COLLATE "C"),lower(?2 COLLATE "C"))`
	}
	rows, err := s.readers.QueryContext(ctx, `SELECT id,at,actor,action,target,result FROM access_audit
	 WHERE id<? AND (?2='' OR `+match+`>0) ORDER BY id DESC LIMIT 100`, before, q)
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
