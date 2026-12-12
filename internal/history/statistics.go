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

func (s *SQLite) initStats(ctx context.Context) error {
	schema := statsSchema
	if s.pg {
		// Break time ties in the same byte order as Page.
		schema = postgres.DDL(strings.Replace(schema, "run TEXT", `run TEXT COLLATE "C"`, 1))
	}
	_, err := s.db.ExecContext(ctx, schema)
	return err
}

func (s *SQLite) RunIdentity(ctx context.Context, id string) (insights.Identity, error) {
	var v insights.Identity
	err := s.readDB().QueryRowContext(ctx, `SELECT project,pipeline,revision FROM pipeline_runs WHERE run=?`, id).
		Scan(&v.Project, &v.Pipeline, &v.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return v, nil // Standalone run.
	}
	return v, err
}

// ScanStats streams one compact projection per matching run, newest first.
// Include just the requested predicates to seek into the matching
// time index without sorting or reading unrelated windows.
func (s *SQLite) ScanStats(ctx context.Context, q insights.Query, visit func(insights.Projection)) error {
	if err := s.initStats(ctx); err != nil {
		return err
	}
	query := `SELECT value FROM execution_stats WHERE started>=? AND started<?`
	args := []any{q.From, q.To}
	if q.Project != "" {
		query += ` AND project=?`
		args = append(args, q.Project)
	}
	if q.Pipeline != "" {
		query += ` AND pipeline=?`
		args = append(args, q.Pipeline)
	}
	rows, err := s.readDB().QueryContext(ctx, query+` ORDER BY started DESC,run DESC`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var data sql.RawBytes
		if err := rows.Scan(&data); err != nil {
			return err
		}
		var p insights.Projection
		if err := json.Unmarshal(data, &p); err != nil {
			return err
		}
		if p.StartedAt < q.From || p.StartedAt >= q.To {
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

func (s *SQLite) candidates(ctx context.Context, after string, limit int) (ids []string, next string, err error) {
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
func (s *SQLite) ProjectStats(ctx context.Context, limit int) (bool, error) {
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

// ProjectCompleted lets a running coordinator index a batch of recently
// completed runs without waiting for the sweep to reach their IDs. The sweep
// still handles missed hints, startup recovery and other writers.
func (s *SQLite) ProjectCompleted(ctx context.Context, ids []string) error {
	if err := s.initStats(ctx); err != nil {
		return err
	}
	invalid, err := s.projectBatch(ctx, ids)
	return errors.Join(invalid, err)
}

func (s *SQLite) projectBatch(ctx context.Context, ids []string) (invalid, failure error) {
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
