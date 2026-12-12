package scheduler

import (
	"fmt"
	"slices"
	"strings"
)

// Driver gives a single virtual-time owner control of scheduling boundaries.
// The owner submits all changes at one instant, then Dispatch takes grants
// across sessions in reservation order. No polling, callbacks or worker races.
// Use non-canceling sessions and release every grant before closing its owner.
type Driver struct {
	*Scheduler
	grants      []*Lease
	interrupted *Lease
}

func NewDriver(config Config) *Driver {
	d := &Driver{Scheduler: New(config)}
	d.driver = d
	return d
}

// Dispatch returns already-taken leases. The slice lasts until the next call.
func (d *Driver) Dispatch() ([]*Lease, BlockedStats) {
	d.mu.Lock()
	defer d.mu.Unlock()
	clear(d.grants)
	d.grants = d.grants[:0]
	d.blocked = BlockedStats{}
	d.scheduleLocked(d.now().UnixMicro())
	return d.grants, d.blocked
}

func (l *Lease) Session() *Session { return l.ticket.owner }

// TakeInterruption reports the one outstanding automatic reclaim request.
// As with a worker, the driver must confirm termination by releasing the lease.
func (d *Driver) TakeInterruption() *Lease {
	l := d.interrupted
	d.interrupted = nil
	return l
}

// ConfigureFleet applies a snapshot without losing running reservations,
// queue service history or pins on surviving agents. Callers reconcile lost
// agents first. Omitted queues stop admitting work until they reappear.
func (d *Driver) ConfigureFleet(config Config, agents []Agent, drained, paused []string) error {
	d.maxReady, d.preemptForCritical = config.MaxReady, config.PreemptForCritical
	for name, q := range d.queues {
		_, ok := config.Queues[name]
		q.paused = !ok && name != "default"
	}
	d.queues["default"].Queue = Queue{Weight: 1}
	for name, policy := range config.Queues {
		if d.queues[name] == nil {
			d.queues[name] = &queue{name: name}
		}
		policy.Weight = max(1, policy.Weight)
		d.queues[name].Queue = policy
	}
	for _, name := range paused {
		if q := d.queues[name]; q != nil {
			q.paused = true
		}
	}
	next := make(map[string]*runner, len(agents))
	clear(d.fleet)
	d.fleet = d.fleet[:0]
	for _, agent := range agents {
		if err := agent.Normalize(); err != nil {
			return err
		}
		if next[agent.ID] != nil {
			return fmt.Errorf("duplicate agent %q", agent.ID)
		}
		a := d.agents[agent.ID]
		if a == nil {
			a = &runner{}
		}
		a.Agent, a.hardDrain = agent.clone(), false
		next[a.ID] = a
		d.fleet = append(d.fleet, a)
	}
	for _, id := range drained {
		if a := next[id]; a != nil {
			a.hardDrain = true
		}
	}
	d.agents = next
	slices.SortFunc(d.fleet, func(a, b *runner) int { return strings.Compare(a.ID, b.ID) })
	return nil
}

// Unplaceable counts requests that could not start even on an idle fleet.
// This walks the backlog once at the observation horizon, never per grant.
func (d *Driver) Unplaceable() int {
	n := 0
	for _, r := range d.runs {
		if r.session == nil {
			continue
		}
		for ready := r.session.ready; len(ready) > 0; {
			t := ready[0]
			if r.queue.paused || !slices.ContainsFunc(d.fleet, func(a *runner) bool { return a.static(t) == "" }) {
				n += t.width
			}
			ready = ready[t.width:]
		}
	}
	return n
}
