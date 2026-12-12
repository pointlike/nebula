package main

import (
	"encoding/json"
	"errors"
	"sync"
	"time"

	"nebula/internal/access"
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
	a := admission{fresh: true, parent: batch.Parent, compile: sync.OnceValues(func() (*orchestration.Program, error) {
		return c.compile(parent)
	})}
	for i, req := range batch.Requests {
		child := parent
		child.Input, child.Queue, child.Priority = string(req.Input), "", ""
		child.ChildDepth++
		_, err := c.launch(req.ID, child, a)
		switch {
		case errors.Is(err, errCapacity), errors.Is(err, engine.ErrConflict):
			return i, nil
		case errors.Is(err, access.ErrDenied):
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
func (c *coordinator) respond(id string, result reply) {
	var wait *engine.WaitingError
	waiting := errors.As(result.err, &wait)
	if waiting && wait.WakeAt == engine.ChildWake {
		return
	}
	child := engine.IsChildID(id)
	if child && !waiting && !errors.Is(result.err, engine.ErrIndeterminate) {
		return // Includes cancellation callbacks during a parent's terminal commit.
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.attached) == 0 {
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
