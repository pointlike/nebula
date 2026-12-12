// Package history stores the engine's append-only event stream in SQLite.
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
)

type SQLite struct {
	db        *sql.DB
	readers   *sql.DB
	path      string
	stats     statsCursor
	analytics bool
	appends   groupcommit.Writer[appendRequest]
	// OnWaitingCanceled observes a committed terminal event written directly
	// by RequestCancel, outside the engine's active execution recorder.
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

// OpenAnalytics dedicates one connection to projections and samples. It
// observes journal commits from other connections, never its own writes.
func OpenAnalytics(ctx context.Context, path string) (*SQLite, error) {
	s, err := Open(ctx, path)
	if err != nil {
		return nil, err
	}
	s.analytics = true
	return s, nil
}

func Open(ctx context.Context, path string) (*SQLite, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	file := url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}
	// SendSignal must own the writer before it samples the receipt time
	// and reads the current journal prefix. Read-only snapshots stay deferred.
	db, err := sql.Open("sqlite", file.String()+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.ExecContext(ctx, journalSchema+signalSchema+objectSchema+`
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
	CREATE TABLE IF NOT EXISTS run_pins (run TEXT PRIMARY KEY) WITHOUT ROWID;
	CREATE TABLE IF NOT EXISTS retired_runs (run TEXT PRIMARY KEY) WITHOUT ROWID;
	CREATE TABLE IF NOT EXISTS run_access (
		run TEXT PRIMARY KEY, actor TEXT NOT NULL, origin TEXT NOT NULL, run_as TEXT NOT NULL
	) WITHOUT ROWID;
	CREATE TRIGGER IF NOT EXISTS retire_access AFTER INSERT ON retired_runs
	BEGIN
		DELETE FROM run_access WHERE run=NEW.run;
		DELETE FROM run_exports WHERE run=NEW.run;
	END;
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
	) WITHOUT ROWID;
	CREATE TABLE IF NOT EXISTS logs (
		seq INTEGER PRIMARY KEY, run TEXT NOT NULL, body BLOB NOT NULL
	);
	CREATE INDEX IF NOT EXISTS run_logs ON logs(run, seq)`+pageSchema)
	if err != nil {
		db.Close()
		return nil, err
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
	return &SQLite{
		db: db, readers: readers, path: abs,
		appends: groupcommit.New[appendRequest](64),
	}, nil
}

func (s *SQLite) Close() error { return errors.Join(s.readers.Close(), s.db.Close()) }

// The event, recovery values and deadline index have one commit point.
// In particular, a competing owner must win the version check before it
// can remove a wake-up or dispatch a retry.
func (s *SQLite) Append(ctx context.Context, id string, version int, event engine.Event) error {
	body, values, err := split(event)
	if err != nil {
		return err
	}
	insert := `INSERT INTO events(run, seq, body)
		SELECT ?1, ?2 + 1, ?3
		WHERE ?2 = (SELECT COALESCE(MAX(seq), 0) FROM events WHERE run = ?1)`
	if version == 0 {
		// Retirement and deletion commit together. Once the journal is
		// gone the version check alone would admit a second first event.
		insert += ` AND NOT EXISTS (SELECT 1 FROM launch_failures WHERE run = ?1)
			AND NOT EXISTS (SELECT 1 FROM retired_runs WHERE run = ?1)`
	}
	r := appendRequest{ctx: ctx, id: id, version: version, event: event, insert: insert, body: body, values: values}
	r.refs = objectRefs(event)
	if len(r.refs) > 0 {
		r.exports = exports(event)
	}
	if s.appends.TryLock() {
		defer s.appends.Unlock()
		return s.appendOne(&r)
	}
	size := len(body) + len(values.checkpoint) + len(values.preview)
	if event.Kind == engine.Waiting {
		size += len(event.ResumeData)
	}
	if len(r.refs) > 0 {
		size += len(r.refs) * (len(id) + len(r.refs[0]))
	}
	return s.appends.Join(ctx, r, size, s.commitGroup)
}

func (s *SQLite) appendOne(r *appendRequest) error {
	event, values := r.event, r.values
	index := len(event.Signals) != 0 || event.Kind == engine.Signaled || event.Kind == engine.Authorized ||
		event.Kind == engine.Waiting || event.Kind == engine.Fired || event.Kind == engine.Canceled || event.Kind == engine.Finished
	if !index && values.checkpoint == nil && values.preview == nil && len(r.refs) == 0 {
		return appended(s.db.ExecContext(r.ctx, r.insert, r.id, r.version, r.body))
	}
	tx, err := s.db.BeginTx(r.ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := r.apply(r.ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *appendRequest) apply(ctx context.Context, tx *sql.Tx) error {
	id, version, event := r.id, r.version, r.event
	insert, body, values := r.insert, r.body, r.values
	var err error
	if event.Kind == engine.Fired && len(event.Timers) == 1 {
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
	if values.checkpoint != nil {
		if _, err := tx.ExecContext(ctx, `INSERT INTO checkpoints(run,seq,value) VALUES(?,?,?)`, id, version+1, values.checkpoint); err != nil {
			return err
		}
	}
	if values.preview != nil {
		if _, err := tx.ExecContext(ctx, `INSERT INTO previews(run,seq,value) VALUES(?,?,?)`, id, version+1, values.preview); err != nil {
			return err
		}
	}
	// A standalone firing authorizes the retry or recovery itself.
	// Scheduled attempts have a separate authorization fence.
	authorizes := event.Kind == engine.Authorized || event.Kind == engine.Fired && !event.Queued && len(event.Attempts) != 0
	if event.Kind == engine.Waiting || authorizes {
		var canceled bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM activity WHERE run=? AND cancel=1)`, id).Scan(&canceled); err != nil {
			return err
		}
		if canceled {
			return engine.ErrCanceled
		}
	}
	switch event.Kind {
	case engine.Waiting:
		// A receipt may have committed between the owner's last inbox
		// check and suspension. Keep the replayable WakeAt unchanged.
		_, err = tx.ExecContext(ctx, `INSERT INTO wakeups(run,seq,ready,profile,metadata)
			VALUES(?1,?2,coalesce((SELECT min(ready) FROM signals WHERE run=?1 AND closed=0 AND ready<?3),?3),?4,?5)`,
			id, version+1, event.WakeAt, event.ResumeKey, event.ResumeData)
	case engine.Fired, engine.Signaled, engine.Canceled:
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
		return recordEnd(ctx, tx, id, event)
	}
	return nil
}

// Both engine termination and direct cancellation close any outstanding
// waits and discard early payloads. Only catalog runs have a published identity.
func recordEnd(ctx context.Context, tx *sql.Tx, id string, event engine.Event) error {
	status := "passed"
	if event.Kind == engine.Canceled {
		status = "canceled"
	} else if event.Failure != "" {
		status = "failed"
	}
	_, err := tx.ExecContext(ctx, `UPDATE signals SET closed=1,data=NULL WHERE run=?1 AND closed=0;
		INSERT INTO run_endings(run,status,ended)
		SELECT run,?2,?3 FROM pipeline_runs WHERE run=?1`, id, status, event.At)
	return err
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
