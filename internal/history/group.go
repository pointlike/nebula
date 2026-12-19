package history

import (
	"context"
	"errors"

	"nebula/internal/artifact"
	"nebula/internal/engine"
	"nebula/internal/groupcommit"
)

type appendRequest struct {
	ctx            context.Context
	id             string
	version        int
	event          engine.Event
	insert         string
	body           []byte
	refs           []string
	exports        []artifact.Ref
	values         payloads
	childStartHash string
	cancel         *cancellation
}

func (s *Store) write(r *appendRequest) error {
	if s.appends.TryLock() {
		defer s.appends.Unlock()
		return s.appendOne(r)
	}
	size := len(r.body) + len(r.values.checkpoint) + len(r.values.inputs) + len(r.values.preview) + len(r.event.ChildOutput)
	for _, c := range r.event.Children {
		size += len(c.Input)
	}
	if r.event.Kind == engine.Waiting {
		size += len(r.event.ResumeData)
	}
	if len(r.refs) > 0 {
		size += len(r.refs) * (len(r.id) + len(r.refs[0]))
	}
	return s.appends.Join(r.ctx, *r, size, s.commitGroup)
}

func (s *Store) commitGroup(group []*groupcommit.Request[appendRequest]) error {
	if len(group) == 1 {
		return s.appendOne(&group[0].Value)
	}
	// Interrupting a SQLite statement can abort the entire transaction.
	// Check cancellation per event under the write lock instead.
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, r := range group {
		if r.Err = r.Value.ctx.Err(); r.Err != nil {
			continue
		}
		if _, err := tx.Exec(`SAVEPOINT event`); err != nil {
			return err
		}
		r.Err = s.apply(ctx, tx, &r.Value)
		if r.Err == nil {
			r.Err = r.Value.ctx.Err()
		}
		if r.Err != nil {
			// A failed rollback may mean SQLite already aborted the whole
			// transaction. Never issue another write in that case.
			if _, err := tx.Exec(`ROLLBACK TO event`); err != nil {
				return errors.Join(r.Err, err)
			}
		}
		if _, err := tx.Exec(`RELEASE event`); err != nil {
			return err
		}
	}
	return tx.Commit()
}
