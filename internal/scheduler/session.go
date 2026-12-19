package scheduler

import (
	"cmp"
	"container/heap"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
)

// A Session is one owner's stream of ready commands. A single buffered
// notification coalesces arbitrarily wide fan-outs without one goroutine
// or channel per pending command.
type Session struct {
	s         *Scheduler
	run       *run
	ctx       context.Context
	stop      func() bool
	limit     int
	ready     []*ticket
	backdated bool // recovery or a lost offer may have appended older work
	list      *heads
	index     int
	byPermit  map[*group]int // waiting tickets only, across all submitted turns
	reserved  []*Lease
	wake      chan struct{}
	err       error
}

type Request struct {
	InputDigest string
	Preemptions int
	Invocation  int
	Attempt     int
	Step        string // Invocation name for display; placement uses Handler.
	Handler     string
	Options     Options
	QueuedAt    int64 // Unix microseconds; preserves age on recovery.
	Affinity    Affinity
}

type Affinity struct {
	runner *runner
	held   *diskHold
}

type ticket struct {
	Request
	*readyBatch
	seq   uint64
	width int // adjacent requests with identical placement and permit constraints
}

// Input locality only breaks ties between eligible agents.
func (a *ticket) equivalent(b *ticket) bool {
	return a.Handler == b.Handler && a.Affinity == b.Affinity && a.Options.samePlacement(&b.Options)
}

// Equivalent siblings become eligible together and are served from the
// front. Skip the entire suffix in O(1) while the first is blocked.
func indexSpans(ready []*ticket) {
	for i := len(ready) - 1; i >= 0; i-- {
		t := ready[i]
		t.width = 1
		if i+1 < len(ready) && t.readyBatch == ready[i+1].readyBatch && t.equivalent(ready[i+1]) {
			t.width += ready[i+1].width
		}
	}
}

// Lease reserves capacity, not permission to execute. The recipient owns
// Release after Take, including when its execution fence loses a race.
type Lease struct {
	Agent      string
	Invocation int
	ticket     *ticket
	runner     *runner
	since      int64
	state      string
	resources  Resources
	cancel     context.CancelCauseFunc
}

func (l *Lease) Affinity() Affinity { return Affinity{runner: l.runner} }

func (s *Scheduler) Open(ctx context.Context, id string, limit int) (*Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r := s.runs[id]
	if r == nil || r.session != nil {
		return nil, fmt.Errorf("run %q is not registered or already has an owner", id)
	}
	c := &Session{s: s, run: r, ctx: ctx, limit: limit, wake: make(chan struct{}, 1)}
	r.session = c
	c.stop = context.AfterFunc(ctx, c.Close)
	return c, nil
}

var ErrQueueFull = errors.New("scheduler ready limit exceeded")

// RestorePermit accounts for an authorized attempt while the coordinator
// reconciles its receipt. No new work can use its permit in the meantime.
func (s *Scheduler) RestorePermit(p Concurrency) (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.Group == "" || p.Limit <= 0 {
		return nil, errors.New("invalid recovery permit")
	}
	g := s.groups[p.Group]
	if g == nil {
		g = &group{limit: p.Limit}
		s.groups[p.Group] = g
	} else if g.limit != p.Limit {
		return nil, fmt.Errorf("conflicting limits for concurrency group %q", p.Group)
	}
	g.refs++
	g.active++
	return sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		g.active--
		s.unref(p.Group)
		s.schedule()
	}), nil
}

// Submit validates the entire turn before publishing any of it.
func (c *Session) Submit(requests []Request) error {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	if err := c.ctx.Err(); err != nil {
		return err
	}
	// A permanent denial takes precedence over transient backpressure.
	if scope := c.run.scope; scope != nil {
		for i := range requests {
			if !scope.admits(&requests[i]) {
				return ErrAccess
			}
		}
	}
	if s.maxReady > 0 && len(requests) > s.maxReady-s.waiting {
		return ErrQueueFull
	}
	var groups map[string]int
	for i := range requests {
		req := &requests[i]
		if err := req.Options.ValidateFor(req.Handler); err != nil {
			return err
		}
		if a := req.Affinity.runner; a != nil && s.agents[a.ID] != a {
			return fmt.Errorf("workspace agent %q disconnected", a.ID)
		}
		if p := req.Options.Concurrency; p.Group != "" {
			if groups == nil {
				groups = make(map[string]int)
			}
			g := s.groups[p.Group]
			if g != nil && g.limit != p.Limit || groups[p.Group] != 0 && groups[p.Group] != p.Limit {
				return fmt.Errorf("conflicting limits for concurrency group %q", p.Group)
			}
			groups[p.Group] = p.Limit
		}
	}
	now := s.now().UnixMicro()
	q := c.run.queue
	if q.waiting == 0 {
		q.pass = max(q.pass, s.virtual)
	}
	c.ready = slices.Grow(c.ready, len(requests))
	var batch *readyBatch
	// Keep a wide fan-out cheap without retaining a whole turn for one
	// blocked ticket. Initialize the private copy directly in its batch.
	var tickets []ticket
	for i := range requests {
		if len(tickets) == 0 {
			// Eleven tickets fit in a 3456-byte size class on 64-bit Go.
			tickets = make([]ticket, min(11, len(requests)-i))
		}
		t := &tickets[0]
		tickets = tickets[1:]
		t.Request = requests[i]
		if h := t.Affinity.held; h != nil {
			// A copied affinity outside its workspace's lifetime or session
			// still names the registration, but cannot spend the hold.
			if h.released || h.owner != c {
				t.Affinity.held = nil
			} else {
				t.Affinity.runner.pinWaiters++
			}
		}
		if p := t.Options.Concurrency; p.Group != "" {
			if s.groups[p.Group] == nil {
				s.groups[p.Group] = &group{limit: p.Limit}
			}
			g := s.groups[p.Group]
			g.refs++
			if c.byPermit == nil {
				c.byPermit = make(map[*group]int)
			}
			c.byPermit[g]++
		}
		t.Options = t.Options.Clone()
		t.Options.Resources = t.Options.Resources.request()
		t.QueuedAt = cmp.Or(t.QueuedAt, now)
		if batch == nil || batch.queuedAt != t.QueuedAt {
			if len(c.ready) == 0 {
				c.backdated = false
			} else if t.QueuedAt < c.ready[len(c.ready)-1].QueuedAt {
				c.backdated = true
			}
			batch = &readyBatch{owner: c, queuedAt: t.QueuedAt, after: s.grants}
			heap.Push(&s.batches, batch)
		} else if t.Invocation <= requests[i-1].Invocation {
			batch.unordered = true
		}
		batch.remaining++
		s.sequence++
		t.readyBatch, t.seq = batch, s.sequence
		c.ready = append(c.ready, t)
	}
	indexSpans(c.ready[len(c.ready)-len(requests):])
	q.waiting += len(requests)
	s.waiting += len(requests)
	if c.list == nil && len(c.ready) != 0 {
		c.indexReady()
	}
	s.schedule()
	return nil
}

