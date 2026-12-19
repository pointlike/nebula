package cluster

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"

	"nebula/internal/access"
	"nebula/internal/engine"
)

// The parent's committed requests are the admission queue. A submission owns
// a request from admission through suspension, recovery and terminal commit.
// Fetch the pinned parent bundle just once for a batch of siblings.
type ChildBatch struct {
	Parent   string
	Program  []byte
	Requests []engine.ChildRequest
}

func (l *Ledger) NextChildren(ctx context.Context, profile string, limit int) (ChildBatch, error) {
	var b ChildBatch
	err := l.readers.QueryRowContext(ctx, `SELECT c.parent,s.payload FROM child_runs c
		JOIN submissions s ON s.run=c.parent
		WHERE c.ended=0 AND c.delivered=0 AND s.profile=? AND NOT EXISTS (SELECT 1 FROM submissions WHERE run=c.child)
		AND NOT EXISTS (SELECT 1 FROM activity WHERE run=c.parent AND cancel=1)
		LIMIT 1`, profile).Scan(&b.Parent, &b.Program)
	if errors.Is(err, sql.ErrNoRows) {
		return b, nil
	}
	if err != nil {
		return b, err
	}
	rows, err := l.readers.QueryContext(ctx, `SELECT invocation,child,input,input_hash
		FROM child_runs c WHERE c.parent=? AND c.ended=0 AND c.delivered=0 AND NOT EXISTS
		(SELECT 1 FROM submissions WHERE run=c.child) ORDER BY invocation LIMIT ?`, b.Parent, limit)
	if err != nil {
		return b, err
	}
	defer rows.Close()
	for rows.Next() {
		var req engine.ChildRequest
		if err := rows.Scan(&req.Invocation, &req.ID, (*[]byte)(&req.Input), &req.InputHash); err != nil {
			return b, err
		}
		if req.Invocation < 1 || engine.ChildID(b.Parent, req.Invocation) != req.ID ||
			fmt.Sprintf("%x", sha256.Sum256(req.Input)) != req.InputHash {
			return b, fmt.Errorf("invalid child request for %q invocation %d", b.Parent, req.Invocation)
		}
		b.Requests = append(b.Requests, req)
	}
	return b, rows.Err()
}

func (l *Ledger) SubmitChild(ctx context.Context, parent, id, profile string, data []byte, who access.Run) error {
	return l.Admit(ctx, Admission{ID: id, Profile: profile, Parent: parent, Data: data, Who: who})
}

// Recheck ownership under the same writer lock as inbox insertion. An
// ancestor may have been canceled between selecting a request and admission.
func recordChild(ctx context.Context, tx *sql.Tx, parent, child, profile string, who access.Run) error {
	var open bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM child_runs c JOIN submissions s ON s.run=c.parent
		WHERE c.parent=?1 AND c.child=?2 AND c.ended=0 AND c.delivered=0 AND s.profile=?3
		AND NOT EXISTS (SELECT 1 FROM activity WHERE run=c.parent AND cancel=1))`,
		parent, child, profile).Scan(&open)
	if err != nil {
		return err
	}
	if !open {
		return engine.ErrConflict
	}
	if who.Scope == "" {
		return nil
	}
	// A child is an entry in the same pinned bundle, not a launch of some
	// similarly named catalog pipeline. Keep its exact authorization scope
	// for inspection, policy refresh and recovery. No reusable launch input.
	result, err := tx.ExecContext(ctx, `INSERT INTO pipeline_runs(run,project,pipeline,revision,parameters)
		SELECT ?,project,pipeline,revision,'{}' FROM pipeline_runs
		WHERE run=? AND project||'/'||pipeline=? AND revision=?`, child, parent, who.Scope, who.Revision)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return access.ErrDenied
	}
	return nil
}
