// Package history stores the engine's append-only event stream in SQLite or PostgreSQL.
package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"

	_ "modernc.org/sqlite"

	"nebula/internal/engine"
	"nebula/internal/groupcommit"
	"nebula/internal/postgres"
)

// Store keeps a single journal writer and opens read connections on demand.
type Store struct {
	db        *sql.DB
	readers   *sql.DB
	path      string
	pg        bool
	stats     statsCursor
	analytics bool
	appends   groupcommit.Writer[appendRequest]
	// OnWaitingCanceled observes a committed terminal event for an ownerless
	// wait, including cancellations cascaded from an ancestor.
	OnWaitingCanceled func(id string, started, ended int64, seq int)
}

// Shared by the journal and source writers that enqueue signals.
const journalSchema = `
CREATE TABLE IF NOT EXISTS events (
	run TEXT NOT NULL,
	seq INTEGER NOT NULL,
	body BLOB NOT NULL,
	PRIMARY KEY (run, seq)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS starts ON events(run) WHERE seq = 1;
CREATE TABLE IF NOT EXISTS wakeups (
	run TEXT PRIMARY KEY, seq INTEGER NOT NULL, ready INTEGER NOT NULL,
	profile TEXT NOT NULL, metadata BLOB
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS next_wake ON wakeups(profile,ready) WHERE metadata IS NOT NULL;`

const runSchema = `
	CREATE TABLE IF NOT EXISTS run_attempts (
		run TEXT PRIMARY KEY, root TEXT NOT NULL, source TEXT NOT NULL, diagnostic INTEGER NOT NULL
	) WITHOUT ROWID;
	CREATE INDEX IF NOT EXISTS attempt_family ON run_attempts(root,run);
	CREATE INDEX IF NOT EXISTS attempt_source ON run_attempts(source,run);
	CREATE TABLE IF NOT EXISTS step_inputs (
		run TEXT NOT NULL, seq INTEGER NOT NULL, value BLOB NOT NULL,
		PRIMARY KEY(run,seq)
	) WITHOUT ROWID;
	CREATE TABLE IF NOT EXISTS pipeline_runs (
		run TEXT PRIMARY KEY, project TEXT NOT NULL, pipeline TEXT NOT NULL,
		revision TEXT NOT NULL, parameters BLOB NOT NULL
	) WITHOUT ROWID;
	CREATE TABLE IF NOT EXISTS launch_failures (
		run TEXT PRIMARY KEY, accepted INTEGER NOT NULL, ended INTEGER NOT NULL,
		message TEXT NOT NULL
	) WITHOUT ROWID;
	CREATE TABLE IF NOT EXISTS run_endings (
		run TEXT PRIMARY KEY, status TEXT NOT NULL, ended INTEGER NOT NULL
	) WITHOUT ROWID;
	CREATE INDEX IF NOT EXISTS ending_time ON run_endings(status,ended,run);
	CREATE TABLE IF NOT EXISTS run_pins (run TEXT PRIMARY KEY) WITHOUT ROWID;
	CREATE TABLE IF NOT EXISTS retired_runs (run TEXT PRIMARY KEY) WITHOUT ROWID;
	CREATE TABLE IF NOT EXISTS run_access (
		run TEXT PRIMARY KEY, actor TEXT NOT NULL, origin TEXT NOT NULL, run_as TEXT NOT NULL
	) WITHOUT ROWID;
	CREATE TABLE IF NOT EXISTS checkpoints (
		run TEXT NOT NULL, seq INTEGER NOT NULL, value BLOB NOT NULL,
		PRIMARY KEY(run,seq)
	) WITHOUT ROWID;
	CREATE TABLE IF NOT EXISTS previews (
		run TEXT NOT NULL, seq INTEGER NOT NULL, value BLOB NOT NULL,
		PRIMARY KEY(run,seq)
	) WITHOUT ROWID;
	CREATE TABLE IF NOT EXISTS activity (
		run TEXT PRIMARY KEY, at INTEGER NOT NULL, progress BLOB NOT NULL,
		cancel INTEGER NOT NULL DEFAULT 0
	) WITHOUT ROWID;`

