package maintenance

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"unicode/utf8"

	"nebula/internal/engine"
)

// Keep only the current parent's public requests and checkpoint descriptors.
// The unique child key and the two counts also catch links without a parent
// journal and child journals without a link, regardless of traversal order.
type childVerifier struct {
	byParent        *sql.Stmt
	links, journals int64
	requests        map[engine.ID]childRequest
}

type childRequest struct {
	request *engine.ChildRequest
	result  *engine.Result
}

func childIndex(ctx context.Context, tx *sql.Tx, pg bool) (childVerifier, error) {
	var v childVerifier
	var tables historyTables
	if err := tables.load(ctx, tx, pg); err != nil || !tables.children {
		return v, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM child_runs`).Scan(&v.links); err != nil {
		return v, err
	}
	// Catalog admission copies the parent's pin. A request may still be
	// awaiting admission, or may have been canceled before it ever started.
	unadmitted := `e.run IS NULL AND k.run IS NULL AND NOT EXISTS (SELECT 1 FROM launch_failures WHERE run=c.child)`
	if tables.inbox {
		unadmitted += ` AND NOT EXISTS (SELECT 1 FROM submissions WHERE run=c.child)`
	}
	stmt, err := tx.PrepareContext(ctx, `SELECT c.invocation,c.child,c.name,c.input_hash,c.input,
		c.ended,c.delivered,c.status,c.result_hash,c.output,c.failure,e.body,
		EXISTS (SELECT 1 FROM activity WHERE run=c.parent AND cancel=1),
		((k.project,k.pipeline,k.revision) IS NOT DISTINCT FROM (p.project,p.pipeline,p.revision) OR (`+unadmitted+`))
			AND NOT EXISTS (SELECT 1 FROM retired_runs WHERE run IN (c.child,c.parent))
			AND NOT EXISTS (SELECT 1 FROM run_endings WHERE run=c.child)
		FROM child_runs c
		LEFT JOIN pipeline_runs p ON p.run=c.parent
		LEFT JOIN pipeline_runs k ON k.run=c.child
		LEFT JOIN events e ON e.run=c.child AND e.seq=(SELECT max(seq) FROM events WHERE run=c.child)
		WHERE c.parent=?`)
	v.byParent = stmt
	return v, err
}

func (v *childVerifier) record(e *engine.Event) {
	for i := range e.Children {
		if v.requests == nil {
			v.requests = make(map[engine.ID]childRequest)
		}
		c := &e.Children[i]
		v.requests[c.Invocation] = childRequest{request: c}
	}
	if e.Kind == engine.ChildCompleted {
		for i := range e.Results {
			r := &e.Results[i]
			if c, ok := v.requests[r.Invocation]; ok {
				c.result = r
				v.requests[r.Invocation] = c
			}
		}
	}
}

func (v *childVerifier) check(ctx context.Context, parent string, trace *engine.Trace) error {
	if v.byParent != nil && engine.IsChildID(parent) {
		v.journals++
	}
	if len(v.requests) == 0 {
		return nil
	}
	if v.byParent == nil {
		return errors.New("missing child run index")
	}
	rows, err := v.byParent.QueryContext(ctx, parent)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id engine.ID
		var child, name, inputHash string
		var c childState
		var cancel, valid bool
		if rows.Scan(&id, &child, &name, &inputHash, &c.input, &c.ended, &c.delivered, &c.status, &c.hash,
			&c.output, &c.failure, &c.tail, &cancel, &valid) != nil {
			return errors.New("invalid child run record")
		}
		entry := v.requests[id]
		r := entry.request
		stopped := cancel || trace.Status == engine.Canceled || trace.Status == "failed"
		if !valid || r == nil || child != engine.ChildID(parent, id) || child != r.ID || name != r.Name ||
			inputHash != r.InputHash || entry.result != nil && trace.Nodes[id-1].Status != c.status ||
			!c.valid(inputHash, entry.result, stopped) {
			return fmt.Errorf("run %q: invalid child request or outcome for invocation %d", parent, id)
		}
		if c.tail != nil {
			v.journals--
		}
		v.links--
		delete(v.requests, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(v.requests) != 0 {
		return fmt.Errorf("run %q: missing child request", parent)
	}
	v.requests = nil
	return nil
}

type childState struct {
	ended                        int64
	delivered                    bool
	status                       string
	hash                         sql.NullString
	input, output, failure, tail sql.RawBytes
}

// A reservation holds input, then one outcome, then no private data. A
// stopped parent closes undelivered edges even while live children drain.
func (c childState) valid(inputHash string, result *engine.Result, stopped bool) bool {
	if c.delivered != (result != nil || stopped) || c.ended < 0 {
		return false
	}
	// Only decode the terminal fields; a child's tail may include a large
	// dispatch or delivery already inspected with its own journal.
	var end struct {
		Kind, Failure, FailureHash, OutputHash string
		At                                     int64
	}
	if c.tail != nil && json.Unmarshal(c.tail, &end) != nil {
		return false
	}
	if c.ended == 0 {
		if end.Kind == engine.Finished || end.Kind == engine.Canceled || c.hash.Valid ||
			c.output != nil || c.failure != nil || result != nil {
			return false
		}
		if c.delivered {
			return c.tail != nil && c.input == nil && c.status == engine.Canceled
		}
		return c.status == "" && utf8.Valid(c.input) && json.Valid(c.input) && matches(c.input, inputHash)
	}
	if c.input != nil || c.delivered && (c.output != nil || c.failure != nil) {
		return false
	}
	// Prestart cancellation can close a request without creating an outcome.
	if !c.hash.Valid {
		return c.tail == nil && stopped && result == nil && c.status == engine.Canceled
	}
	hash := c.hash.String
	if !lowerHex(hash, 64) || c.tail != nil && max(1, end.At) != c.ended {
		return false
	}
	if result != nil {
		if result.Checkpoint == nil || result.Checkpoint.Hash != hash {
			return false
		}
	} else if !c.delivered {
		if c.status == "passed" {
			if c.failure != nil || !utf8.Valid(c.output) || !json.Valid(c.output) || !matches(c.output, hash) {
				return false
			}
		} else if c.output != nil || !matches(c.failure, hash) {
			return false
		}
	}
	switch {
	case c.tail == nil: // rejected before the first event
		return c.status == "failed" || c.status == engine.Canceled
	case end.Kind == engine.Canceled:
		return c.status == engine.Canceled && matches([]byte(cmp.Or(end.Failure, context.Canceled.Error())), hash)
	case end.Kind == engine.Finished && end.Failure != "":
		return c.status == "failed" && end.FailureHash == hash
	default:
		return end.Kind == engine.Finished && c.status == "passed" && end.OutputHash == hash
	}
}
