package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"nebula/internal/engine"
	"nebula/internal/runs"
)

// One connection per SQLite adapter makes data_version a cheap change signal
// for external commits. A normal writer must include its own cancellations
// too. Analytics writes must not wake idle dashboards or restart sweeps.
func (s *SQLite) Revision(ctx context.Context) (int64, error) {
	var version int64
	query := `SELECT data_version + total_changes() FROM pragma_data_version`
	if s.analytics {
		query = `PRAGMA data_version`
	}
	err := s.db.QueryRowContext(ctx, query).Scan(&version)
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
			coalesce(json_extract(CAST(last.body AS TEXT), '$.wakeAt'), 0),
			coalesce((SELECT max(seq) FROM logs WHERE run = first.run), 0),
			coalesce(p.project,''), coalesce(p.pipeline,''), coalesce(p.revision,'')
		FROM events first
		LEFT JOIN events root ON root.run = first.run AND root.seq = 2
		JOIN events last ON last.run = first.run AND last.seq =
			(SELECT max(seq) FROM events WHERE run = first.run)
		LEFT JOIN activity a ON a.run = first.run
		LEFT JOIN pipeline_runs p ON p.run = first.run
		WHERE first.seq = 1
		UNION ALL
		SELECT f.run, p.pipeline, f.accepted, 0, 'finished', f.ended, 1, 0, 0, 0, 0,
			p.project, p.pipeline, p.revision
		FROM launch_failures f JOIN pipeline_runs p USING(run)
		ORDER BY started DESC, 1 DESC`)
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
			&at, &failed, &run.Heartbeat, &run.Canceling, &run.WakeAt, &run.LogCursor,
			&run.Project, &run.Pipeline, &run.Revision); err != nil {
			return nil, err
		}
		switch kind {
		case engine.Waiting:
			run.Status, run.Heartbeat, run.Canceling = engine.Waiting, 0, false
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

// A rejected launch never entered the engine. Expose its status for
// inspection without manufacturing any replayable journal decisions.
func (s *SQLite) LaunchFailure(ctx context.Context, id string) (runs.Detail, error) {
	var d runs.Detail
	err := s.db.QueryRowContext(ctx, `SELECT accepted,ended,message FROM launch_failures WHERE run=?`, id).
		Scan(&d.StartedAt, &d.EndedAt, &d.Error)
	if errors.Is(err, sql.ErrNoRows) {
		return d, runs.ErrNotFound
	}
	d.Status = "failed"
	d.DurationUs = d.EndedAt - d.StartedAt
	return d, err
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
	// A waiting run has no owner. Race its next firing with a terminal
	// compare-and-append, then fall back to signaling a live writer.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	end := engine.Event{Kind: engine.Canceled, At: time.Now().UnixMicro(), Failure: "context canceled", Issue: &engine.Failure{Kind: engine.Canceled}}
	body, err := json.Marshal(end)
	if err != nil {
		return false, err
	}
	var started int64
	var seq int
	err = tx.QueryRowContext(ctx, `INSERT INTO events(run,seq,body)
		SELECT run,seq+1,?2 FROM events WHERE run=?1 AND seq=(SELECT max(seq) FROM events WHERE run=?1)
		AND json_extract(CAST(body AS TEXT),'$.kind')='waiting'
		RETURNING seq,coalesce((SELECT cast(json_extract(CAST(body AS TEXT),'$.at') AS INTEGER)
			FROM events WHERE run=?1 AND seq=1),0)`, id, body).Scan(&seq, &started)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if err == nil {
		if err := recordEnd(ctx, tx, id, end); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM wakeups WHERE run=?`, id); err != nil {
			return false, err
		}
		if err := tx.Commit(); err != nil {
			return false, err
		}
		if s.OnWaitingCanceled != nil {
			s.OnWaitingCanceled(id, started, end.At, seq)
		}
		return true, nil
	}
	result, err := tx.ExecContext(ctx, `UPDATE activity SET cancel=1 WHERE run=?1 AND at>=?2
		AND (SELECT json_extract(CAST(body AS TEXT), '$.kind') FROM events
			WHERE run=?1 ORDER BY seq DESC LIMIT 1) NOT IN ('finished','canceled')`, id, cutoff)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, tx.Commit()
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
