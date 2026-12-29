package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"nebula/internal/artifact"
	"nebula/internal/engine"
	"nebula/internal/runs"
)

// Either half of a slot can arrive first. An early receipt has no deadline
// (hence no ready time); a closed slot retains only metadata for retries.
const signalColumns = `
CREATE TABLE IF NOT EXISTS signals (
	run TEXT NOT NULL, name TEXT NOT NULL, key TEXT NOT NULL,
	invocation INTEGER, registered INTEGER, deadline INTEGER,
	id TEXT, received INTEGER, digest TEXT, bytes INTEGER NOT NULL DEFAULT 0, data BLOB,
	closed INTEGER NOT NULL DEFAULT 0,`

const signalSchema = signalColumns + `
	ready INTEGER AS (CASE WHEN received<deadline THEN max(registered,received) ELSE deadline END)` + signalIndexes

const signalIndexes = `,
	PRIMARY KEY(run,name,key)
);
CREATE UNIQUE INDEX IF NOT EXISTS signal_ids ON signals(run,id) WHERE id IS NOT NULL;
CREATE INDEX IF NOT EXISTS signal_receipt ON signals(id,received,run) WHERE id IS NOT NULL;
CREATE UNIQUE INDEX IF NOT EXISTS signal_waits ON signals(run,invocation) WHERE invocation IS NOT NULL;
CREATE INDEX IF NOT EXISTS signal_active ON signals(run,ready,invocation,bytes) WHERE closed=0;
CREATE INDEX IF NOT EXISTS signal_sizes ON signals(run,bytes) WHERE bytes>0;`

var (
	ErrSignalInvalid  = errors.New("invalid signal")
	ErrSignalLimit    = errors.New("signal size or run inbox limit exceeded")
	ErrSignalClosed   = errors.New("signal key or run closed")
	ErrSignalConflict = errors.New("signal ID already used for different content")
)

const MaxSignalBytes = 64 << 10

type Signal struct {
	Run  string          `json:"run"`
	Name string          `json:"name"`
	Key  string          `json:"key"`
	ID   string          `json:"id"`
	Data json.RawMessage `json:"data"`
}

func ValidateSignal(m Signal) error {
	if len(m.Data) > MaxSignalBytes {
		return ErrSignalLimit
	}
	if !engine.ValidSignalName(m.Name) || !engine.ValidSignalText(m.Run) || !engine.ValidSignalText(m.Key) ||
		!engine.ValidSignalText(m.ID) || !utf8.Valid(m.Data) || !json.Valid(m.Data) {
		return ErrSignalInvalid
	}
	return nil
}

func (s *Store) SendSignal(ctx context.Context, m Signal) (bool, error) {
	if err := ValidateSignal(m); err != nil {
		return false, err
	}
	digest := hash(m.Data)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	duplicate, err := enqueueSignal(ctx, tx, m, digest, time.Now().UnixMicro())
	if err != nil {
		return false, err
	}
	return duplicate, tx.Commit()
}

// EnqueueSignal joins the source receipt's transaction. The caller must take
// the writer before sampling now (Unix microseconds).
func EnqueueSignal(ctx context.Context, tx *sql.Tx, m Signal, now int64) (bool, error) {
	if err := ValidateSignal(m); err != nil {
		return false, err
	}
	return enqueueSignal(ctx, tx, m, hash(m.Data), now)
}

