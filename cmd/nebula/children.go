package main

import (
	"encoding/json"
	"errors"
	"time"

	"nebula/internal/access"
	"nebula/internal/catalog"
	"nebula/internal/engine"
	"nebula/internal/orchestration"
)

func (c *coordinator) compile(s orchestration.Snapshot) (*orchestration.Program, error) {
	start := time.Now()
	p, err := s.Compile()
	if c.obs != nil {
		c.obs.CompileTime.Observe(time.Since(start))
	}
	return p, err
}

// Only the coordinator admits children. No waiting parent goroutine owns a
// permit, and restarting between request and admission needs no special repair:
// the undelivered request is still in the same queue.
func (c *coordinator) launchChildren(available int) (int, error) {
	batch, err := c.ledger.NextChildren(c.ctx, c.profile.ResumeKey, available)
	if err != nil || len(batch.Requests) == 0 {
		return 0, err
	}
	var parent orchestration.Snapshot
	if err := json.Unmarshal(batch.Program, &parent); err != nil {
		return 0, err
	}
	// All siblings use the same verified immutable program. Each gets a
	// fresh VM, its own policy, arguments, journal and scheduler session.
	program, initErr := c.compile(parent)
	if initErr == nil {
		initErr = parent.InspectChildren(c.ctx, program)
	}
	a := admission{fresh: true, parent: batch.Parent, program: program}
	for i, req := range batch.Requests {
		if c.ctx.Err() != nil {
			return i, c.ctx.Err()
		}
		var child orchestration.Snapshot
		err := initErr
		if err == nil {
			child, err = parent.Child(req.Input)
		}
		if err != nil {
			if err := c.store.FailChild(c.ctx, req.ID, err); err != nil {
				return i, err
			}
			continue
		}
		_, err = c.launch(req.ID, child, a)
		switch {
		case errors.Is(err, errCapacity), errors.Is(err, engine.ErrConflict):
			return i, nil
		case errors.Is(err, access.ErrDenied), errors.Is(err, catalog.ErrForbidden):
			if err := c.store.FailChild(c.ctx, req.ID, err); err != nil {
				return i, err
			}
		case err != nil:
			return i, err
		}
	}
	return len(batch.Requests), nil
}

func (c *coordinator) failLaunch(id string, cause error) error {
	if engine.IsChildID(id) {
		// Commit the result before forgetting the submission. A losing
		// cancellation or repeated cleanup cannot replace a terminal result.
		if err := c.store.FailChild(c.ctx, id, cause); err != nil {
			return errors.Join(cause, err)
		}
	}
	return errors.Join(cause, c.ledger.Fail(c.ctx, id, cause))
}

// Only an attached submitter waits across child dispatches. Timer and signal
// waits anywhere in the tree still return promptly, just like a root sleep.
func (c *coordinator) respondLocked(id string, result reply) {
	if len(c.attached) == 0 {
		return
	}
	var wait *engine.WaitingError
	waiting := errors.As(result.err, &wait)
	if waiting && wait.WakeAt == engine.ChildWake {
		return
	}
	child := engine.IsChildID(id)
	if child && !waiting && !errors.Is(result.err, engine.ErrIndeterminate) {
		return
	}
	if child {
		parents, err := c.store.Ancestors(c.ctx, id)
		if err != nil {
			return
		}
		id = parents[len(parents)-1]
	}
	if done := c.attached[id]; done != nil {
		delete(c.attached, id)
		done <- result
	}
}
