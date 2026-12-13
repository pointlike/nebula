package scheduler

import (
	"errors"
	"maps"

	"nebula/internal/binding"
)

// Scope lists eligible agent IDs and their coordinator-assigned pools,
// including agents that are offline. A nil *Scope is unrestricted; an
// empty Scope permits no execution.
type Scope struct {
	Agents map[string]string
	// BindingUses is a live access filter, independent of agent capabilities.
	// Nil is unrestricted. Do not copy a principal's grants into simulations.
	BindingUses map[string]bool `json:"-"`
}

// ErrAccess means no permitted agent can be used, even if all were online.
var ErrAccess = errors.New("agent access denied")

// An agentScope is an immutable snapshot shared by all tickets in a run.
// Index pools independently of the live fleet for constant-time admission.
type agentScope struct {
	agents map[string]string
	pools  map[string]bool
	uses   map[string]bool
}

func (s *Scope) snapshot() *agentScope {
	if s == nil {
		return nil
	}
	a := &agentScope{agents: maps.Clone(s.Agents), pools: make(map[string]bool), uses: maps.Clone(s.BindingUses)}
	for _, pool := range a.agents {
		a.pools[pool] = true
	}
	return a
}

func (a *agentScope) equal(b *agentScope) bool {
	return a == b || a != nil && b != nil && maps.Equal(a.agents, b.agents) &&
		(a.uses == nil) == (b.uses == nil) && maps.Equal(a.uses, b.uses)
}

// AllowsBindings lets the engine check the principal before reporting an
// undeclared dependency. Submit and the durable fence recheck live access.
func (s *Scheduler) AllowsBindings(id string, requests []binding.Request) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.runs[id]
	return r != nil && r.scope.allowsBindings(requests)
}

func (a *agentScope) allowsBindings(requests []binding.Request) bool {
	if a == nil {
		return true
	}
	if len(a.agents) == 0 {
		return false
	}
	if a.uses != nil {
		for _, req := range requests {
			if !a.uses[req.Scope()] {
				return false
			}
		}
	}
	return true
}

func (a *agentScope) allows(r *runner) bool {
	if a == nil {
		return true
	}
	pool, ok := a.agents[r.ID]
	return ok && pool == r.Pool
}

func (a *agentScope) admits(req *Request) bool {
	if len(req.Options.Bindings) != 0 && !a.allowsBindings(req.Options.Bindings) {
		return false
	}
	pool := req.Options.Requires.Pool
	if pin := req.Affinity.runner; pin != nil {
		return a.allows(pin) && (pool == "" || pool == pin.Pool)
	}
	return len(a.agents) != 0 && (pool == "" || a.pools[pool])
}

// SetScope replaces a run's eligibility, including for retries. If queued
// work can no longer be admitted, Take returns ErrAccess. Leases already
// taken remain the owner's responsibility until Release.
func (s *Scheduler) SetScope(id string, scope *Scope) {
	next := scope.snapshot()
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.runs[id]
	if r == nil || r.scope.equal(next) {
		return
	}
	r.scope = next
	c := r.session
	if c == nil {
		return
	}
	if next != nil && !next.admitsPending(c) {
		c.closeLocked(ErrAccess)
	} else if len(c.ready) != 0 {
		c.indexReady()
	} else {
		return
	}
	s.schedule()
}

func (a *agentScope) admitsPending(c *Session) bool {
	for i := 0; i < len(c.ready); i += c.ready[i].width {
		if !a.admits(&c.ready[i].Request) {
			return false
		}
	}
	// A stale offer that can run elsewhere is retried via Lease.Current.
	for _, l := range c.reserved {
		if !a.admits(&l.ticket.Request) {
			return false
		}
	}
	return true
}
