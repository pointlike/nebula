package history

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"nebula/internal/engine"
)

// Keep the lineage after settlement, but only one private payload at a time:
// the launch input, then the outcome, then neither once the parent has it.
const childSchema = `
CREATE TABLE IF NOT EXISTS child_runs (
	parent TEXT NOT NULL, invocation INTEGER NOT NULL, child TEXT NOT NULL UNIQUE,
	name TEXT NOT NULL, input BLOB, input_hash TEXT NOT NULL,
	output BLOB, failure BLOB, result_hash TEXT, status TEXT NOT NULL DEFAULT '',
	ended INTEGER NOT NULL DEFAULT 0, delivered INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY(parent,invocation)
);
CREATE INDEX IF NOT EXISTS child_pending ON child_runs(parent,invocation) WHERE ended=0;
CREATE INDEX IF NOT EXISTS child_ready ON child_runs(parent,ended,invocation) WHERE ended<>0 AND delivered=0;`

func validChild(parent string, c engine.ChildRequest) bool {
	return parent != "" && c.Invocation > 0 && c.ID == engine.ChildID(parent, c.Invocation) &&
		c.Name != "" && utf8.ValidString(c.Name) && validChildPayload(c.Input, c.InputHash)
}

func validChildPayload(data []byte, digest string) bool {
	return utf8.Valid(data) && json.Valid(data) && hash(data) == digest
}

