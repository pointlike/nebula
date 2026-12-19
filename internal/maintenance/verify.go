package maintenance

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"nebula/internal/artifact"
	"nebula/internal/catalog"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/postgres"
)

// Compact leaves every logical row in place. In WAL mode VACUUM itself
// writes to the WAL; don't report successful reclamation if readers pin it.
func Compact(ctx context.Context, path string) error {
	if postgres.IsPath(path) {
		return errors.New("use PostgreSQL autovacuum or VACUUM for database compaction")
	}
	l := locations{db: path}
	if err := l.existing(); err != nil {
		return err
	}
	db, err := Open(ctx, l.db)
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `VACUUM`); err != nil {
		return err
	}
	var busy, log, done int
	if err := db.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &log, &done); err != nil {
		return err
	}
	if busy != 0 {
		return errors.New("database busy: WAL checkpoint incomplete")
	}
	return nil
}

// Check runs a quick database check or, with deep, verifies recovery
// data and all objects in the supplied store. Don't hold a WAL snapshot
// during the potentially much longer content scan.
func Check(ctx context.Context, path, artifacts string, deep bool) error {
	if postgres.IsPath(path) {
		if deep && artifacts != "" {
			return errors.New("a local cache cannot verify shared objects; omit --artifacts to verify PostgreSQL history only")
		}
		return checkHistory(ctx, path, "", deep)
	}
	l := locations{db: path, store: artifacts}
	if err := l.existing(); err != nil {
		return err
	}
	return WithStoreLock(l.store, false, func() error {
		if err := checkHistory(ctx, l.db, l.store, deep); err != nil || !deep {
			return err
		}
		return scanObjects(ctx, l.store, nil)
	})
}

