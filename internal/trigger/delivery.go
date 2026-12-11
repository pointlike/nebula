package trigger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"nebula/internal/schedule"
)

type Delivery struct {
	ID          string `json:"id"`
	TriggerID   string `json:"triggerId"`
	Version     int64  `json:"version"`
	ReceivedAt  int64  `json:"receivedAt"`
	ScheduledAt int64  `json:"scheduledAt,omitempty"`
	Status      string `json:"status"`
	Revision    string `json:"revision"`
	Run         string `json:"run,omitempty"`
	Error       string `json:"error,omitempty"`
	Key         string `json:"key,omitempty"`
	Duplicates  int    `json:"duplicates,omitempty"`
	Replayable  bool   `json:"replayable,omitempty"`
}

func (s *Store) History(ctx context.Context, id string) ([]Delivery, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,trigger_id,version,received,scheduled,status,revision,run,error,dedupe,duplicates,
		status<>'pending' AND (scheduled>0 OR payload IS NOT NULL)
		FROM trigger_deliveries WHERE trigger_id=? ORDER BY received DESC,rowid DESC LIMIT 100`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Delivery{}
	for rows.Next() {
		var d Delivery
		if err := rows.Scan(&d.ID, &d.TriggerID, &d.Version, &d.ReceivedAt, &d.ScheduledAt, &d.Status, &d.Revision, &d.Run, &d.Error, &d.Key, &d.Duplicates, &d.Replayable); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Pin the revision in the same statement that checks the authenticated
// configuration and deduplicates the delivery. A retry never changes the body.
const enqueue = `INSERT INTO trigger_deliveries(id,trigger_id,version,project,config,revision,received,scheduled,dedupe,payload)
	SELECT ?,t.id,t.version,t.project,t.config,coalesce(nullif(t.revision,''),p.current),?,?,?,?
	FROM triggers t JOIN pipelines p ON t.project=p.project AND t.pipeline=p.pipeline
	WHERE t.id=? AND t.version=? AND t.paused=0`

func (s *Store) Receive(ctx context.Context, t Trigger, key string, event json.RawMessage) (string, bool, error) {
	d := id("evt_")
	if key == "" {
		key = d
	}
	var saved string
	err := s.db.QueryRowContext(ctx, enqueue+`
		ON CONFLICT(trigger_id,dedupe) DO UPDATE SET duplicates=duplicates+1 RETURNING id`,
		d, time.Now().UnixMicro(), 0, "hook:"+key, []byte(event), t.ID, t.Version).Scan(&saved)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrConflict
	}
	if err == nil && saved == d {
		s.Wake()
	}
	return saved, saved != d, err
}

func (s *Store) Replay(ctx context.Context, trigger, original string) (string, error) {
	d := id("evt_")
	res, err := s.db.ExecContext(ctx, `INSERT INTO trigger_deliveries(id,trigger_id,version,project,config,revision,received,scheduled,dedupe,payload)
		SELECT ?,trigger_id,version,project,config,revision,?,scheduled,?,payload FROM trigger_deliveries
		WHERE trigger_id=? AND id=? AND status<>'pending' AND (scheduled>0 OR payload IS NOT NULL)
		AND EXISTS(SELECT 1 FROM triggers WHERE id=trigger_id AND paused=0)`,
		d, time.Now().UnixMicro(), "replay:"+d, trigger, original)
	if err != nil {
		return "", err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return "", errors.New("delivery unavailable for replay")
	}
	s.Wake()
	return d, nil
}

// Advance only a bounded batch. Calendar arithmetic runs outside the write
// lock. Compare both version and next_at to fence edits and competing ticks.
func (s *Store) Advance(ctx context.Context, now time.Time) (time.Time, error) {
	rows, err := s.db.QueryContext(ctx, selection+`WHERE t.next_at>0 ORDER BY t.next_at LIMIT 65`)
	if err != nil {
		return time.Time{}, err
	}
	defer rows.Close()
	type due struct {
		t     Trigger
		slots []time.Time
		next  time.Time
	}
	batch := make([]due, 0, 64)
	var next time.Time
	count := 0
	for rows.Next() {
		t, err := scan(rows)
		if err != nil {
			return time.Time{}, err
		}
		first := time.UnixMicro(t.NextAt)
		if first.After(now) || len(batch) >= 64 || count >= 256 {
			if next.IsZero() || first.Before(next) {
				next = first
			}
			break
		}
		timer, err := schedule.Parse(t.Cron, t.Every, t.Timezone)
		if err != nil {
			return time.Time{}, err
		}
		slots, following := timer.Due(first, now, t.Missed, t.Limit)
		if !following.After(now) {
			return time.Time{}, errors.New("schedule did not advance")
		}
		if next.IsZero() || following.Before(next) {
			next = following
		}
		batch = append(batch, due{t, slots, following})
		count += len(slots)
	}
	if err = rows.Err(); err != nil {
		return time.Time{}, err
	}
	rows.Close()
	if len(batch) == 0 {
		return next, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return time.Time{}, err
	}
	defer tx.Rollback()
	for _, b := range batch {
		t := b.t
		res, err := tx.ExecContext(ctx, `UPDATE triggers SET next_at=? WHERE id=? AND version=? AND next_at=?`,
			b.next.UnixMicro(), t.ID, t.Version, t.NextAt)
		if err != nil {
			return time.Time{}, err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			next = now
			continue
		}
		for _, slot := range b.slots {
			at := slot.UnixMicro()
			// A clock correction or re-anchoring a timer can revisit a slot.
			// Advance past it without emitting another copy or stalling the batch.
			_, err := tx.ExecContext(ctx, enqueue+` ON CONFLICT(trigger_id,dedupe) DO NOTHING`, id("evt_"), now.UnixMicro(), at, "time:"+strconv.FormatInt(at, 10), nil, t.ID, t.Version)
			if err != nil {
				return time.Time{}, err
			}
		}
	}
	if err = tx.Commit(); err == nil && count > 0 {
		s.Wake()
	}
	return next, err
}

type Work struct {
	Trigger      Trigger
	ID, Revision string
	Event        json.RawMessage
}

func (s *Store) Pending(ctx context.Context) (Work, error) {
	var w Work
	var spec []byte
	t := &w.Trigger
	err := s.db.QueryRowContext(ctx, `SELECT d.id,d.trigger_id,d.version,d.project,d.revision,d.payload,d.config,c.spec
		FROM trigger_deliveries d JOIN triggers t ON t.id=d.trigger_id JOIN trigger_configs c ON c.hash=d.config
		WHERE d.status='pending' AND t.paused=0 ORDER BY d.received,d.rowid LIMIT 1`).
		Scan(&w.ID, &t.ID, &t.Version, &t.Project, &w.Revision, (*[]byte)(&w.Event), &t.config, &spec)
	if err == nil {
		err = json.Unmarshal(spec, &t.TriggerSpec)
	}
	return w, err
}

type writer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// Finish is used for submissions inside the coordinator inbox transaction,
// never after it. Only one transaction can transition any pending delivery.
func (w Work) Finish(ctx context.Context, db writer, status, run, message string) error {
	if len(message) > 1024 {
		message = message[:1024]
	}
	res, err := db.ExecContext(ctx, `UPDATE trigger_deliveries SET status=?,run=?,error=?,payload=CASE WHEN ? THEN payload END
		WHERE id=? AND status='pending' AND EXISTS(SELECT 1 FROM triggers WHERE id=trigger_id AND paused=0)`,
		status, run, message, w.Trigger.KeepPayload, w.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrConflict
	}
	return nil
}

func (s *Store) Reject(ctx context.Context, w Work, status, reason string) error {
	return w.Finish(ctx, s.db, status, "", reason)
}

// Retention bounds the deduplication window. Never expire unsubmitted work.
func (s *Store) Expire(ctx context.Context, before time.Time) error {
	for {
		res, err := s.db.ExecContext(ctx, `DELETE FROM trigger_deliveries WHERE rowid IN
			(SELECT rowid FROM trigger_deliveries WHERE status<>'pending' AND received<? LIMIT 500)`, before.UnixMicro())
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n < 500 {
			break
		}
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM trigger_configs
		WHERE NOT EXISTS (SELECT 1 FROM triggers WHERE config=trigger_configs.hash)
		AND NOT EXISTS (SELECT 1 FROM trigger_deliveries WHERE config=trigger_configs.hash);
		DELETE FROM trigger_programs WHERE hash NOT IN (SELECT program FROM trigger_configs)`)
	return err
}
