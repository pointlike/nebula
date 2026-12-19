package main

import (
	"context"
	"slices"
	"strings"

	"nebula/internal/access"
	"nebula/internal/engine"
	"nebula/internal/scheduler"
)

// Called with the access read fence held through the inbox transaction.
// A retry, wake-up or receipt reconciliation uses the original principals.
func (c *coordinator) executionIdentity(id string, p *access.Policy, a admission) (access.Run, error) {
	if !a.fresh {
		return c.ledger.Access.Run(c.ctx, id)
	}
	if a.parent != "" {
		// Inherit the exact revision and principals. Never resolve a new
		// service-account binding based on a user-supplied pipeline name.
		who, err := c.ledger.Access.Run(c.ctx, a.parent)
		if err != nil {
			return access.Run{}, err
		}
		if !p.Executable(who) {
			return access.Run{}, access.ErrDenied
		}
		who.Origin = "child:" + a.parent
		return who, nil
	}
	actor := a.caller.Name
	origin := "submission"
	if a.launch != nil && a.launch.Delivery != nil {
		actor = access.Automation
		origin = "trigger:" + a.launch.Delivery.ID
	} else if actor == "" || !a.caller.Valid() {
		return access.Run{}, access.ErrDenied
	}
	var scope, revision string
	if a.launch != nil {
		if a.launch.Delivery == nil {
			origin = "catalog"
		}
		scope, revision = a.launch.Scope(), a.launch.Revision()
	}
	r := p.ForLaunch(actor, scope, revision)
	r.Origin = origin
	if !p.Executable(r) {
		return access.Run{}, access.ErrDenied
	}
	return r, nil
}

func (c *coordinator) agentPool(id string) string {
	return c.registry().lookup(id).Pool
}

func (c *coordinator) allowed(p *access.Policy, r access.Run, id string) bool {
	a := c.registry().lookup(id)
	if a.Disabled || a.Pool == "" {
		return false
	}
	cfg := c.management().Config
	pool, exists := cfg.Pools[a.Pool]
	if !exists || pool.Archived {
		return false
	}
	if r.Scope == "" {
		return p.Admin(r.RunAs)
	}
	project, _, _ := strings.Cut(r.Scope, "/")
	if pools := cfg.Projects[project].AllowedPools; len(pools) > 0 && !slices.Contains(pools, a.Pool) {
		return false
	}
	if !c.requiresLogin(p) && r.RunAs == access.Automation {
		return p.Allowed(access.Admin, r.Scope, id, a.Pool)
	}
	// Shared enrollment authenticates a pool, never an individual machine.
	if a.Source == "shared" && !p.Admin(r.RunAs) {
		return false
	}
	return p.Allowed(r.RunAs, r.Scope, id, a.Pool)
}

func (c *coordinator) agentScope(p *access.Policy, r access.Run) *scheduler.Scope {
	if !p.Executable(r) {
		return &scheduler.Scope{}
	}
	project, _, _ := strings.Cut(r.Scope, "/")
	if (p.Admin(r.RunAs) || !c.requiresLogin(p) && r.RunAs == access.Automation) &&
		p.Binding(project).Scope == "" && p.Binding(r.Scope).Scope == "" &&
		len(c.management().Config.Projects[project].AllowedPools) == 0 {
		return nil
	}
	scope := &scheduler.Scope{Agents: make(map[string]string), BindingUses: p.BindingUses(r.RunAs)}
	for id, g := range c.registry().byID {
		if c.allowed(p, r, id) {
			scope.Agents[id] = g.Pool
		}
	}
	return scope
}

// Access changes are rare. Rebuild live scopes outside the policy write
// fence so admission (coordinator -> policy) has a single lock order.
func (c *coordinator) refreshAccess() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refreshAccessLocked()
}

func (c *coordinator) refreshAccessLocked() {
	p := c.ledger.Access.Policy()
	for id, r := range c.live {
		c.scheduler.SetScope(id, c.agentScope(p, r.who))
	}
}

// A user-controlled group name is not permission to cancel another
// pipeline's runs. Check all affected runs before changing the queue.
// The caller holds c.mu; release the policy fence before waiting for a slot.
func (c *coordinator) supersede(who access.Run, queue []*running, active bool) error {
	p, release := c.ledger.Access.Fence()
	defer release()
	if c.requiresLogin(p) {
		if !p.Executable(who) {
			return access.ErrDenied
		}
		for i, prev := range queue {
			if i == 0 && !active || prev.who.Scope == who.Scope || p.Admin(who.Actor) {
				continue
			}
			if !p.Can(who.Actor, "operate", prev.who.Scope) {
				return access.ErrDenied
			}
		}
	}
	for _, prev := range queue[1:] {
		prev.Status = "superseded"
		prev.cancel()
	}
	if active {
		queue[0].cancel()
	}
	return nil
}

type authorizedHistory struct {
	engine.History
	c   *coordinator
	who access.Run
}

func (h *authorizedHistory) Append(ctx context.Context, id string, version int, e engine.Event) error {
	if len(e.Authorizations) > 0 {
		p, release := h.c.ledger.Access.Fence()
		defer release()
		if !p.Executable(h.who) {
			return scheduler.ErrAccess
		}
		for _, scope := range e.BindingUses {
			if !p.Can(h.who.RunAs, "use", scope) {
				return scheduler.ErrAccess
			}
		}
		for _, a := range e.Authorizations {
			if !h.c.allowed(p, h.who, a.Agent) {
				return scheduler.ErrAccess
			}
		}
	}
	err := h.History.Append(ctx, id, version, e)
	if err == nil && len(e.Children) != 0 {
		h.c.notifyWake()
	}
	return err
}