func enqueueSignal(ctx context.Context, tx *sql.Tx, m Signal, digest string, now int64) (bool, error) {
	if now <= 0 {
		return false, ErrSignalInvalid
	}
	// A retry must give the same answer after consumption, timeout, or
	// termination, even when the lifetime quota has since been exhausted.
	var same bool
	err := tx.QueryRowContext(ctx, `SELECT name=? AND key=? AND digest=? FROM signals WHERE run=? AND id=?`,
		m.Name, m.Key, digest, m.Run, m.ID).Scan(&same)
	if err == nil {
		if !same {
			return false, ErrSignalConflict
		}
		return true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}

	var closed bool
	err = tx.QueryRowContext(ctx, `SELECT
		(SELECT kind IN ('finished','canceled')
		 FROM event_headers WHERE run=?1 ORDER BY seq DESC LIMIT 1)
		OR EXISTS(SELECT 1 FROM signals WHERE run=?1 AND name=?2 AND key=?3
		 AND (closed=1 OR id IS NOT NULL OR deadline<=?4))
		FROM event_headers WHERE run=?1 AND seq=1 AND kind='started'`,
		m.Run, m.Name, m.Key, now).Scan(&closed)
	if errors.Is(err, sql.ErrNoRows) {
		return false, runs.ErrNotFound
	}
	if err != nil {
		return false, err
	}
	if closed {
		return false, ErrSignalClosed
	}

	// The covering size index visits at most 256 entries, including
	// consumed messages, regardless of the number of waits or payload sizes.
	var count, size int
	if err := tx.QueryRowContext(ctx, `SELECT count(*),coalesce(sum(bytes),0)
		FROM signals WHERE run=? AND bytes>0`, m.Run).Scan(&count, &size); err != nil {
		return false, err
	}
	if count >= 256 || size+len(m.Data) > 1<<20 {
		return false, ErrSignalLimit
	}
	var ready sql.NullInt64
	err = tx.QueryRowContext(ctx, `INSERT INTO signals(run,name,key,id,received,digest,bytes,data)
		VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(run,name,key) DO UPDATE SET
		id=excluded.id,received=excluded.received,digest=excluded.digest,bytes=excluded.bytes,data=excluded.data
		RETURNING ready`, m.Run, m.Name, m.Key, m.ID, now, digest, len(m.Data), []byte(m.Data)).Scan(&ready)
	if err == nil && ready.Valid {
		_, err = tx.ExecContext(ctx, `UPDATE wakeups SET ready=?1 WHERE run=?2 AND ready>?1`, ready.Int64, m.Run)
	}
	if err == nil {
		var refs []string
		artifact.Digests(m.Data, func(d string) { refs = append(refs, d) })
		err = recordObjects(ctx, tx, m.Run, refs)
	}
	return false, err
}

func registerSignals(ctx context.Context, tx *sql.Tx, run string, e engine.Event) error {
	if !engine.ValidSignalText(run) || (e.Kind != engine.Ready && e.Kind != engine.Dispatched) {
		return ErrSignalInvalid
	}
	for _, w := range e.Signals {
		if w.Invocation <= 0 || !engine.ValidSignalName(w.Name) || !engine.ValidSignalText(w.Key) || w.Deadline < e.At {
			return ErrSignalInvalid
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO signals(run,name,key,invocation,registered,deadline)
			VALUES(?,?,?,?,?,?) ON CONFLICT(run,name,key) DO UPDATE SET
			invocation=excluded.invocation,registered=excluded.registered,deadline=excluded.deadline
			WHERE signals.invocation IS NULL AND signals.closed=0`, run, w.Name, w.Key, w.Invocation, e.At, w.Deadline)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrSignalClosed
		}
	}
	return nil
}

const firstSignal = ` FROM signals WHERE run=?1 AND closed=0 AND ready<=?2 ORDER BY ready,invocation LIMIT 1`

// NextSignal only nominates a candidate. Receipt time, not the current
// owner's clock, decides whether the message made the deadline.
func (s *Store) NextSignal(ctx context.Context, run string, through int64) (engine.SignalResolution, error) {
	var r engine.SignalResolution
	var deadline int64
	err := s.readDB().QueryRowContext(ctx, `SELECT invocation,deadline,coalesce(received,0),coalesce(digest,''),data`+firstSignal,
		run, through).Scan(&r.Invocation, &deadline, &r.ReceivedAt, &r.Digest, (*[]byte)(&r.Data))
	if errors.Is(err, sql.ErrNoRows) {
		return engine.SignalResolution{}, nil
	}
	if err != nil {
		return engine.SignalResolution{}, err
	}
	if r.ReceivedAt == 0 || r.ReceivedAt >= deadline {
		return engine.SignalResolution{Invocation: r.Invocation}, nil
	}
	if len(r.Data) == 0 || hash(r.Data) != r.Digest {
		return engine.SignalResolution{}, fmt.Errorf("run %q: invalid signal payload for invocation %d", run, r.Invocation)
	}
	return r, nil
}

// Receipts do not change the journal version. Recheck both the winner and
// its contents under the event's write lock before moving it to a checkpoint.
func consumeSignal(ctx context.Context, tx *sql.Tx, run string, e engine.Event) error {
	r := e.Signal
	err := appended(tx.ExecContext(ctx, `UPDATE signals SET closed=1,data=NULL
		WHERE run=?1 AND invocation=?3 AND invocation=(SELECT invocation`+firstSignal+`)
		AND CASE WHEN received<deadline THEN received=?4 AND digest=?5 ELSE ?4=0 END`,
		run, e.At, r.Invocation, r.ReceivedAt, r.Digest))
	if err == engine.ErrConflict {
		// The guarded event insert already established ownership.
		return engine.ErrSignalChanged
	}
	return err
}