const sqliteSchema = journalSchema + signalSchema + childSchema + objectSchema + runSchema + `
	CREATE TRIGGER IF NOT EXISTS retire_access AFTER INSERT ON retired_runs
	BEGIN
		DELETE FROM run_access WHERE run=NEW.run;
		DELETE FROM run_exports WHERE run=NEW.run;
	END;
	INSERT OR IGNORE INTO storage_identity(singleton,id) VALUES(1, lower(hex(randomblob(16))));
	CREATE TABLE IF NOT EXISTS logs (
		seq INTEGER PRIMARY KEY, run TEXT NOT NULL, body BLOB NOT NULL
	);
	CREATE INDEX IF NOT EXISTS run_logs ON logs(run, seq);
	CREATE VIEW IF NOT EXISTS event_headers AS
		SELECT run, seq, json_extract(CAST(body AS TEXT),'$.kind') AS kind,
			json_extract(CAST(body AS TEXT),'$.at') AS event_at,
			json_extract(CAST(body AS TEXT),'$.invocations[0].name') AS root_name,
			json_type(CAST(body AS TEXT),'$.failure') IS NOT NULL AS failed,
			json_extract(CAST(body AS TEXT),'$.wakeAt') AS wake_at
		FROM events;` + pageSchema + catalogIndex

// OpenAnalytics creates a dedicated adapter for projections and samples.
// Its revision observes journal commits and ignores its own analytics writes.
func OpenAnalytics(ctx context.Context, path string) (*Store, error) {
	s, err := Open(ctx, path)
	if err != nil {
		return nil, err
	}
	s.analytics = true
	return s, nil
}

func Open(ctx context.Context, path string) (*Store, error) {
	return open(ctx, path, "rwc")
}

// OpenExisting opens a writable history without creating a missing SQLite
// file. Let SQLite enforce this on every connection, including reconnects.
func OpenExisting(ctx context.Context, path string) (*Store, error) {
	return open(ctx, path, "rw")
}

