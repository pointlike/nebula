package cluster

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"nebula/internal/binding"
	"nebula/internal/engine"
)

// During startup only, bind unfinished remote authorizations to the exact
// receipts we're willing to accept. Only a fenced adoption can extend that
// deadline. Arrival, expiry and renewal are serialized under the hub lock.
type missing struct {
	run        string
	agent      string
	handler    string
	bindings   []binding.Request
	invocation engine.ID
	attempt    int
	deadline   int64 // fixed attempt deadline; lease renewal cannot extend it
	expires    time.Time
	expiry     *time.Timer
	result     chan outcome
	claimed    bool
	received   bool
	timedOut   bool
	faulted    bool
	release    func()
}

func nodeBindings(n engine.Node) []binding.Request {
	if n.Options == nil {
		return nil
	}
	return n.Options.Bindings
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
		m := &missing{
			run: run, agent: n.Agent, expires: expires, deadline: n.AttemptDeadline(),
			handler: cmp.Or(n.Handler, n.Name), invocation: n.ID, attempt: n.Attempts,
			bindings: slices.Clone(nodeBindings(n)),
		}
		if len(m.bindings) != 0 && n.Options.ValidateFor(m.handler) != nil {
			m.faulted = true
		}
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
	if h.missing[id] != m {
		return
	}
	h.stopAdoption(id, m)
	delete(h.missing, id)
	// An unconfirmed cancellation retains its permit until termination
	// or lease expiry, whichever arrives first.
	if m.release != nil && m.expiry == nil {
		m.release()
	}
}

// Reconcile never sends a start or even an offer. Only an absent receipt
// without a remaining owner can be classified as transport loss.
func (h *Hub) Reconcile(ctx context.Context, run string, n engine.Node) (engine.Receipt, error) {
	if n.Status != engine.Dispatched || n.Agent == "" || n.Agent == "local" || n.ID <= 0 || n.Attempts <= 0 || !h.current() {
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
	if m == nil || m.claimed || m.agent != n.Agent || m.run != run || m.invocation != n.ID ||
		m.attempt != n.Attempts || m.handler != cmp.Or(n.Handler, n.Name) || !slices.Equal(m.bindings, nodeBindings(n)) {
		h.mu.Unlock()
		return engine.Receipt{}, engine.ErrIndeterminate
	}
	if m.result == nil {
		defer h.mu.Unlock()
		h.forgetMissing(id, m)
		if m.faulted {
			return engine.Receipt{}, engine.ErrIndeterminate
		}
		return engine.Receipt{}, h.missingOutcome(ctx, n.Agent, id, expires)
	}
	m.claimed = true
	expires = m.expires
	h.mu.Unlock()
	defer func() { h.mu.Lock(); h.forgetMissing(id, m); h.mu.Unlock() }()
	o, err := h.waitReceipt(ctx, id, m, expires)
	if err != nil {
		return engine.Receipt{}, err
	}
	result, err := h.decodeReceipt(ctx, id, m.handler, o, m.bindings)
	if errors.Is(err, engine.ErrIndeterminate) {
		return engine.Receipt{}, err
	}
	if m.timedOut {
		// As in live execution, only a verified receipt can be converted
		// into a timeout, including a late success from an older agent.
		result.Output, err = nil, engine.ErrAttemptTimeout
	}
	return engine.Receipt{Output: result.Output, Usage: result.Usage, Cache: result.Cache, Failure: err, Committed: func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if p := h.peers[n.Agent]; p != nil && p.conn != nil {
			p.conn.send(frame{Type: "ack", Token: id})
		}
	}}, nil
}

func (h *Hub) waitReceipt(ctx context.Context, id string, m *missing, expires time.Time) (outcome, error) {
	timer := time.NewTimer(time.Until(expires))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			h.mu.Lock()
			stopping := h.stopAdoption(id, m)
			h.mu.Unlock()
			if stopping {
				select {
				case o := <-m.result:
					return o, nil
				case <-time.After(heartbeat):
				}
			}
			return outcome{}, engine.ErrIndeterminate
		case o := <-m.result:
			return o, nil
		case <-timer.C:
		}
		h.mu.Lock()
		// An adopted lease can outlive any number of previous deadlines.
		// No timer resets, channel sends or goroutines on the heartbeat path.
		if time.Now().Before(m.expires) {
			timer.Reset(time.Until(m.expires))
			h.mu.Unlock()
			continue
		}
		// A receipt delivered before expiry wins, even when the owner
		// was reconciling a different sibling at the time.
		select {
		case o := <-m.result:
			h.mu.Unlock()
			return o, nil
		default:
		}
		err := engine.ErrIndeterminate
		if p := h.peers[m.agent]; p != nil && p.conn == nil {
			if o := p.pending[id]; o != nil && o.recovery == m {
				h.releaseAdoption(p, id)
			}
		}
		if !m.faulted && h.missing[id] == m {
			err = h.missingOutcome(ctx, m.agent, id, m.expires)
		}
		h.mu.Unlock()
		return outcome{}, err
	}
}

// Called with h.mu held. A reconnecting agent may still be draining tasks
// for a previous coordinator before it can advertise free capacity.
func (h *Hub) missingOutcome(ctx context.Context, agent, id string, expires time.Time) error {
	p := h.peers[agent]
	if !h.current() || time.Now().Before(expires) || p != nil && (p.pending[id] != nil || slices.Contains(p.draining, id)) {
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

func (h *Hub) decodeReceipt(ctx context.Context, id, handler string, o outcome, bindings []binding.Request) (engine.Result, error) {
	r, err := h.decode(ctx, handler, o, bindings...)
	if errors.Is(err, engine.ErrIndeterminate) {
		err = errors.Join(err, h.Ledger.invalidate(ctx, id))
	}
	return r, err
}

func (h *Hub) decode(ctx context.Context, handler string, result outcome, bindings ...binding.Request) (engine.Result, error) {
	if result.Lost || result.TimedOut && (!result.Canceled || result.Invalid || result.Code != nil) ||
		result.Error != "" && len(result.Output) != 0 ||
		result.Error == "" && (result.Canceled || result.Invalid || result.InvalidResult || result.Code != nil) {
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
	if result.InvalidResult {
		pinned := handler == "exec" && len(bindings) != 0 || extensionHandler(handler) && descriptorFor(h.Extensions, handler) != nil
		if !pinned || result.Canceled || result.Invalid || result.Code != nil || result.CacheBypass != "" && r.Cache == nil {
			return engine.Result{}, engine.ErrIndeterminate
		}
		return r, engine.InvalidResult(errors.New(result.Error))
	}
	if result.Error != "" {
		if result.Invalid {
			return r, engine.InvalidInput(errors.New(result.Error))
		}
		if result.TimedOut {
			return r, engine.ErrAttemptTimeout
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