func checkHistory(ctx context.Context, path, store string, deep bool) error {
	db, err := open(ctx, path, true)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	pg := postgres.IsDB(db)
	if pg {
		var ok bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM storage_identity WHERE singleton=1)
			AND to_regclass('events') IS NOT NULL AND to_regclass('checkpoints') IS NOT NULL`).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return errors.New("incomplete PostgreSQL history schema")
		}
	} else {
		check := `PRAGMA quick_check(1)`
		if deep {
			check = `PRAGMA integrity_check(1)`
		}
		var result string
		if err := tx.QueryRowContext(ctx, check).Scan(&result); err != nil {
			return err
		}
		if result != "ok" {
			return errors.New("SQLite integrity check failed")
		}
	}
	if !deep {
		return nil
	}
	var orphan bool
	query := `SELECT EXISTS(
		SELECT 1 FROM checkpoints c WHERE NOT EXISTS (SELECT 1 FROM events e WHERE e.run=c.run AND e.seq=c.seq))
		OR EXISTS(SELECT 1 FROM step_inputs i WHERE NOT EXISTS (SELECT 1 FROM events e WHERE e.run=i.run AND e.seq=i.seq))
		OR EXISTS(SELECT 1 FROM wakeups w WHERE NOT EXISTS (SELECT 1 FROM events e WHERE e.run=w.run AND e.seq=w.seq))`
	if !pg {
		query += ` OR EXISTS(SELECT 1 FROM pragma_foreign_key_check)`
	}
	if err := tx.QueryRowContext(ctx, query).Scan(&orphan); err != nil {
		return err
	}
	if orphan {
		return errors.New("orphaned checkpoint, wakeup or foreign key")
	}
	if ok, err := tableExists(ctx, tx, pg, "pipeline_revisions"); err != nil {
		return err
	} else if ok {
		if err := catalog.VerifyRevisions(ctx, tx); err != nil {
			return err
		}
	}
	if err := checkInbox(ctx, tx); err != nil {
		return err
	}
	return checkJournal(ctx, tx, store, pg)
}

func checkInbox(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT run,name,key,id,data,bytes,digest FROM signals
		WHERE closed=0 AND (id IS NOT NULL OR data IS NOT NULL OR bytes<>0)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var m history.Signal
		var size int
		var hash string
		if rows.Scan(&m.Run, &m.Name, &m.Key, &m.ID, (*[]byte)(&m.Data), &size, &hash) != nil ||
			size != len(m.Data) || history.ValidateSignal(m) != nil || !matches(m.Data, hash) {
			return errors.New("invalid pending signal payload")
		}
	}
	return rows.Err()
}

// Keep only one run's public metadata for engine.Inspect and one delivery's
// private checkpoint. history.Open would install missing schema and Load
// would retain all private outputs on a separate connection/snapshot.
func checkJournal(ctx context.Context, tx *sql.Tx, store string, pg bool) error {
	children, err := childIndex(ctx, tx, pg)
	if err != nil {
		return err
	}
	if children.byParent != nil {
		defer children.byParent.Close()
	}
	// lib/pq cannot run a child lookup while another result is streaming
	// on the transaction. End each segment at the next parent, keeping all
	// runs without children in the same scan, in one repeatable snapshot.
	var after, end sql.NullString
	for {
		query := `SELECT e.run,e.seq,e.body,c.value,c.seq IS NOT NULL,w.seq,i.value FROM events e
			LEFT JOIN checkpoints c USING(run,seq) LEFT JOIN step_inputs i USING(run,seq)
			LEFT JOIN wakeups w ON w.run=e.run`
		var args []any
		if pg && children.byParent != nil {
			if err := tx.QueryRowContext(ctx, `SELECT min(parent) FROM child_runs WHERE parent>?1 OR ?1 IS NULL`, after).Scan(&end); err != nil {
				return err
			}
			query += ` WHERE (e.run>?1 OR ?1 IS NULL) AND (e.run<=?2 OR ?2 IS NULL)`
			args = []any{after, end}
		}
		rows, err := tx.QueryContext(ctx, query+` ORDER BY e.run,e.seq`, args...)
		if err != nil {
			return err
		}
		if err := checkJournalRows(ctx, rows, store, &children, pg); err != nil {
			return err
		}
		if !end.Valid {
			break
		}
		after = end
	}
	if children.links != 0 || children.journals != 0 {
		return errors.New("orphaned child run or request")
	}
	return nil
}

func checkJournalRows(ctx context.Context, rows *sql.Rows, store string, children *childVerifier, pg bool) error {
	defer rows.Close()
	var run string
	var events []engine.Event
	var handlers []string
	var wake sql.NullInt64
	finish := func() error {
		if len(events) == 0 {
			return nil
		}
		trace, err := engine.Inspect(events)
		if err != nil {
			// Inspection errors may contain private signal keys.
			return fmt.Errorf("run %q: invalid journal event sequence", run)
		}
		if (trace.Status == engine.Waiting) != wake.Valid || wake.Valid && wake.Int64 != int64(len(events)) {
			return fmt.Errorf("run %q: journal and wakeup index disagree", run)
		}
		return children.check(ctx, run, &trace)
	}
	for rows.Next() {
		var id string
		var seq int
		var body, value, inputs sql.RawBytes
		var hasCheckpoint bool
		var w sql.NullInt64
		if rows.Scan(&id, &seq, &body, &value, &hasCheckpoint, &w, &inputs) != nil || id == "" {
			return errors.New("invalid journal row")
		}
		if id != run {
			if pg && len(children.requests) != 0 {
				// A parent other than the segment's last run has no index.
				return fmt.Errorf("run %q: missing child request", run)
			}
			if err := finish(); err != nil {
				return err
			}
			run, wake, events, handlers = id, w, nil, nil
		}
		var e engine.Event
		if seq != len(events)+1 || json.Unmarshal(body, &e) != nil {
			return fmt.Errorf("run %q event %d: journal gap or invalid event", run, seq)
		}
		if inputs != nil || e.Kind != engine.Fired && len(e.Attempts)+len(e.Reused) != 0 {
			if !history.RestoreInputs(&e, inputs) {
				return fmt.Errorf("run %q event %d: missing or invalid command input checkpoint", run, seq)
			}
			// Don't retain private sql.RawBytes across rows.Next.
			for _, a := range e.StepCommands() {
				a.Input = nil
			}
		}
		for _, v := range e.Invocations {
			handlers = append(handlers, cmp.Or(v.Handler, v.Name))
		}
		if hasCheckpoint && len(value) == 0 {
			return fmt.Errorf("run %q event %d: %w", run, seq, errCheckpoint)
		}
		if err := checkCheckpoint(&e, value, handlers, store); err != nil {
			return fmt.Errorf("run %q event %d: %w", run, seq, err)
		}
		children.record(&e)
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return finish()
}

var errCheckpoint = errors.New("invalid or missing recovery checkpoint")

func matches(b []byte, digest string) bool {
	h := sha256.Sum256(b)
	return len(b) != 0 && hex.EncodeToString(h[:]) == digest
}

// Use the replay decoder on a scratch event. Keep private bytes out of the
// public trace and do not hold sql.RawBytes across rows.Next.
func checkCheckpoint(e *engine.Event, b []byte, handlers []string, store string) error {
	if (e.FailureHash != "") != (e.Kind == engine.Finished && e.Failure != "") {
		return errCheckpoint
	}
	if e.StartHash == "" && e.Signal == nil && len(e.Results) == 0 && e.FailureHash == "" && len(b) == 0 {
		return nil
	}
	scratch := *e
	if e.Signal != nil {
		if e.FailureHash != "" || e.Failure != "" || len(e.Results) != 0 {
			return errCheckpoint
		}
		if e.Signal.ReceivedAt == 0 && len(b) == 0 {
			return nil
		}
		if e.Signal.ReceivedAt == 0 || !utf8.Valid(b) || !json.Valid(b) {
			return errCheckpoint
		}
		signal := *e.Signal
		scratch.Signal = &signal
	}
	scratch.Results = slices.Clone(e.Results)
	if !history.RestoreCheckpoint(&scratch, b) {
		return errCheckpoint
	}
	for _, result := range scratch.Results {
		if result.Error != "" {
			continue
		}
		if !json.Valid(result.Output) || result.Invocation <= 0 || int(result.Invocation) > len(handlers) {
			return errCheckpoint
		}
		if store != "" && e.Kind != engine.ChildCompleted {
			if err := checkOutput(store, handlers[result.Invocation-1], result.Output); err != nil {
				return err
			}
		}
	}
	return nil
}

// Match the handlers checked by replay, not arbitrary digest-shaped user
// inputs. Check existence and size here; scanObjects hashes each object once.
func checkOutput(store, handler string, out []byte) error {
	if handler != "snapshot" && handler != "workspace.snapshot" && handler != "exec" {
		return nil
	}
	var ref *artifact.Ref
	if err := json.Unmarshal(out, &ref); err != nil || ref == nil && handler != "exec" {
		return errors.New("invalid artifact output")
	}
	if ref == nil {
		return nil
	}
	sum, ok := strings.CutPrefix(ref.Digest, "sha256:")
	if !ok || !lowerHex(sum, 64) || ref.Kind != "tree" {
		return errors.New("invalid tree artifact reference")
	}
	info, err := regular(filepath.Join(store, "sha256", sum+".tar"))
	if err != nil || info.Size() != ref.Size {
		return errors.New("missing or invalid referenced artifact")
	}
	return nil
}