func open(ctx context.Context, path, mode string) (*Store, error) {
	if postgres.IsPath(path) {
		return openPostgres(ctx, path)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	file := url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}
	// SendSignal must own the writer before it samples the receipt time
	// and reads the current journal prefix. Read-only snapshots stay deferred.
	db, err := sql.Open("sqlite", file.String()+"?mode="+mode+"&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.ExecContext(ctx, sqliteSchema)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	// A rare filter or large trace can take longer than the commit grace.
	// Never queue writes behind these scans. sql.Open connects lazily, so
	// standalone runs that never inspect history use only the writer.
	readers, err := sql.Open("sqlite", file.String()+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		db.Close()
		return nil, err
	}
	readers.SetMaxOpenConns(2)
	return &Store{
		db: db, readers: readers, path: abs,
		appends: groupcommit.New[appendRequest](64),
	}, nil
}

// SQLite can reuse the writer for point reads and dedicated analytics,
// avoiding another connection for standalone execution. A SELECT on the
// PostgreSQL writer would acquire the cluster-wide write fence.
func (s *Store) readDB() *sql.DB {
	if s.pg {
		return s.readers
	}
	return s.db
}

func (s *Store) Close() error { return errors.Join(s.readers.Close(), s.db.Close()) }

// The event, recovery values and deadline index have one commit point.
// In particular, a competing owner must win the version check before it
// can remove a wake-up or dispatch a retry.
func (s *Store) Append(ctx context.Context, id string, version int, event engine.Event) error {
	// Validate and hash private payloads before taking the writer.
	for _, c := range event.Children {
		if (event.Kind != engine.Ready && event.Kind != engine.Dispatched) || !validChild(id, c) {
			return fmt.Errorf("run %q: invalid child request for invocation %d", id, c.Invocation)
		}
	}
	if event.Kind == engine.Finished && event.Failure == "" && engine.IsChildID(id) {
		if !validChildPayload(event.ChildOutput, event.OutputHash) {
			return fmt.Errorf("run %q: invalid child output", id)
		}
	} else {
		event.ChildOutput = nil
	}
	body, values, err := split(event)
	if err != nil {
		return err
	}
	const appendEvent = `INSERT INTO events(run, seq, body)
		SELECT ?1, CAST(?2 AS BIGINT) + 1, ?3 WHERE `
	// The journal primary key supplies its last sequence directly.
	// An empty journal can only accept an explicit first append.
	insert := appendEvent + `?2 = (SELECT seq FROM events WHERE run=?1 ORDER BY seq DESC LIMIT 1)`
	if version == 0 {
		// Retirement and deletion commit together. Once the journal is
		// gone the version check alone would admit a second first event.
		insert = appendEvent + `NOT EXISTS (SELECT 1 FROM events WHERE run=?1)
			AND NOT EXISTS (SELECT 1 FROM launch_failures WHERE run=?1)
			AND NOT EXISTS (SELECT 1 FROM retired_runs WHERE run=?1)`
	}
	r := appendRequest{ctx: ctx, id: id, version: version, event: event, insert: insert, body: body, values: values}
	if version == 0 && engine.IsChildID(id) {
		if event.Kind != engine.Started {
			return engine.ErrConflict
		}
		r.childStartHash = hash(event.Input)
	}
	r.refs = objectRefs(event)
	if len(r.refs) > 0 {
		r.exports = exports(event)
	}
	if event.Kind == engine.Canceled || event.Kind == engine.Finished && event.Failure != "" {
		r.cancel = &cancellation{store: s, at: max(1, event.At)}
	}
	err = s.write(&r)
	if err == nil && r.cancel != nil {
		// Only the submitting caller reports committed cancellations. This
		// also keeps callbacks outside both the transaction and group lock.
		r.cancel.notify()
	}
	return err
}

// A standalone firing authorizes the retry or recovery itself. A child
// can be canceled by a different owner before even its first dispatch.
// The single-insert fast path must respect the same fence as group commits.
func (r *appendRequest) checkCancel() bool {
	e := &r.event
	return e.Kind == engine.Waiting || e.Kind == engine.Authorized || len(e.Children) != 0 ||
		e.Kind == engine.ChildCompleted || len(e.Attempts) != 0 &&
		(e.Kind == engine.Fired && !e.Queued || e.Kind == engine.Dispatched && engine.IsChildID(r.id))
}

func (s *Store) appendOne(r *appendRequest) error {
	event, values := r.event, r.values
	index := event.Rerun != nil || values.inputs != nil || r.childStartHash != "" || r.checkCancel() || len(event.Signals) != 0 ||
		event.Kind == engine.Signaled || event.Kind == engine.Fired || event.Kind == engine.Canceled || event.Kind == engine.Finished
	if !index && values.checkpoint == nil && values.preview == nil && len(r.refs) == 0 {
		return appended(s.db.ExecContext(r.ctx, r.insert, r.id, r.version, r.body))
	}
	tx, err := s.db.BeginTx(r.ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := s.apply(r.ctx, tx, r); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) apply(ctx context.Context, tx *sql.Tx, r *appendRequest) error {
	id, version, event := r.id, r.version, r.event
	insert, body, values := r.insert, r.body, r.values
	var err error
	if r.childStartHash != "" {
		// A stale launcher must not resurrect a denied or canceled child.
		insert += ` AND EXISTS (SELECT 1 FROM child_runs WHERE child=?1
			AND ended=0 AND delivered=0 AND input_hash=?4)`
		err = appended(tx.ExecContext(ctx, insert, id, version, body, r.childStartHash))
	} else if event.Kind == engine.Fired && len(event.Timers) == 1 {
		// A receipt may have committed since NextSignal without advancing
		// the journal. Fence the timer against that same inclusive cutoff.
		insert += ` AND NOT EXISTS (SELECT 1 FROM signals WHERE run=?1 AND closed=0 AND ready<=?4)`
		err = appended(tx.ExecContext(ctx, insert, id, version, body, event.Timers[0].Deadline))
		if err == engine.ErrConflict {
			// Only retry a stale choice. A changed journal belongs to a
			// competing owner, even if a new receipt also arrived.
			var current int
			if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(seq),0) FROM events WHERE run=?`, id).Scan(&current); err != nil {
				return err
			}
			if current == version {
				return engine.ErrSignalChanged
			}
		}
	} else {
		err = appended(tx.ExecContext(ctx, insert, id, version, body))
	}
	if err != nil {
		return err
	}
	if r.checkCancel() {
		var canceled bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM activity WHERE run=? AND cancel=1)`, id).Scan(&canceled); err != nil {
			return err
		}
		if canceled {
			return engine.ErrCanceled
		}
	}
	if req := event.Rerun; req != nil {
		if version != 0 || event.Kind != engine.Started || req.Source == id || req.Root == id {
			return engine.ErrConflict
		}
		diagnostic := 0
		if req.Only {
			diagnostic = 1
		}
		// A coordinator reserves the family at admission. A standalone
		// attempt must acquire its source pin here, in the Started commit.
		res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO run_attempts(run,root,source,diagnostic)
			SELECT ?1,?2,?3,?4 WHERE EXISTS (SELECT 1 FROM events WHERE run=?3 AND seq=1)`,
			id, req.Root, req.Source, diagnostic)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			var reserved bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM run_attempts
				WHERE run=? AND root=? AND source=? AND diagnostic=?)`, id, req.Root, req.Source, diagnostic).Scan(&reserved); err != nil {
				return err
			}
			if !reserved {
				return engine.ErrConflict
			}
		}
	}
	if err := recordObjects(ctx, tx, id, r.refs); err != nil {
		return err
	}
	for _, ref := range r.exports {
		if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO run_exports(run,digest,size) VALUES(?,?,?)", id, ref.Digest, ref.Size); err != nil {
			return err
		}
	}
	if len(event.Signals) != 0 {
		if err := registerSignals(ctx, tx, id, event); err != nil {
			return err
		}
	}
	if event.Kind == engine.Signaled {
		if err := consumeSignal(ctx, tx, id, event); err != nil {
			return err
		}
	}
	if len(event.Children) != 0 {
		if err := s.registerChildren(ctx, tx, id, event.Children); err != nil {
			return err
		}
	}
	if len(values.children) != 0 {
		if err := consumeChildren(ctx, tx, id, values.children); err != nil {
			return err
		}
	}
	if values.checkpoint != nil {
		if _, err := tx.ExecContext(ctx, `INSERT INTO checkpoints(run,seq,value) VALUES(?,?,?)`, id, version+1, values.checkpoint); err != nil {
			return err
		}
	}
	if values.inputs != nil {
		if _, err := tx.ExecContext(ctx, `INSERT INTO step_inputs(run,seq,value) VALUES(?,?,?)`, id, version+1, values.inputs); err != nil {
			return err
		}
	}
	if values.preview != nil {
		if _, err := tx.ExecContext(ctx, `INSERT INTO previews(run,seq,value) VALUES(?,?,?)`, id, version+1, values.preview); err != nil {
			return err
		}
	}
	switch event.Kind {
	case engine.Waiting:
		// A signal or child result can commit between the owner's last
		// poll and suspension. Keep the replayable WakeAt unchanged.
		minimum := "min"
		if s.pg {
			minimum = "least"
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO wakeups(run,seq,ready,profile,metadata)
			VALUES(?1,?2,`+minimum+`(
				coalesce((SELECT min(ready) FROM signals WHERE run=?1 AND closed=0 AND ready<?3),?3),
				coalesce((SELECT min(ended) FROM child_runs WHERE parent=?1 AND ended<>0 AND delivered=0 AND ended<?3),?3)
			),?4,?5)`,
			id, version+1, event.WakeAt, event.ResumeKey, event.ResumeData)
	case engine.Fired, engine.Signaled, engine.ChildCompleted, engine.Canceled:
		var result sql.Result
		result, err = tx.ExecContext(ctx, `DELETE FROM wakeups WHERE run=?`, id)
		if err == nil && event.Kind != engine.Canceled {
			if n, _ := result.RowsAffected(); n != 0 {
				_, err = tx.ExecContext(ctx, `INSERT INTO activity(run,at,progress) VALUES(?,?,'[]')
					ON CONFLICT(run) DO UPDATE SET at=excluded.at, progress=excluded.progress`, id, event.At)
			}
		}
	}
	if err != nil {
		return err
	}
	if event.Kind == engine.Finished || event.Kind == engine.Canceled {
		if err := s.recordEnd(ctx, tx, id, event); err != nil {
			return err
		}
		if r.cancel != nil {
			return r.cancel.descendants(ctx, tx, id)
		}
	}
	return nil
}

// Both engine termination and direct cancellation close any outstanding
// signal waits. Only root catalog runs publish completion triggers.
func (s *Store) recordEnd(ctx context.Context, tx *sql.Tx, id string, event engine.Event) error {
	const closeSignals = `UPDATE signals SET closed=1,data=NULL WHERE run=?1 AND closed=0`
	if engine.IsChildID(id) {
		if _, err := tx.ExecContext(ctx, closeSignals, id); err != nil {
			return err
		}
		_, err := finishChild(ctx, tx, id, event, false)
		return err
	}
	const ending = `INSERT INTO run_endings(run,status,ended)
		SELECT run,?2,?3 FROM pipeline_runs WHERE run=?1
		AND NOT EXISTS (SELECT 1 FROM run_attempts WHERE run=?1 AND diagnostic=1)`
	query := closeSignals + ";" + ending
	if s.pg {
		query = "WITH closed AS (" + closeSignals + ") " + ending
	}
	_, err := tx.ExecContext(ctx, query, id, terminalStatus(event), event.At)
	return err
}

func terminalStatus(event engine.Event) string {
	if event.Kind == engine.Canceled {
		return engine.Canceled
	}
	if event.Failure != "" {
		return "failed"
	}
	return "passed"
}

func appended(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return engine.ErrConflict
	}
	return err
}

func readEvents(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, id string) ([]engine.Event, error) {
	rows, err := db.QueryContext(ctx, `SELECT seq, body FROM events WHERE run = ? ORDER BY seq`, id)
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
