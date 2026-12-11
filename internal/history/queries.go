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

// One writer connection per adapter makes data_version a cheap change signal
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

// Guard invalid JSON so a broken journal can't prevent indexing other runs.
const started = `CASE WHEN json_valid(CAST(body AS TEXT))
	THEN json_extract(CAST(body AS TEXT),'$.at') END`

const pageSchema = `;
CREATE INDEX IF NOT EXISTS run_time ON events(` + started + `,run) WHERE seq=1;
CREATE INDEX IF NOT EXISTS launch_time ON launch_failures(accepted,run);
CREATE INDEX IF NOT EXISTS pipeline_scope ON pipeline_runs(project,pipeline);`

// Merge ordered keys before looking up root, last event, activity or logs.
// Search and display status need actual summaries: stream those until Collect
// has enough matches instead of limiting the candidates prematurely.
func pageSQL(q runs.PageQuery) (string, []any) {
	limit := -1
	if q.Limit > 0 && q.Search == "" && q.Status == "" {
		limit = q.Limit + 1
	}
	args := []any{sql.Named("limit", limit)}
	starts := `SELECT run, ` + started + ` AS started, NULL AS ended FROM events`
	if q.Project != "" || q.Pipeline != "" {
		starts += ` JOIN pipeline_runs USING(run)`
	}
	var filter string
	if q.Project != "" {
		filter += ` AND project=:project`
		args = append(args, sql.Named("project", q.Project))
	}
	if q.Pipeline != "" {
		filter += ` AND pipeline=:pipeline`
		args = append(args, sql.Named("pipeline", q.Pipeline))
	}
	if q.ID != "" {
		filter += ` AND run=:id`
		args = append(args, sql.Named("id", q.ID))
	}
	starts += ` WHERE seq=1` + filter
	failures := `SELECT run,accepted,ended FROM launch_failures JOIN pipeline_runs USING(run) WHERE 1` + filter
	if c := q.Before; c != nil && q.ID == "" {
		// SQLite can't seek a tuple beginning with an expression. Split it
		// into two seeks. IN (SELECT ...) keeps the tied range in index
		// order; equality makes SQLite sort every remaining tie.
		starts += ` AND started IN (SELECT :at) AND run<:before
			UNION ALL ` + starts + ` AND started<:at`
		failures += ` AND (accepted,run)<(:at,:before)`
		args = append(args, sql.Named("at", c.StartedAt), sql.Named("before", c.ID))
	}
	return `WITH first AS (` + starts + ` UNION ALL ` + failures + `
			ORDER BY started DESC,run DESC LIMIT :limit)
		SELECT first.run,
			CASE WHEN first.ended IS NOT NULL THEN p.pipeline ELSE
				coalesce(json_extract(CAST(root.body AS TEXT), '$.invocations[0].name'), '') END,
			first.started, coalesce(last.seq,0),
			CASE WHEN first.ended IS NOT NULL THEN 'finished' ELSE json_extract(CAST(last.body AS TEXT), '$.kind') END,
			coalesce(first.ended,json_extract(CAST(last.body AS TEXT), '$.at')),
			first.ended IS NOT NULL OR json_type(CAST(last.body AS TEXT), '$.failure') IS NOT NULL,
			coalesce(a.at, 0), coalesce(a.cancel, 0),
			coalesce(json_extract(CAST(last.body AS TEXT), '$.wakeAt'), 0),
			coalesce((SELECT max(seq) FROM logs WHERE run = first.run AND first.ended IS NULL), 0),
			coalesce(p.project,''), coalesce(p.pipeline,''), coalesce(p.revision,'')
		FROM first
		LEFT JOIN events root ON root.run = first.run AND root.seq = 2
		LEFT JOIN events last ON last.run = first.run AND last.seq =
			(SELECT max(seq) FROM events WHERE run = first.run)
		LEFT JOIN activity a ON a.run = first.run
		LEFT JOIN pipeline_runs p ON p.run = first.run
		ORDER BY first.started DESC,first.run DESC`, args
}

func (s *SQLite) List(ctx context.Context) ([]runs.Summary, error) {
	list := []runs.Summary{}
	err := s.scanRuns(ctx, runs.PageQuery{}, func(run runs.Summary) bool {
		list = append(list, run)
		return true
	})
	if err != nil {
		return nil, err
	}
	return list, nil
}

func (s *SQLite) Page(ctx context.Context, q runs.PageQuery) (runs.Page, error) {
	return q.Collect(func(visit func(runs.Summary) bool) error {
		return s.scanRuns(ctx, q, visit)
	})
}

func (s *SQLite) scanRuns(ctx context.Context, q runs.PageQuery, visit func(runs.Summary) bool) error {
	query, args := pageSQL(q)
	rows, err := s.readers.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var run runs.Summary
	var kind string
	var at int64
	var failed bool
	for rows.Next() {
		run = runs.Summary{}
		if err := rows.Scan(&run.ID, &run.Name, &run.StartedAt, &run.Version, &kind,
			&at, &failed, &run.Heartbeat, &run.Canceling, &run.WakeAt, &run.LogCursor,
			&run.Project, &run.Pipeline, &run.Revision); err != nil {
			return err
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
		if !visit(run) {
			break
		}
	}
	return rows.Err()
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
	err = s.db.QueryRowContext(ctx, `INSERT INTO activity(run, at, progress)
		SELECT ?1,?2,?3 WHERE NOT EXISTS (SELECT 1 FROM retired_runs WHERE run=?1)
		ON CONFLICT(run) DO UPDATE SET at=excluded.at, progress=excluded.progress
		RETURNING cancel`, id, time.Now().UnixMicro(), body).Scan(&cancel)
	if errors.Is(err, sql.ErrNoRows) {
		return false, engine.ErrConflict
	}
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
		RETURNING seq,(SELECT json_extract(CAST(body AS TEXT),'$.at')
			FROM events WHERE run=?1 AND seq=1)`, id, body).Scan(&seq, &started)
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
	return appended(s.db.ExecContext(ctx, `INSERT INTO logs(run, body)
		SELECT ?1,?2 WHERE NOT EXISTS (SELECT 1 FROM retired_runs WHERE run=?1)`, id, body))
}

func (s *SQLite) Logs(ctx context.Context, id string, after int64) (runs.LogPage, error) {
	page := runs.LogPage{Cursor: after, Logs: []runs.Log{}}
	rows, err := s.readers.QueryContext(ctx, `SELECT seq, body FROM logs WHERE run=? AND seq>? ORDER BY seq`, id, after)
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
