package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"nebula/internal/insights"
	"nebula/internal/postgres"
	"nebula/internal/runs"
)

// This table is disposable. No trigger or journal write depends on its
// presence, format or integrity.
const statsSchema = `
CREATE TABLE IF NOT EXISTS execution_stats (
	run TEXT PRIMARY KEY, started INTEGER NOT NULL, project TEXT NOT NULL,
	pipeline TEXT NOT NULL, value BLOB NOT NULL
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS execution_time ON execution_stats(started, run);
CREATE INDEX IF NOT EXISTS execution_project ON execution_stats(project, started, run);
CREATE INDEX IF NOT EXISTS execution_pipeline ON execution_stats(pipeline, started, run);
CREATE INDEX IF NOT EXISTS execution_scope ON execution_stats(project, pipeline, started, run);`

func (s *Store) initStats(ctx context.Context) error {
	schema := statsSchema
	if s.pg {
		// Break time ties in the same byte order as Page.
		schema = postgres.DDL(strings.Replace(schema, "run TEXT", `run TEXT COLLATE "C"`, 1))
	}
	_, err := s.db.ExecContext(ctx, schema)
	return err
}

func (s *Store) RunIdentity(ctx context.Context, id string) (insights.Identity, error) {
	var v insights.Identity
	err := s.readDB().QueryRowContext(ctx, `SELECT project,pipeline,revision FROM pipeline_runs WHERE run=?`, id).
		Scan(&v.Project, &v.Pipeline, &v.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return v, nil // Standalone run.
	}
	return v, err
}

// PreviousSuccess looks up the candidate in the journal so even an active or
// just-finished run can be compared. Seek backward in its projection scope,
// excluding all ties at the candidate's start time.
func (s *Store) PreviousSuccess(ctx context.Context, id string) (string, error) {
	page, err := s.Page(ctx, runs.PageQuery{ID: id, Limit: 1})
	if err != nil {
		return "", err
	}
	if len(page.Runs) == 0 {
		return "", runs.ErrNotFound
	}
	r := page.Runs[0]
	if r.Pipeline == "" {
		r.Pipeline = r.Name
	}
	if err := s.initStats(ctx); err != nil {
		return "", err
	}
	status := `json_extract(CAST(value AS TEXT),'$.status')`
	if s.pg {
		status = `history_event(value)->>'status'`
	}
	var prior string
	err = s.readers.QueryRowContext(ctx, `SELECT run FROM execution_stats
		WHERE project=? AND pipeline=? AND started<? AND `+status+`='passed'
		ORDER BY started DESC,run DESC LIMIT 1`, r.Project, r.Pipeline, r.StartedAt).Scan(&prior)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return prior, err
}

// ScanStats streams one compact projection per matching run, newest first.
// Include just the requested predicates to seek into the matching
// time index without sorting or reading unrelated windows.
func (s *Store) ScanStats(ctx context.Context, q insights.Query, visit func(insights.Projection)) error {
	if err := s.initStats(ctx); err != nil {
		return err
	}
	query := `SELECT started,value FROM execution_stats WHERE started>=? AND started<?`
	args := []any{q.From, q.To}
	if q.Project != "" || q.ExactProject {
		query += ` AND project=?`
		args = append(args, q.Project)
	}
	if q.Pipeline != "" {
		query += ` AND pipeline=?`
		args = append(args, q.Pipeline)
	}
	if q.RecoveredOnly {
		// Filter before LIMIT so a rare recovery isn't buried by newer runs.
		if s.pg {
			query += ` AND CAST(history_event(value)->>'recoveries' AS BIGINT)>0`
		} else {
			query += ` AND json_extract(CAST(value AS TEXT),'$.recoveries')>0`
		}
	}
	query += ` ORDER BY started DESC,run DESC`
	if q.Limit > 0 {
		query += ` LIMIT ?`
		args = append(args, q.Limit)
	}
	rows, err := s.readDB().QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var started int64
	var data sql.RawBytes
	for rows.Next() {
		if err := rows.Scan(&started, &data); err != nil {
			return err
		}
		var p insights.Projection
		// Avoid allocating step maps and per-call durations for the preceding
		// period and for drill-downs that only need the list of runs.
		var dst any = &p
		if started < q.StepsFrom {
			dst = &p.Run
		}
		if err := json.Unmarshal(data, dst); err != nil {
			return err
		}
		if p.StartedAt != started {
			return fmt.Errorf("run %q: invalid statistics timestamp", p.ID)
		}
		for _, step := range p.Steps {
			if step == nil {
				return fmt.Errorf("run %q: missing step statistics", p.ID)
			}
		}
		visit(p)
	}
	return rows.Err()
}

type statsCursor struct {
	mu       sync.Mutex
	after    string
	revision int64
	caughtUp bool
}

// A timestamp watermark would miss late completions and clock changes.
// Page the run keys instead.
// Even when all keys are projected, one poll visits at most
// this many keys and touches no event bodies for already indexed runs.
const statsPage = 1024

