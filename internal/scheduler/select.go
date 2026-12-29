package scheduler

import (
	"cmp"
	"slices"
	"time"
)

const (
	ageInterval  = 30 * time.Second
	maxBackfills = 8

	canceled    = "canceled"
	queuePaused = "queue paused"
	queueLimit  = "queue run limit"
	runLimit    = "run parallelism limit"
)

func (t *ticket) priority(now int64) int {
	p := t.owner.run.priority
	if p == 0 || p == 4 {
		return p
	}
	age := max(0, now-t.QueuedAt) / ageInterval.Microseconds()
	return min(3, p+int(age))
}

// Only explicitly critical work can cut across queues. Aging raises
// ordinary work up to high, and idle never competes for a fair share.
func (t *ticket) class() int {
	switch t.owner.run.priority {
	case 0:
		return 0
	case 4:
		return 2
	}
	return 1
}

func (q *queue) full() bool {
	return q.MaxConcurrentRuns > 0 && q.activeRuns >= q.MaxConcurrentRuns
}

func (c *Session) blocked() string {
	r, q := c.run, c.run.queue
	switch {
	case c.ctx.Err() != nil:
		return canceled
	case q.paused:
		return queuePaused
	case r.active == 0 && q.full():
		return queueLimit
	case c.limit > 0 && r.active >= c.limit:
		return runLimit
	}
	return ""
}

type candidate struct {
	t     *ticket
	index int
	agent *runner
}

// Weighted virtual starts between queues; within a queue, priority then
// least recently served run. A fresh or previously idle queue cannot bank
// unlimited credit. Equal deadlines always have a stable tie breaker.
func (a *ticket) before(b *ticket, now int64) bool {
	ar, br := a.owner.run, b.owner.run
	aq, bq := ar.queue, br.queue
	return cmp.Or(cmp.Compare(b.class(), a.class()), cmp.Compare(aq.pass, bq.pass), cmp.Compare(aq.last, bq.last),
		cmp.Compare(b.priority(now), a.priority(now)), cmp.Compare(ar.last, br.last),
		cmp.Compare(a.seq, b.seq)) < 0
}

func (s *Scheduler) pick(now int64) candidate {
	// Backfill resource holes, but after a bounded number of starts or
	// sufficient age, drain one compatible agent for the blocked ticket.
	// All other agents continue to make progress.
	var held *runner
	var protected candidate
	if t := s.protect; t != nil {
		if t.class() != 0 && t.owner.blocked() == "" {
			free, possible, _ := s.placement(t, nil)
			if free != nil {
				protected = candidate{t, slices.Index(t.owner.ready, t), free}
			}
			held = possible
		}
		if held == nil {
			s.protect = nil
		}
	}
	var best candidate
	var protect *ticket
	var blocked BlockedStats
	consider := func(c *Session) bool {
		if reason := c.blocked(); reason != "" {
			blocked.add(reason, len(c.ready))
			return false
		}
		if c.permitsFull() {
			blocked.Concurrency += len(c.ready)
			return false
		}
		for i := 0; i < len(c.ready); i += c.ready[i].width {
			t := c.ready[i]
			free, possible, reason := s.placement(t, held)
			if free != nil {
				if best.t == nil || t.before(best.t, now) {
					best = candidate{t, i, free}
				}
				return i == 0
			}
			// Before any ticket ages, later tickets in this run rank below
			// its head and have waited through no more grants. Skip them if
			// the head loses and none can claim backfill protection.
			if i == 0 && t.width < len(c.ready) && best.t != nil &&
				s.grants-t.after < maxBackfills && s.batches[0].queuedAt > now-ageInterval.Microseconds() &&
				!t.before(best.t, now) {
				break
			}
			blocked.add(reason, t.width)
			if held == nil && possible != nil && t.class() != 0 &&
				(s.grants-t.after >= maxBackfills || now-t.QueuedAt >= ageInterval.Microseconds()) &&
				(protect == nil || t.seq < protect.seq) {
				protect = t
			}
		}
		return false
	}
	for _, c := range s.others {
		consider(c)
	}
	for _, q := range s.queues {
		if len(q.heads) == 0 || q.paused || q.full() {
			continue
		}
		// A placeable head rules out backfill and protection for every
		// equivalent head. Only the winner needs a locality tie-break.
		if consider(q.heads[0]) && !q.heads[0].canBeOvertaken(now) {
			continue
		}
		for _, c := range q.heads[1:] {
			consider(c)
		}
	}
	if protected.t != nil && (best.t == nil || best.t.class() != 2 || protected.t.class() == 2) {
		return protected
	}
	if protect != nil {
		s.protect = protect
		return s.pick(now)
	}
	// Only the final unsuccessful pass needs per-session diagnostics for
	// queues closed to new runs. Cancellation takes precedence there too.
	if best.t == nil {
		for _, q := range s.queues {
			if q.paused || q.full() {
				for _, c := range q.heads {
					blocked.add(c.blocked(), len(c.ready))
				}
			}
		}
		s.blocked = blocked
	}
	return best
}

