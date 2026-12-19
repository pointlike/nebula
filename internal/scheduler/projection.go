package scheduler

import (
	"container/heap"
	"context"
	"time"
)

// ProjectionLimit bounds both the live snapshot and the number of future
// grants. Larger workloads are left to offline simulation.
const ProjectionLimit = 128

// Projection is a single-use, detached view for advancing the existing
// scheduler through estimated completions. No arrivals, interruptions, or
// locality updates. No live sessions, notifications or cancel functions.
type Projection struct {
	At     int64
	Active []ProjectedLease
	driver *Driver
	now    int64
}

// Assignment is the common timing key for active work and future grants.
// Pool and resources describe the request, just as in execution statistics.
type Assignment struct {
	Run, Step, Agent, Pool string
	Invocation, Attempt    int
	Resources              Resources
}

func (w *Work) Assignment() Assignment {
	return Assignment{w.Run, w.Step, w.Agent, w.Options.Requires.Pool, w.Invocation, w.Attempt, w.Options.Resources}
}

type ProjectedLease struct {
	Assignment
	Queue string
	Since int64 // zero unless already running
	lease *Lease
}

func projected(l *Lease) ProjectedLease {
	t := l.ticket
	r := t.owner.run
	return ProjectedLease{
		Assignment: Assignment{r.id, t.Step, l.Agent, t.Options.Requires.Pool, t.Invocation, t.Attempt, t.Options.Resources},
		Queue:      r.queue.name, lease: l,
	}
}

func (l ProjectedLease) Release() { l.lease.Release() }

// Advance returns new placements after all completions at this instant.
func (p *Projection) Advance(at int64) []ProjectedLease {
	p.now = at
	grants, _ := p.driver.Dispatch()
	out := make([]ProjectedLease, len(grants))
	for i, l := range grants {
		out[i] = projected(l)
	}
	return out
}

// ProjectRun avoids inventory, ready pages and blocker maps on a run poll.
// Don't wait behind placement. Offered work holds its resources until
// there is evidence of a running attempt.
func (s *Scheduler) ProjectRun(id string) *Projection {
	if !s.mu.TryLock() {
		return nil
	}
	r := s.runs[id]
	var p *Projection
	if r != nil && !r.queue.paused && r.session != nil && len(r.session.ready) > 0 {
		p = s.projection(s.now().UnixMicro())
	}
	s.mu.Unlock()
	// No profile reads for a run that cannot fit on any eligible agent.
	if p != nil {
		for ready := p.driver.runs[id].session.ready; len(ready) > 0; ready = ready[ready[0].width:] {
			for _, a := range p.driver.fleet {
				if a.static(ready[0]) == "" {
					return p
				}
			}
		}
	}
	return nil
}

// Check sizes before walking any collection. Never project a truncated
// backlog: even work in another queue may compete for the same resources.
func (s *Scheduler) projection(at int64) *Projection {
	const limit = ProjectionLimit
	if len(s.active) == 0 || len(s.active)+s.waiting > limit || len(s.runs) > limit ||
		len(s.queues) > limit || len(s.groups) > limit || len(s.fleet) > 64 || s.waiting*len(s.fleet) > 2048 {
		return nil
	}
	p := &Projection{At: at}
	d := NewDriver(Config{Now: func() time.Time { return time.UnixMicro(p.now) }})
	p.driver = d
	d.Scheduler.grants, d.virtual, d.waiting = s.grants, s.virtual, s.waiting
	// Advertisements, options and scopes are immutable. Rebuild all mutable
	// indexes and keep the original usage, permit counts and fair-share state.
	for _, a := range s.fleet {
		if len(a.Handlers) > 256 || len(a.Labels) > 128 {
			return nil
		}
		v := *a
		v.recent, v.order = nil, nil
		d.agents[v.ID] = &v
		d.fleet = append(d.fleet, &v)
	}
	for name, g := range s.groups {
		v := *g
		d.groups[name] = &v
	}
	for name, q := range s.queues {
		v := *q
		v.heads = nil
		d.queues[name] = &v
	}
	for id, r := range s.runs {
		if r.session == nil || r.active == 0 && len(r.session.ready) == 0 {
			continue
		}
		if r.session.ctx.Err() != nil || r.scope != nil && (len(r.scope.agents) > 256 || len(r.scope.uses) > 256) {
			return nil
		}
		v := *r
		v.queue = d.queues[r.queue.name]
		c := &Session{s: d.Scheduler, run: &v, ctx: context.Background(), limit: r.session.limit}
		v.session, d.runs[id] = c, &v
		for _, t := range r.session.ready {
			if len(t.Options.Requires.Labels) > 32 || len(t.Options.Bindings) > 32 {
				return nil
			}
			w := *t
			w.readyBatch = &readyBatch{owner: c, queuedAt: t.QueuedAt, after: t.after, remaining: 1}
			heap.Push(&d.batches, w.readyBatch)
			if a := t.Affinity.runner; a != nil {
				if s.agents[a.ID] != a {
					return nil // a workspace pin cannot follow a replacement worker
				}
				w.Affinity.runner = d.agents[a.ID]
				if h := t.Affinity.held; h != nil {
					w.Affinity.held = &diskHold{owner: c, bytes: h.bytes, released: h.released}
				}
			}
			if g := d.groups[t.Options.Concurrency.Group]; g != nil {
				if c.byPermit == nil {
					c.byPermit = make(map[*group]int)
				}
				c.byPermit[g]++
			}
			if t == s.protect {
				d.protect = &w
			}
			c.ready = append(c.ready, &w)
		}
		c.indexReady()
	}
	for l := range s.active {
		r := l.ticket.owner.run
		if s.runs[r.id] != r || r.session != l.ticket.owner || s.agents[l.Agent] != l.runner {
			return nil // stale registration or lease surviving its session
		}
		t := &ticket{Request: l.ticket.Request, readyBatch: &readyBatch{owner: d.runs[r.id].session}}
		t.Affinity = Affinity{}
		v := &Lease{Agent: l.Agent, runner: d.agents[l.Agent], resources: l.resources, ticket: t}
		d.active[v] = struct{}{}
		w := projected(v)
		if l.state == "running" {
			w.Since = l.since
		}
		p.Active = append(p.Active, w)
	}
	return p
}
