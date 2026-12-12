package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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
	claimed bool
	faulted bool
	release func()
}

func (h *Hub) Expect(ctx context.Context, run string, trace engine.Trace) error {
	for _, n := range trace.Nodes {
		if n.Status != engine.Dispatched || n.Agent == "" || n.Agent == "local" {
			continue
		}
		id, expires, err := h.Ledger.lookup(ctx, run, n)
		if errors.Is(err, engine.ErrIndeterminate) {
			continue // Reconcile refuses this run; keep recovering the rest.
		}
		if err != nil {
			return err
		}
		if id == "" {
			continue
		}
		// Even an already expired token is consumed only once. It needs
		// neither a permit nor a channel for late receipts.
		m := &missing{run: run, agent: n.Agent, expires: expires}
		if time.Now().Before(expires) {
			m.result = make(chan outcome, 1)
		}
		if m.result != nil && n.Options != nil && n.Options.Concurrency.Group != "" {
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

// PermitOwners identifies the runs which must be able to reconcile before
// ordinary placement can make progress under a smaller admission limit.
func (h *Hub) PermitOwners() map[string]bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	owners := make(map[string]bool)
	for _, m := range h.missing {
		if m.release != nil {
			owners[m.run] = true
		}
	}
	return owners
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

// Reconcile never sends a start or even an offer. Only an absent receipt
// without a remaining owner can be classified as transport loss.
func (h *Hub) Reconcile(ctx context.Context, run string, n engine.Node) (engine.Receipt, error) {
	if n.Status != engine.Dispatched || n.Agent == "" || n.Agent == "local" || n.ID <= 0 || n.Attempts <= 0 {
		return engine.Receipt{}, engine.ErrIndeterminate
	}
	id, expires, err := h.Ledger.lookup(ctx, run, n)
	if err != nil {
		return engine.Receipt{}, err
	}
	if id == "" {
		// A crash before the token insert cannot have sent a start.
		return engine.Receipt{}, lostOutcome(ctx)
	}
	h.mu.Lock()
	m := h.missing[id]
	if m == nil || m.claimed || m.agent != n.Agent || m.run != run {
		h.mu.Unlock()
		return engine.Receipt{}, engine.ErrIndeterminate
	}
	if m.result == nil {
		defer h.mu.Unlock()
		h.forgetMissing(id, m)
		return engine.Receipt{}, h.missingOutcome(ctx, n.Agent, id, expires)
	}
	m.claimed = true
	h.mu.Unlock()
	defer func() { h.mu.Lock(); h.forgetMissing(id, m); h.mu.Unlock() }()
	timer := time.NewTimer(time.Until(m.expires))
	defer timer.Stop()
	var o outcome
	select {
	case <-ctx.Done():
		return engine.Receipt{}, engine.ErrIndeterminate
	case o = <-m.result:
	case <-timer.C:
		// Arrival under the hub lock, not the order in which the engine
		// reconciles siblings, determines whether a receipt was on time.
		h.mu.Lock()
		select {
		case o = <-m.result:
		default:
			if !m.faulted {
				err = h.missingOutcome(ctx, n.Agent, id, expires)
			}
		}
		h.mu.Unlock()
		if err != nil {
			return engine.Receipt{}, err
		}
	}
	handler := n.Handler
	if handler == "" {
		handler = n.Name
	}
	result, err := h.decodeReceipt(ctx, id, handler, o)
	if errors.Is(err, engine.ErrIndeterminate) {
		return engine.Receipt{}, err
	}
	return engine.Receipt{Output: result.Output, Usage: result.Usage, Cache: result.Cache, Failure: err, Committed: func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if p := h.peers[n.Agent]; p != nil && p.conn != nil {
			p.conn.send(frame{Type: "ack", Token: id})
		}
	}}, nil
}

// Called with h.mu held. A reconnecting agent may still be draining tasks
// for a previous coordinator before it can advertise free capacity.
func (h *Hub) missingOutcome(ctx context.Context, agent, id string, expires time.Time) error {
	p := h.peers[agent]
	if time.Now().Before(expires) || p != nil && (p.pending[id] != nil || slices.Contains(p.draining, id)) {
		return engine.ErrIndeterminate
	}
	return lostOutcome(ctx)
}

func lostOutcome(ctx context.Context) error {
	if ctx.Err() != nil {
		return engine.ErrIndeterminate
	}
	return engine.ErrOutcomeLost
}

func (h *Hub) decodeReceipt(ctx context.Context, id, handler string, o outcome) (engine.Result, error) {
	r, err := h.decode(ctx, handler, o)
	if errors.Is(err, engine.ErrIndeterminate) {
		err = errors.Join(err, h.Ledger.invalidate(ctx, id))
	}
	return r, err
}

func (h *Hub) decode(ctx context.Context, handler string, result outcome) (engine.Result, error) {
	if result.Lost || result.Error != "" && len(result.Output) != 0 ||
		result.Error == "" && (result.Canceled || result.Invalid || result.Code != nil) {
		return engine.Result{}, engine.ErrIndeterminate
	}
	var r engine.Result
	if result.Usage != nil && result.Usage.Valid() {
		r.Usage = result.Usage
	}
	// Agents have no shared build cache. Accept only the bounded reasons
	// they can report, never a cache key or an asserted hit.
	if handler == "exec" && (result.CacheBypass == "container execution" || result.CacheBypass == "disabled") {
		r.Cache = &engine.CacheInfo{Status: "bypass", Reason: result.CacheBypass}
	}
	if result.Error != "" {
		if result.Invalid {
			return r, engine.InvalidInput(errors.New(result.Error))
		}
		if result.Canceled {
			return r, context.Canceled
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
