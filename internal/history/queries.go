package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"nebula/internal/runs"
)

// One connection per SQLite adapter makes data_version a cheap change signal
// for commits by other processes. It is not a journal sequence number.
func (s *SQLite) Revision(ctx context.Context) (int64, error) {
	var version int64
	err := s.db.QueryRowContext(ctx, `PRAGMA data_version`).Scan(&version)
	return version, err
}

// Only the first, second (root declaration) and last event are needed, even
// for runs written before timestamps and live monitoring were introduced.
func (s *SQLite) List(ctx context.Context) ([]runs.Summary, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT first.run,
			coalesce(json_extract(CAST(root.body AS TEXT), '$.invocations[0].name'), ''),
			coalesce(json_extract(CAST(first.body AS TEXT), '$.at'), 0) AS started,
			last.seq, json_extract(CAST(last.body AS TEXT), '$.kind'),
			coalesce(json_extract(CAST(last.body AS TEXT), '$.at'), 0),
			json_type(CAST(last.body AS TEXT), '$.failure') IS NOT NULL,
			coalesce(a.at, 0), coalesce(a.cancel, 0),
			coalesce((SELECT max(seq) FROM logs WHERE run = first.run), 0)
		FROM events first
		LEFT JOIN events root ON root.run = first.run AND root.seq = 2
		JOIN events last ON last.run = first.run AND last.seq =
			(SELECT max(seq) FROM events WHERE run = first.run)
		LEFT JOIN activity a ON a.run = first.run
		WHERE first.seq = 1 ORDER BY started DESC, first.run DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []runs.Summary{}
	for rows.Next() {
		var run runs.Summary
		var kind string
		var at int64
		var failed bool
		if err := rows.Scan(&run.ID, &run.Name, &run.StartedAt, &run.Version, &kind,
			&at, &failed, &run.Heartbeat, &run.Canceling, &run.LogCursor); err != nil {
			return nil, err
		}
		switch kind {
		case "finished", "canceled":
			run.EndedAt, run.Heartbeat, run.Canceling = at, 0, false
			run.Status = "passed"
			if kind == "canceled" {
				run.Status = "canceled"
			} else if failed {
				run.Status = "failed"
			}
		default:
			run.Status = "running"
		}
		list = append(list, run)
	}
	return list, rows.Err()
}

func (s *SQLite) Heartbeat(ctx context.Context, id string, progress []runs.Progress) (bool, error) {
	body, err := json.Marshal(progress)
	if err != nil {
		return false, err
	}
	var cancel bool
	err = s.db.QueryRowContext(ctx, `INSERT INTO activity(run, at, progress) VALUES (?, ?, ?)
		ON CONFLICT(run) DO UPDATE SET at=excluded.at, progress=excluded.progress
		RETURNING cancel`, id, time.Now().UnixMicro(), body).Scan(&cancel)
	return cancel, err
}

func (s *SQLite) Activity(ctx context.Context, id string) (runs.Activity, error) {
	var a runs.Activity
	var body []byte
	err := s.db.QueryRowContext(ctx, `SELECT at, progress FROM activity WHERE run = ?`, id).Scan(&a.At, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return a, nil
	}
	if err == nil {
		err = json.Unmarshal(body, &a.Progress)
	}
	return a, err
}

func (s *SQLite) RequestCancel(ctx context.Context, id string, cutoff int64) (bool, error) {
	result, err := s.db.ExecContext(ctx, `UPDATE activity SET cancel=1 WHERE run=?1 AND at>=?2
		AND (SELECT json_extract(CAST(body AS TEXT), '$.kind') FROM events
			WHERE run=?1 ORDER BY seq DESC LIMIT 1) NOT IN ('finished','canceled')`, id, cutoff)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (s *SQLite) CancelRequested(ctx context.Context, id string) (bool, error) {
	var cancel bool
	err := s.db.QueryRowContext(ctx, `SELECT cancel FROM activity WHERE run = ?`, id).Scan(&cancel)
	return cancel, err
}

func (s *SQLite) AppendLogs(ctx context.Context, id string, logs []runs.Log) error {
	body, err := json.Marshal(logs)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO logs(run, body) VALUES (?, ?)`, id, body)
	return err
}

func (s *SQLite) Logs(ctx context.Context, id string, after int64) (runs.LogPage, error) {
	page := runs.LogPage{Cursor: after, Logs: []runs.Log{}}
	rows, err := s.db.QueryContext(ctx, `SELECT seq, body FROM logs WHERE run=? AND seq>? ORDER BY seq`, id, after)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var data sql.RawBytes
		var batch []runs.Log
		if err := rows.Scan(&page.Cursor, &data); err != nil {
			return page, err
		}
		if err := json.Unmarshal(data, &batch); err != nil {
			return page, err
		}
		page.Logs = append(page.Logs, batch...)
	}
	return page, rows.Err()
}
