package scheduler

// Activity counts physical work for a registered run. Offers count as queued
// until Running; a stopping attempt still executes until Release. Reason and
// Since (Unix microseconds) describe a wait only when nothing is executing.
type Activity struct {
	Executing int
	Queued    int
	Started   bool // An attempt has started in this run, possibly before replay.
	Reason    string
	Since     int64
}

// MarkStarted restores a prior execution on replay, without creating a lease.
func (c *Session) MarkStarted() {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.run.started = true
}

func (a *Activity) pending(n int, at int64) {
	if a.Queued == 0 || at < a.Since {
		a.Since = at
	}
	a.Queued += n
}

func (l *Lease) executing() bool {
	return l.state == "running" || l.state == "stopping"
}

// Activities reports only requested, registered runs. Read the outstanding
// leases once per batch, and use each ready queue's head as its representative
// rather than walking a fan-out. Recovered timestamps may differ from FIFO order.
func (s *Scheduler) Activities(ids []string) map[string]Activity {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]Activity, min(len(ids), len(s.runs)))
	var active bool
	for _, id := range ids {
		if r := s.runs[id]; r != nil {
			out[id] = Activity{Started: r.started}
			active = active || r.active != 0
		}
	}
	if active {
		for l := range s.active {
			r := l.ticket.owner.run
			a, ok := out[r.id]
			if !ok || s.runs[r.id] != r { // An old lease can outlive End.
				continue
			}
			if l.executing() {
				a.Executing++
			} else {
				a.pending(1, l.ticket.QueuedAt)
			}
			out[r.id] = a
		}
	}

	var held *runner
	if s.protect != nil && len(out) != 0 {
		_, held, _ = s.placement(s.protect, nil)
	}
	for id, a := range out {
		var ready []*ticket
		if c := s.runs[id].session; c != nil {
			ready = c.ready
		}
		if len(ready) != 0 {
			a.pending(len(ready), ready[0].QueuedAt)
		}
		switch {
		case a.Queued == 0:
			continue
		case a.Executing != 0:
			a.Since = 0
		case len(ready) == 0:
			a.Reason = "dispatching"
		default:
			a.Reason = s.activityReason(ready[0], held)
		}
		out[id] = a
	}
	return out
}

// Only expose fixed codes, never a placement diagnostic or an agent ID.
func (s *Scheduler) activityReason(t *ticket, held *runner) string {
	switch t.owner.blocked() {
	case queuePaused:
		return "queue_paused"
	case queueLimit:
		return "queue_limit"
	case runLimit:
		return "run_limit"
	case canceled:
		return ""
	}
	_, feasible, reason := s.placement(t, held)
	switch reason {
	case groupLimit:
		return "concurrency"
	case noMatch, noBinding:
		return "no_agent"
	case draining:
		return "draining"
	case "":
		return "dispatching"
	}
	// Distinguish requests that cannot fit even on an idle agent from
	// those waiting for currently occupied or protected capacity.
	if feasible == nil {
		return "resources"
	}
	return "capacity"
}
