package scheduler

import (
	"context"
	"errors"
)

const MaxPreemptions = 2

var ErrPreempted = errors.New("preempted for higher-priority work")

func (l *Lease) Accepted()   { l.setState("accepted") }
func (l *Lease) Authorized() { l.setState("authorized") }
func (l *Lease) setState(state string) {
	s := l.ticket.owner.s
	s.mu.Lock()
	defer s.mu.Unlock()
	l.state = state
}

// Each physical attempt gets its own cancellation boundary. A request to
// preempt never releases capacity: only the executor's return can do that.
func (l *Lease) Running(ctx context.Context) (context.Context, context.CancelFunc) {
	s := l.ticket.owner.s
	s.mu.Lock()
	defer s.mu.Unlock()
	l.state = "running"
	t := l.ticket
	t.owner.run.started = true
	if t.Options.Preemption != "restart" || t.Preemptions >= MaxPreemptions {
		return ctx, nil
	}
	run, stop := context.WithCancelCause(ctx)
	l.cancel = stop
	if s.waiting > 0 {
		s.reclaim()
	}
	return run, func() { stop(nil) }
}

func (l *Lease) interrupt() {
	if d := l.ticket.owner.s.driver; d != nil {
		d.interrupted = l
	}
	l.state = "stopping"
	l.cancel(ErrPreempted)
	l.cancel = nil
}

func (s *Scheduler) Preempt(run string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var victim *Lease
	for l := range s.active {
		if l.ticket.owner.run.id == run && l.cancel != nil && (victim == nil || l.ticket.seq > victim.ticket.seq) {
			victim = l
		}
	}
	if victim == nil {
		return errors.New("no running restartable attempt with preemption budget")
	}
	victim.interrupt()
	return nil
}

// Interrupt at most one lower-priority operation, and only if its confirmed
// return alone will make a ready critical assignment fit.
func (s *Scheduler) reclaim() {
	if !s.preemptForCritical {
		return
	}
	var victim *Lease
	for _, r := range s.runs {
		if r.priority != 4 || r.session == nil || r.session.blocked() != "" || r.session.permitsFull() {
			continue
		}
		for i := 0; i < len(r.session.ready); i += r.session.ready[i].width {
			t := r.session.ready[i]
			if g := s.groups[t.Options.Concurrency.Group]; g != nil && g.active >= g.limit {
				continue
			}
			for l := range s.active {
				if l.state == "stopping" {
					return
				}
				if l.cancel == nil || l.ticket.class() == 2 || s.agents[l.Agent] != l.runner || l.runner.static(t) != "" {
					continue
				}
				used := l.runner.used
				used.add(l.resources, -1)
				if !l.runner.Capacity.fits(used, t.need()) {
					continue
				}
				if victim == nil || l.ticket.owner.run.priority < victim.ticket.owner.run.priority ||
					l.ticket.owner.run.priority == victim.ticket.owner.run.priority && l.ticket.seq > victim.ticket.seq {
					victim = l
				}
			}
		}
	}
	if victim != nil {
		victim.interrupt()
	}
}