func (s *SQLite) registerChildren(ctx context.Context, tx *sql.Tx, parent string, children []engine.ChildRequest) error {
	// A coordinator may own an ID before its first journal entry. Standalone
	// histories don't have the coordinator's inbox.
	var inbox bool
	check := `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='submissions')`
	if s.pg {
		check = `SELECT to_regclass('submissions') IS NOT NULL`
	}
	if err := tx.QueryRowContext(ctx, check).Scan(&inbox); err != nil {
		return err
	}
	query := `INSERT INTO child_runs(parent,invocation,child,name,input,input_hash)
		SELECT ?1,?2,?3,?4,?5,?6
		WHERE NOT EXISTS (SELECT 1 FROM events WHERE run=?3)
		AND NOT EXISTS (SELECT 1 FROM retired_runs WHERE run=?3)
		AND NOT EXISTS (SELECT 1 FROM pipeline_runs WHERE run=?3)
		AND NOT EXISTS (SELECT 1 FROM launch_failures WHERE run=?3)
		AND NOT EXISTS (SELECT 1 FROM run_endings WHERE run=?3)
		AND NOT EXISTS (SELECT 1 FROM run_access WHERE run=?3)
		AND NOT EXISTS (SELECT 1 FROM logs WHERE run=?3)
		AND NOT EXISTS (SELECT 1 FROM activity WHERE run=?3)`
	if inbox {
		query += ` AND NOT EXISTS (SELECT 1 FROM submissions WHERE run=?3)`
	}
	stmt, err := tx.PrepareContext(ctx, query+` ON CONFLICT DO NOTHING`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, c := range children {
		if err := appended(stmt.ExecContext(ctx, parent, c.Invocation, c.ID, c.Name, []byte(c.Input), c.InputHash)); err != nil {
			return err
		}
	}
	return nil
}

// PendingChildren recovers the exact dispatch inputs, including for a launch
// interrupted before its first event. A closed wait cannot launch more work.
func (s *SQLite) PendingChildren(ctx context.Context, parent string) ([]engine.ChildRequest, error) {
	rows, err := s.readers.QueryContext(ctx, `SELECT invocation,child,name,input_hash,input FROM child_runs
		WHERE parent=? AND ended=0 AND delivered=0 ORDER BY invocation`, parent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var children []engine.ChildRequest
	for rows.Next() {
		var c engine.ChildRequest
		if err := rows.Scan(&c.Invocation, &c.ID, &c.Name, &c.InputHash, (*[]byte)(&c.Input)); err != nil {
			return nil, err
		}
		if !validChild(parent, c) {
			return nil, fmt.Errorf("run %q: invalid child request for invocation %d", parent, c.Invocation)
		}
		children = append(children, c)
	}
	return children, rows.Err()
}

// DueBranches is for a standalone owner still running other work. A receipt
// can advance a suspended grandchild's wake while the tree's ownership lock
// excludes the background service. Return the direct branches to resume,
// or zero for the owner, without loading any signal or program payloads.
func (s *SQLite) DueBranches(ctx context.Context, parent string, through int64) ([]engine.ID, error) {
	rows, err := s.readers.QueryContext(ctx, `WITH RECURSIVE tree(run,branch) AS (
		SELECT CAST(?1 AS TEXT),CAST(0 AS BIGINT) UNION
		SELECT c.child,CASE WHEN t.branch=0 THEN c.invocation ELSE t.branch END
		FROM tree t JOIN child_runs c ON c.parent=t.run WHERE c.ended=0
	)
	SELECT DISTINCT t.branch FROM tree t CROSS JOIN wakeups w WHERE w.run=t.run AND w.ready<=?2`, parent, through)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var due []engine.ID
	for rows.Next() {
		var id engine.ID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		due = append(due, id)
	}
	return due, rows.Err()
}

// FailChild settles a rejected launch. A concurrent start, prior rejection,
// or cancellation wins without replacing its outcome.
func (s *SQLite) FailChild(ctx context.Context, id string, cause error) error {
	if cause == nil {
		return errors.New("missing child launch failure")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	end := engine.Event{Kind: engine.Finished, At: time.Now().UnixMicro(), Failure: cmp.Or(cause.Error(), "child launch failed")}
	if errors.Is(cause, context.Canceled) {
		end.Kind = engine.Canceled
	}
	if _, err := finishChild(ctx, tx, id, end, true); err != nil {
		return err
	}
	return tx.Commit()
}

// A child ending and its parent's earlier wake are one decision. A parent
// that has already stopped still needs the end time, but no private payload.
func finishChild(ctx context.Context, tx *sql.Tx, id string, e engine.Event, prestart bool) (bool, error) {
	failure, digest := e.Failure, e.OutputHash
	if e.Kind == engine.Canceled {
		failure = cmp.Or(failure, context.Canceled.Error())
	}
	var diagnostic []byte
	if failure != "" {
		diagnostic = []byte(failure)
		digest = hash(diagnostic)
	}
	query := `UPDATE child_runs SET ended=?2,input=NULL,result_hash=?3,status=?6,
		output=CASE WHEN delivered=0 THEN ?4 ELSE output END,
		failure=CASE WHEN delivered=0 THEN ?5 ELSE failure END
		WHERE child=?1 AND ended=0`
	if prestart {
		query += ` AND NOT EXISTS (SELECT 1 FROM events WHERE run=?1)`
	}
	var parent string
	var closed bool
	ended := max(1, e.At)
	err := tx.QueryRowContext(ctx, query+` RETURNING parent,delivered`,
		id, ended, digest, []byte(e.ChildOutput), diagnostic, terminalStatus(e)).Scan(&parent, &closed)
	if errors.Is(err, sql.ErrNoRows) {
		if prestart {
			return false, nil
		}
		return false, engine.ErrConflict
	}
	if err == nil && !closed {
		_, err = tx.ExecContext(ctx, `UPDATE wakeups SET ready=?1 WHERE run=?2 AND ready>?1`, ended, parent)
	}
	return err == nil, err
}

// ChildResults nominates a delivery. Only the parent's compare-and-append
// consumes it. Limit bytes per batch without splitting an individual result.
func (s *SQLite) ChildResults(ctx context.Context, parent string) ([]engine.Result, error) {
	rows, err := s.readers.QueryContext(ctx, `SELECT invocation,child,output,coalesce(failure,''),result_hash,status
		FROM child_runs WHERE parent=? AND ended<>0 AND delivered=0 ORDER BY ended,invocation`, parent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var results []engine.Result
	var size int
	for rows.Next() {
		var r engine.Result
		var id, digest, status string
		if err := rows.Scan(&r.Invocation, &id, (*[]byte)(&r.Output), &r.Error, &digest, &status); err != nil {
			return nil, err
		}
		if status == engine.Canceled {
			r.Failure = &engine.Failure{Kind: engine.Canceled}
		}
		if r.Invocation <= 0 || id != engine.ChildID(parent, r.Invocation) || status != childStatus(r) ||
			(r.Error == "" && !validChildPayload(r.Output, digest)) ||
			(r.Error != "" && (r.Output != nil || hash([]byte(r.Error)) != digest)) {
			return nil, fmt.Errorf("run %q: invalid child result for invocation %d", parent, r.Invocation)
		}
		results = append(results, r)
		size += len(r.Output) + len(r.Error)
		if size >= 1<<20 {
			break
		}
	}
	return results, rows.Err()
}

func childStatus(r engine.Result) string {
	if r.Error == "" {
		return "passed"
	}
	if r.Failure != nil && r.Failure.Kind == engine.Canceled {
		return engine.Canceled
	}
	return "failed"
}

// Check the digest computed for the new checkpoint, not one supplied by
// the caller. Even identical bytes cannot switch between success and failure.
func consumeChildren(ctx context.Context, tx *sql.Tx, parent string, results []engine.Result) error {
	stmt, err := tx.PrepareContext(ctx, `UPDATE child_runs SET delivered=1,output=NULL,failure=NULL
		WHERE parent=? AND invocation=? AND child=? AND ended<>0 AND delivered=0
		AND result_hash=? AND status=?`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, r := range results {
		if err := appended(stmt.ExecContext(ctx, parent, r.Invocation, engine.ChildID(parent, r.Invocation),
			r.Checkpoint.Hash, childStatus(r))); err != nil {
			return err
		}
	}
	return nil
}
