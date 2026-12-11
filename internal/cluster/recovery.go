package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"nebula/internal/engine"
)

// During startup only, bind unfinished remote authorizations to the exact
// receipts we're willing to accept. This table is populated before listening;
// a new registration cannot extend the previous owner's deadline.
type missing struct {
	run     string
	agent   string
	expires time.Time
	result  chan outcome
	release func()
}

func (h *Hub) Expect(ctx context.Context, run string, trace engine.Trace) error {
	for _, n := range trace.Nodes {
		if n.Status != engine.Dispatched || n.Agent == "" || n.Agent == "local" {
			continue
		}
		id, expires, err := h.Ledger.lookup(ctx, run, n)
		if err != nil {
			return err
		}
		if id == "" || time.Now().After(expires) {
			continue
		}
		m := &missing{run: run, agent: n.Agent, expires: expires, result: make(chan outcome, 1)}
		if n.Options != nil && n.Options.Concurrency.Group != "" {
			m.release, err = h.Scheduler.RestorePermit(n.Options.Concurrency)
			if err != nil {
				return err
			}
		}
		h.mu.Lock()
		h.missing[id] = m
		h.mu.Unlock()
	}
	return nil
}

// A replay may fail before it reaches every outstanding authorization.
func (h *Hub) EndRecovery(run string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, m := range h.missing {
		if m.run == run {
			h.forgetMissing(id, m)
		}
	}
}

func (h *Hub) forgetMissing(id string, m *missing) {
	delete(h.missing, id)
	if m.release != nil {
		m.release()
	}
}

// Reconcile never sends a start or even an offer. The engine can resume only
// once every outstanding authorization has a verified result.
func (h *Hub) Reconcile(ctx context.Context, run string, n engine.Node) (engine.Receipt, error) {
	id, _, err := h.Ledger.lookup(ctx, run, n)
	if err != nil {
		return engine.Receipt{}, err
	}
	h.mu.Lock()
	m := h.missing[id]
	h.mu.Unlock()
	if m == nil {
		return engine.Receipt{}, engine.ErrIndeterminate
	}
	defer func() { h.mu.Lock(); h.forgetMissing(id, m); h.mu.Unlock() }()
	timer := time.NewTimer(time.Until(m.expires))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return engine.Receipt{}, engine.ErrIndeterminate
	case <-timer.C:
		return engine.Receipt{}, engine.ErrIndeterminate
	case o := <-m.result:
		handler := n.Handler
		if handler == "" {
			handler = n.Name
		}
		result, err := h.decode(ctx, handler, o)
		if errors.Is(err, engine.ErrIndeterminate) {
			return engine.Receipt{}, err
		}
		return engine.Receipt{Output: result.Output, Usage: result.Usage, Failure: err, Committed: func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			if p := h.peers[n.Agent]; p != nil && p.conn != nil {
				p.conn.send(frame{Type: "ack", Token: id})
			}
		}}, nil
	}
}

func (h *Hub) decode(ctx context.Context, handler string, result outcome) (engine.Result, error) {
	if result.Lost {
		return engine.Result{}, engine.ErrIndeterminate
	}
	var r engine.Result
	if result.Usage != nil && result.Usage.Valid() {
		r.Usage = result.Usage
	}
	if result.Error != "" {
		if result.Canceled {
			return r, context.Canceled
		}
		if result.Invalid {
			return r, engine.InvalidInput(errors.New(result.Error))
		}
		if result.Code != nil {
			return r, processError{result.Error, *result.Code}
		}
		return r, errors.New(result.Error)
	}
	if !json.Valid(result.Output) {
		return r, engine.ErrIndeterminate
	}
	if h.Verify != nil {
		if err := h.Verify(ctx, handler, result.Output); err != nil {
			return r, fmt.Errorf("%w: %v", engine.ErrIndeterminate, err)
		}
	}
	r.Output = result.Output
	return r, nil
}
