package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"nebula/internal/engine"
)

// One cancellation tree shares a timestamp and an encoded terminal event.
// Only ownerless waits need an observation outside the engine.
type cancellation struct {
	at    int64
	body  []byte
	waits []waitingCancellation
}

type waitingCancellation struct {
	id      string
	started int64
	seq     int
}

func (c *cancellation) notify(s *SQLite) {
	if s.OnWaitingCanceled != nil {
		for _, w := range c.waits {
			s.OnWaitingCanceled(w.id, w.started, c.at, w.seq)
		}
	}
}

func (c *cancellation) event() engine.Event {
	return engine.Event{Kind: engine.Canceled, At: c.at, Failure: context.Canceled.Error(), Issue: &engine.Failure{Kind: engine.Canceled}}
}

// A waiting run has no owner. Race its next wake with a terminal append,
// closing its signal inbox and reporting the outcome to its own parent.
func (c *cancellation) waiting(ctx context.Context, tx *sql.Tx, id string) (bool, error) {
	if c.body == nil {
		body, err := json.Marshal(c.event())
		if err != nil {
			return false, err
		}
		c.body = body
	}
	w := waitingCancellation{id: id}
	err := tx.QueryRowContext(ctx, `INSERT INTO events(run,seq,body)
		SELECT run,seq+1,?2 FROM events WHERE run=?1 AND seq=(SELECT max(seq) FROM events WHERE run=?1)
		AND json_extract(CAST(body AS TEXT),'$.kind')='waiting'
		RETURNING seq,(SELECT json_extract(CAST(body AS TEXT),'$.at')
			FROM events WHERE run=?1 AND seq=1)`, id, c.body).Scan(&w.seq, &w.started)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := recordEnd(ctx, tx, id, c.event()); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM wakeups WHERE run=?`, id); err != nil {
		return false, err
	}
	c.waits = append(c.waits, w)
	return true, nil
}

func (s *SQLite) RequestCancel(ctx context.Context, id string, cutoff int64) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	c := cancellation{at: time.Now().UnixMicro()}
	waiting, err := c.waiting(ctx, tx, id)
	if err != nil {
		return false, err
	}
	if !waiting {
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
		if n == 0 {
			if !engine.IsChildID(id) {
				return false, nil
			}
			// A registered child may not yet have a journal or live owner.
			ok, err := finishChild(ctx, tx, id, c.event(), true)
			if err != nil || !ok {
				return false, err
			}
			return true, tx.Commit()
		}
	}
	if err := c.descendants(ctx, tx, id); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	c.notify(s)
	return true, nil
}

// Close each parent edge once, before visiting its children. Later terminal
// commits from live owners cannot wake a stopped parent or re-walk the tree.
func (c *cancellation) descendants(ctx context.Context, tx *sql.Tx, parent string) error {
	queue := []string{parent}
	for i := 0; i < len(queue); i++ {
		// Prestart children have no journal to terminate. The nonzero end
		// time fences any launcher that read the request before cancellation.
		rows, err := tx.QueryContext(ctx, `UPDATE child_runs SET delivered=1,input=NULL,output=NULL,failure=NULL,
			status=CASE WHEN ended=0 THEN 'canceled' ELSE status END,
			ended=CASE WHEN ended=0 AND NOT EXISTS(SELECT 1 FROM events WHERE run=child) THEN ?2 ELSE ended END
			WHERE parent=?1 AND delivered=0 RETURNING child,ended`, queue[i], c.at)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			var ended int64
			if err := rows.Scan(&id, &ended); err != nil {
				rows.Close()
				return err
			}
			if ended == 0 {
				queue = append(queue, id)
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if i == 0 {
			continue
		}
		waiting, err := c.waiting(ctx, tx, queue[i])
		if err != nil {
			return err
		}
		if waiting {
			continue
		}
		// Even a child between Started and its first heartbeat must see
		// the request. Don't refresh an interrupted owner's heartbeat.
		if _, err := tx.ExecContext(ctx, `INSERT INTO activity(run,at,progress,cancel) VALUES(?,0,'[]',1)
			ON CONFLICT(run) DO UPDATE SET cancel=1`, queue[i]); err != nil {
			return err
		}
	}
	return nil
}