func (s *Store) candidates(ctx context.Context, after string, limit int) (ids []string, next string, err error) {
	from := `events e INDEXED BY starts`
	terminalSQL := `CASE WHEN json_valid(CAST(body AS TEXT))
		THEN coalesce(json_extract(CAST(body AS TEXT),'$.kind'),'') IN ('finished','canceled')
		ELSE 1 END`
	if s.pg {
		from = `events e`
		terminalSQL = `coalesce(history_event(body)->>'kind' IN ('finished','canceled'),TRUE)`
	}
	rows, err := s.readDB().QueryContext(ctx, `
		SELECT e.run, CASE
			WHEN EXISTS (SELECT 1 FROM execution_stats s WHERE s.run=e.run) THEN FALSE
			WHEN EXISTS (SELECT 1 FROM run_attempts a WHERE a.run=e.run AND a.diagnostic=1) THEN FALSE
			ELSE (SELECT `+terminalSQL+` FROM events WHERE run=e.run ORDER BY seq DESC LIMIT 1)
			END
		FROM `+from+` WHERE e.seq=1 AND e.run>?1
		UNION ALL
		SELECT f.run, NOT EXISTS (SELECT 1 FROM execution_stats s WHERE s.run=f.run)
		FROM launch_failures f WHERE f.run>?1
		ORDER BY 1 LIMIT ?2`, after, statsPage)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	var count int
	for rows.Next() {
		var id string
		var terminal bool
		if err := rows.Scan(&id, &terminal); err != nil {
			return nil, "", err
		}
		if terminal {
			ids = append(ids, id)
		}
		count++
		if len(ids) == limit || count == statsPage {
			return ids, id, nil
		}
	}
	return ids, "", rows.Err()
}

// ProjectStats catches up on first use and after restart, then checks for
// changes (including other processes) and advances a bounded sweep per poll.
// A true result asks the caller to schedule another batch promptly.
func (s *Store) ProjectStats(ctx context.Context, limit int) (bool, error) {
	if limit < 1 {
		return false, errors.New("statistics batch limit must be positive")
	}
	c := &s.stats
	c.mu.Lock()
	defer c.mu.Unlock()
	revision := c.revision
	if c.after == "" {
		var err error
		revision, err = s.Revision(ctx)
		if err != nil || c.caughtUp && revision == c.revision {
			return false, err
		}
		if err := s.initStats(ctx); err != nil {
			return false, err
		}
	}
	ids, next, err := s.candidates(ctx, c.after, limit)
	if err != nil {
		return false, err
	}
	invalid, err := s.projectBatch(ctx, ids)
	if err != nil {
		return false, err
	}
	// Remember the revision at the start of the sweep only after the batch
	// commits. A cancellation or failed write must be retried even when idle.
	c.revision, c.after = revision, next
	if next == "" {
		c.caughtUp = true
	}
	return next != "" && (!c.caughtUp || len(ids) == limit), invalid
}

// ProjectRecent is the standalone inspector's bounded substitute for a
// background indexer. Seek a fixed page of starts *before* checking the
// name or reading any last events. Already indexed runs need no decoding.
func (s *Store) ProjectRecent(ctx context.Context, root string) error {
	if err := s.initStats(ctx); err != nil {
		return err
	}
	order := started + ` DESC,run DESC`
	if s.pg {
		order = postgresStarted + ` DESC,run COLLATE "C" DESC`
	}
	rows, err := s.readDB().QueryContext(ctx, `
		WITH recent AS (SELECT run FROM events WHERE seq=1 ORDER BY `+order+` LIMIT 64)
		SELECT r.run FROM recent r
		WHERE NOT EXISTS (SELECT 1 FROM execution_stats WHERE run=r.run)
			AND NOT EXISTS (SELECT 1 FROM run_attempts WHERE run=r.run AND diagnostic=1)
			AND NOT EXISTS (SELECT 1 FROM pipeline_runs WHERE run=r.run)
			AND (SELECT root_name FROM event_headers WHERE run=r.run AND seq=2)=?
			AND (SELECT kind='finished' AND NOT failed FROM event_headers
				WHERE run=r.run ORDER BY seq DESC LIMIT 1)
		LIMIT 8`, root)
	if err != nil {
		return err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	invalid, err := s.projectBatch(ctx, ids)
	return errors.Join(invalid, err)
}

// ProjectCompleted lets a running coordinator index a batch of recently
// completed runs without waiting for the sweep to reach their IDs. The sweep
// still handles missed hints, startup recovery and other writers.
func (s *Store) ProjectCompleted(ctx context.Context, ids []string) error {
	if err := s.initStats(ctx); err != nil {
		return err
	}
	invalid, err := s.projectBatch(ctx, ids)
	return errors.Join(invalid, err)
}

func (s *Store) projectBatch(ctx context.Context, ids []string) (invalid, failure error) {
	// Decode, validate and aggregate before taking the writer. One broken
	// run must not starve other runs in the batch.
	service := insights.Service{Store: s}
	args := make([]any, 0, 5*len(ids))
	for _, id := range ids {
		p, err := service.Project(ctx, id)
		if errors.Is(err, runs.ErrNotFound) {
			// A sweep key or completion hint can outlive the journal.
			continue
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			invalid = errors.Join(invalid, fmt.Errorf("project run %q: %w", id, err))
			continue
		}
		if p.ID == "" {
			continue
		}
		data, err := json.Marshal(p)
		if err != nil {
			return nil, err
		}
		args = append(args, p.ID, p.StartedAt, p.Project, p.Pipeline, data)
	}
	if len(args) == 0 {
		return invalid, nil
	}
	// One atomic statement per bounded batch keeps the writer free
	// between batches. Only placeholders, never values, enter the SQL text.
	row := `(?,?,?,?,?)`
	if s.pg {
		// A standalone VALUES expression otherwise infers untyped inputs as text.
		row = `(?,CAST(? AS BIGINT),?,?,CAST(? AS BYTEA))`
	}
	values := row + strings.Repeat(","+row, len(args)/5-1)
	// A run retired while Project decoded its events must not reappear.
	_, err := s.db.ExecContext(ctx, `WITH batch(run,started,project,pipeline,value) AS (VALUES `+values+`)
		INSERT INTO execution_stats(run,started,project,pipeline,value)
		SELECT * FROM batch b WHERE NOT EXISTS (SELECT 1 FROM retired_runs WHERE run=b.run)
		ON CONFLICT(run) DO NOTHING`, args...)
	return invalid, err
}
