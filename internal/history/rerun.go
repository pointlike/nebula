package history

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"fmt"

	"nebula/internal/engine"
	"nebula/internal/runs"
)

// A diagnostic must be able to repeat the actual request even when its
// producer is unavailable and previews are disabled, truncated or pruned.
// Keep one private blob per dispatch, never one database row per step.
// Retry requests have the same input and need no extra storage.
func commandInputs(e *engine.Event) []byte {
	count := len(e.Attempts) + len(e.Reused)
	if count == 0 {
		return nil
	}
	if count == 1 {
		if len(e.Attempts) == 1 {
			return e.Attempts[0].Input
		}
		return e.Reused[0].Input
	}
	size := 0
	for _, a := range e.StepCommands() {
		size += len(a.Input)
	}
	if size == 0 {
		return nil
	}
	data := make([]byte, 0, size+count*2)
	for _, a := range e.StepCommands() {
		data = binary.AppendUvarint(data, uint64(len(a.Input)))
		data = append(data, a.Input...)
	}
	return data
}

// RestoreInputs checks every boundary against the public command digest.
// Payloads borrow data, which must live as long as attempts.
func RestoreInputs(e *engine.Event, data []byte) bool {
	if len(data) == 0 {
		return false
	}
	for _, a := range e.StepCommands() {
		size := uint64(len(data))
		if len(e.Attempts)+len(e.Reused) > 1 {
			var n int
			size, n = binary.Uvarint(data)
			if n <= 0 {
				return false
			}
			data = data[n:]
		}
		if size == 0 || size > uint64(len(data)) || hash(data[:size]) != a.InputHash || !json.Valid(data[:size]) {
			return false
		}
		a.Input = data[:size:size]
		data = data[size:]
	}
	return len(data) == 0
}

// LoadRerun is reserved for isolated diagnostics. Normal replay, planning
// downstream invalidation and inspection don't need private command inputs.
func (s *Store) LoadRerun(ctx context.Context, id string) ([]engine.Event, error) {
	tx, err := s.readDB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	events, err := loadEvents(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT seq,value FROM step_inputs WHERE run=? ORDER BY seq`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var seq int
		var b []byte
		if err := rows.Scan(&seq, &b); err != nil {
			return nil, err
		}
		if seq <= 0 || seq > len(events) || !RestoreInputs(&events[seq-1], b) {
			return nil, fmt.Errorf("run %q event %d: invalid command input checkpoint", id, seq)
		}
	}
	return events, rows.Err()
}

type RunAttempt struct {
	ID        string        `json:"id"`
	Status    string        `json:"status"`
	StartedAt int64         `json:"startedAt"`
	EndedAt   int64         `json:"endedAt,omitempty"`
	Rerun     *engine.Rerun `json:"rerun,omitempty"`
}

// Attempts uses the flattened family key, so pruning an ancestor never
// breaks the remaining links. Only public headers are needed. Apply scope
// before reading them, including when a root has already been retired.
func (s *Store) Attempts(ctx context.Context, id string, scope *runs.Scope) ([]RunAttempt, error) {
	visible, args := s.lineageFilter(scope)
	args = append(args, sql.Named("id", id))
	rows, err := s.readers.QueryContext(ctx, `WITH family(root) AS (
		SELECT coalesce((SELECT root FROM run_attempts WHERE run=:id),:id)
		WHERE EXISTS(SELECT 1 FROM events WHERE run=:id AND seq=1)`+visible(":id")+`
	), members(id) AS (
		SELECT root FROM family UNION ALL SELECT a.run FROM family f JOIN run_attempts a ON a.root=f.root
	)
	SELECT m.id, first.body, last.kind, last.event_at, last.failed, coalesce(act.at,0)
	FROM members m JOIN events first ON first.run=m.id AND first.seq=1
	JOIN event_headers last ON last.run=m.id AND last.seq=(SELECT max(seq) FROM events WHERE run=m.id)
	LEFT JOIN activity act ON act.run=m.id
	WHERE TRUE`+visible("m.id")+`
	ORDER BY (SELECT event_at FROM event_headers WHERE run=m.id AND seq=1), m.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunAttempt
	cutoff := runs.InterruptionCutoff()
	for rows.Next() {
		var a RunAttempt
		var start engine.Event
		var body sql.RawBytes
		var kind string
		var at, beat int64
		var failed bool
		if err := rows.Scan(&a.ID, &body, &kind, &at, &failed, &beat); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(body, &start); err != nil {
			return nil, err
		}
		a.StartedAt, a.Rerun = start.At, start.Rerun
		switch kind {
		case engine.Finished, engine.Canceled:
			a.EndedAt = at
			a.Status = "passed"
			if kind == engine.Canceled {
				a.Status = engine.Canceled
			} else if failed {
				a.Status = "failed"
			}
		case engine.Waiting:
			a.Status = engine.Waiting
		default:
			a.Status = "running"
			if max(beat, start.At) < cutoff {
				a.Status = "interrupted"
			}
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, runs.ErrNotFound
	}
	return out, nil
}