func (s *Scheduler) schedule() {
	if s.driver != nil {
		return
	}
	s.blocked = BlockedStats{}
	if s.waiting == 0 {
		return
	}
	// Time an entire scheduling pass with the monotonic clock, even when
	// the policy clock is virtual. A single pass may issue many grants.
	start := time.Now()
	defer func() { s.decisionDuration.Observe(time.Since(start)) }()
	now := start.UnixMicro()
	if s.clock != nil {
		now = s.clock().UnixMicro()
	}
	s.scheduleLocked(now)
}

func (s *Scheduler) scheduleLocked(now int64) {
	for s.waiting > 0 {
		// An idle workspace between operations doesn't make a maintenance
		// agent available. Avoid scanning the backlog until a pin is queued.
		var available, space bool
		for _, a := range s.fleet {
			if a.hardDrain || a.maintenance && (a.pins == 0 || a.pinWaiters == 0) {
				continue
			}
			available = true
			if a.space() {
				space = true
				break
			}
		}
		if !space {
			if available {
				s.blocked.Capacity = s.waiting
			} else {
				s.blocked.NoAgent = s.waiting
			}
			s.reclaim()
			return
		}
		winner := s.pick(now)
		if winner.t == nil {
			s.reclaim()
			return
		}
		s.reserve(winner, now)
	}
}

func (s *Scheduler) reserve(w candidate, now int64) {
	t, a := w.t, w.agent
	c := t.owner
	r, q := c.run, c.run.queue
	if w.index <= len(c.ready)/2 {
		// Backfill behind a blocked head without shifting the backlog.
		copy(c.ready[1:w.index+1], c.ready[:w.index])
		c.ready[0] = nil
		c.ready = c.ready[1:]
	} else {
		c.ready = slices.Delete(c.ready, w.index, w.index+1)
	}
	if s.protect == t {
		s.protect = nil
	}
	s.dequeue(t)
	q.waiting--
	s.waiting--
	s.grants++
	q.last, r.last = s.grants, s.grants
	s.virtual = max(q.pass, s.virtual)
	q.pass = s.virtual + a.charge(t.Options.Resources)/float64(q.Weight)
	if r.active == 0 {
		q.activeRuns++
	}
	r.active++
	c.indexReady()
	a.active++
	a.used.add(t.need(), 1)
	if g := s.groups[t.Options.Concurrency.Group]; g != nil {
		g.active++
		c.dropWaiter(g)
	}
	l := &Lease{Agent: a.ID, Invocation: t.Invocation, ticket: t, runner: a, since: now, resources: t.need(), state: "offered"}
	s.active[l] = struct{}{}
	if s.driver != nil {
		s.driver.grants = append(s.driver.grants, l)
		return
	}
	c.reserved = append(c.reserved, l)
	c.signal()
}
