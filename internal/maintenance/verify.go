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
)

// Compact leaves every logical row in place. In WAL mode VACUUM itself
// writes to the WAL; don't report successful reclamation if readers pin it.
func Compact(ctx context.Context, path string) error {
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

// Check runs a quick SQLite doctor check or, with deep, verifies recovery
// data and all objects in the supplied store. Don't hold a WAL snapshot
// during the potentially much longer content scan.
func Check(ctx context.Context, path, artifacts string, deep bool) error {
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
	db, err := Open(ctx, path)
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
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
	if !deep {
		return nil
	}
	var orphan bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM checkpoints c WHERE NOT EXISTS (SELECT 1 FROM events e WHERE e.run=c.run AND e.seq=c.seq))
		OR EXISTS(SELECT 1 FROM wakeups w WHERE NOT EXISTS (SELECT 1 FROM events e WHERE e.run=w.run AND e.seq=w.seq))
		OR EXISTS(SELECT 1 FROM pragma_foreign_key_check)`).Scan(&orphan)
	if err != nil {
		return err
	}
	if orphan {
		return errors.New("orphaned checkpoint, wakeup or foreign key")
	}
	if ok, err := hasTable(ctx, tx, "pipeline_revisions"); err != nil {
		return err
	} else if ok {
		if err := catalog.VerifyRevisions(ctx, tx); err != nil {
			return err
		}
	}
	if err := checkInbox(ctx, tx); err != nil {
		return err
	}
	return checkJournal(ctx, tx, store)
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
func checkJournal(ctx context.Context, tx *sql.Tx, store string) error {
	children, err := childIndex(ctx, tx)
	if err != nil {
		return err
	}
	if children.byParent != nil {
		defer children.byParent.Close()
	}
	rows, err := tx.QueryContext(ctx, `SELECT e.run,e.seq,e.body,c.value,c.seq IS NOT NULL,w.seq FROM events e
		LEFT JOIN checkpoints c USING(run,seq) LEFT JOIN wakeups w ON w.run=e.run
		ORDER BY e.run,e.seq`)
	if err != nil {
		return err
	}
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
		var body, value sql.RawBytes
		var hasCheckpoint bool
		var w sql.NullInt64
		if rows.Scan(&id, &seq, &body, &value, &hasCheckpoint, &w) != nil || id == "" {
			return errors.New("invalid journal row")
		}
		if id != run {
			if err := finish(); err != nil {
				return err
			}
			run, wake, events, handlers = id, w, nil, nil
		}
		var e engine.Event
		if seq != len(events)+1 || json.Unmarshal(body, &e) != nil {
			return fmt.Errorf("run %q event %d: journal gap or invalid event", run, seq)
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
	if err := finish(); err != nil {
		return err
	}
	if children.links != 0 || children.journals != 0 {
		return errors.New("orphaned child run or request")
	}
	return nil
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