// Skip even interleaved fan-outs when every ticket needs a saturated
// permit. An ungrouped request must always get a chance to backfill.
func (c *Session) permitsFull() bool {
	if len(c.byPermit) == 0 || len(c.ready) <= len(c.byPermit) {
		return false
	}
	blocked := 0
	for g, n := range c.byPermit {
		if g.active < g.limit {
			return false
		}
		blocked += n
	}
	return blocked == len(c.ready)
}

func (c *Session) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *Session) Wake() <-chan struct{} { return c.wake }

func (c *Session) Take() ([]*Lease, error) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	grants := c.reserved
	c.reserved = nil
	return grants, c.err
}

// Expire withdraws ready work and untaken reservations in one pass. A
// lease already taken for an offer belongs to the owner until it returns.
func (c *Session) Expire(now int64) {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	expired := func(t *ticket) bool {
		at := t.Options.QueueDeadline(t.QueuedAt)
		return at != 0 && at <= now
	}
	before := len(c.ready)
	c.ready = slices.DeleteFunc(c.ready, func(t *ticket) bool {
		if !expired(t) {
			return false
		}
		s.dequeue(t)
		if g := s.groups[t.Options.Concurrency.Group]; g != nil {
			c.dropWaiter(g)
		}
		s.forget(t)
		return true
	})
	if removed := before - len(c.ready); removed > 0 {
		s.waiting -= removed
		c.run.queue.waiting -= removed
		// Different deadlines can split an equivalent span.
		indexSpans(c.ready)
		c.indexReady()
	}
	c.reserved = slices.DeleteFunc(c.reserved, func(l *Lease) bool {
		if !expired(l.ticket) {
			return false
		}
		l.releaseLocked()
		return true
	})
	s.schedule()
}

func (c *Session) dropWaiter(g *group) {
	c.byPermit[g]--
	if c.byPermit[g] == 0 {
		delete(c.byPermit, g)
	}
}

func (c *Session) Close() {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if c.err == nil {
		c.closeLocked(cmp.Or(c.ctx.Err(), context.Canceled))
		c.s.schedule()
	}
}

func (c *Session) closeLocked(err error) {
	c.stop()
	c.err = err
	c.run.session = nil
	for _, t := range c.ready {
		c.s.dequeue(t)
		c.s.forget(t)
	}
	c.s.waiting -= len(c.ready)
	c.run.queue.waiting -= len(c.ready)
	c.ready = nil
	c.indexReady()
	c.byPermit = nil
	for _, l := range c.reserved {
		l.releaseLocked()
	}
	c.reserved = nil
	c.signal()
}

func (s *Scheduler) forget(t *ticket) {
	if s.protect == t {
		s.protect = nil
	}
	if name := t.Options.Concurrency.Group; name != "" {
		s.unref(name)
	}
}

func (s *Scheduler) unref(name string) {
	g := s.groups[name]
	g.refs--
	if g.refs == 0 {
		delete(s.groups, name)
	}
}

// Current checks the agent generation and run scope before an offer is
// authorized. A stale offer must be retried under the current scope.
func (l *Lease) Current() bool {
	s := l.ticket.owner.s
	s.mu.Lock()
	defer s.mu.Unlock()
	_, active := s.active[l]
	scope := l.ticket.owner.run.scope
	return active && s.agents[l.Agent] == l.runner && l.ticket.owner.err == nil &&
		scope.allows(l.runner) && (len(l.ticket.Options.Bindings) == 0 || scope.allowsBindings(l.ticket.Options.Bindings))
}

func (l *Lease) Release() {
	s := l.ticket.owner.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.active[l]; ok {
		l.releaseLocked()
		s.schedule()
	}
}

func (l *Lease) releaseLocked() {
	s := l.ticket.owner.s
	delete(s.active, l)
	l.runner.used.add(l.resources, -1)
	l.runner.active--
	r := l.ticket.owner.run
	r.active--
	if r.active == 0 {
		r.queue.activeRuns--
		if r.session != nil && len(r.session.ready) != 0 {
			r.session.indexReady()
		}
	}
	if name := l.ticket.Options.Concurrency.Group; name != "" {
		s.groups[name].active--
	}
	s.forget(l.ticket)
}
