package simulation

import (
	"container/heap"
	"fmt"
	"time"

	"nebula/internal/engine"
)

type alarmKind uint8

// A command finishing at a boundary has already run for the whole interval.
// Commit its receipt before applying the next fleet/fault snapshot. Admit new
// work only after processing all transitions at this instant.
const (
	commandDone alarmKind = iota
	queueExpiry
	waitDone
	tailDone
	ready
	fleetChange
	faultOff
	faultOn
	stopDetached
	expireLease
)

type alarm struct {
	at, seq int64
	kind    alarmKind
	run     *simRun
	id      int
	command *command
	agent   *simAgent
	index   int
}

type calendar []*alarm

func (h calendar) Len() int { return len(h) }
func (h calendar) Less(i, j int) bool {
	a, b := h[i], h[j]
	if a.at != b.at {
		return a.at < b.at
	}
	if a.kind != b.kind {
		return a.kind < b.kind
	}
	return a.seq < b.seq
}
func (h calendar) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index, h[j].index = i, j
}
func (h *calendar) Push(x any) {
	a := x.(*alarm)
	a.index = len(*h)
	*h = append(*h, a)
}
func (h *calendar) Pop() any {
	i := len(*h) - 1
	a := (*h)[i]
	(*h)[i] = nil
	*h = (*h)[:i]
	a.index = -1
	return a
}

func (s *simulator) clock() time.Time { return time.UnixMicro(s.now) }

func (s *simulator) schedule(a *alarm) {
	if a.at > s.w.DurationUs {
		return
	}
	s.seq++
	a.seq = s.seq
	heap.Push(&s.events, a)
}

// Arrivals already have a stable ordering. Merge their cursor with the
// calendar instead of building another heap containing the whole workload.
func (s *simulator) run() error {
	for i, c := range s.w.Changes {
		s.schedule(&alarm{at: c.AtUs, kind: fleetChange, id: i})
	}
	for i, f := range s.opt.Faults {
		s.schedule(&alarm{at: int64(f.At), kind: faultOn, id: i})
		if f.Duration > 0 {
			s.schedule(&alarm{at: int64(f.At + f.Duration), kind: faultOff, id: i})
		}
	}
	next := 0
	for {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		at := s.w.DurationUs
		if len(s.events) > 0 {
			at = s.events[0].at
		}
		if next < len(s.w.Runs) {
			at = min(at, s.w.Runs[next].AtUs)
		}
		if at < s.now {
			return fmt.Errorf("simulation events out of order at %dµs", at)
		}
		if err := s.advance(at); err != nil {
			return err
		}

		// Commit simultaneous control changes together: two overlapping
		// outages must never transiently reopen admission or reconciliation.
		changed := false
		for len(s.events) > 0 && s.events[0].at == s.now {
			if err := s.ctx.Err(); err != nil {
				return err
			}
			a := heap.Pop(&s.events).(*alarm)
			if a.run != nil && a.run.closed {
				continue
			}
			var err error
			switch a.kind {
			case commandDone:
				err = s.stop(a.command, a.command.status)
			case queueExpiry:
				// Process all boundary events before any new grants. Expiring
				// a wide fan-out must not scan the ready list once per sibling.
				r := a.run
				if r.expiredAt != s.now {
					r.session.Expire(s.now)
					r.expiredAt = s.now
				}
				s.dequeue(&r.nodes[a.id-1])
				s.record("completed", r, a.id, "", "queue-timeout")
				outcome := Outcome{Status: "queue-timeout", Failure: &engine.Failure{Kind: "queue-timeout"}}
				err = s.settle(r, a.id, outcome, r.flow == nil)
			case waitDone:
				err = s.settle(a.run, a.id, Outcome{Status: "passed"}, false)
			case tailDone:
				s.finish(a.run)
			case ready:
				err = s.activate(a.run, a.id)
			case fleetChange:
				s.fleet = s.w.Changes[a.id]
				s.record("fleet", nil, 0, "", "")
				changed = true
			case faultOn, faultOff:
				changed = s.toggle(a.id, a.kind == faultOn) || changed
			case stopDetached, expireLease:
				if changed {
					if err = s.syncFleet(); err != nil {
						return err
					}
					changed = false
				}
				err = s.detach(a)
			}
			if err != nil {
				return err
			}
		}
		if changed {
			if err := s.syncFleet(); err != nil {
				return err
			}
		}
		for next < len(s.w.Runs) && s.w.Runs[next].AtUs == s.now {
			if err := s.ctx.Err(); err != nil {
				return err
			}
			if err := s.arrive(next); err != nil {
				return fmt.Errorf("run %d: %w", next+1, err)
			}
			next++
		}
		// A zero-duration join issued on arrival is a dependency edge,
		// not a reason to run another scheduling pass ahead of its child.
		if len(s.events) > 0 && s.events[0].at == s.now {
			continue
		}
		if err := s.dispatch(); err != nil {
			return err
		}
		s.result.MaxBacklog = max(s.result.MaxBacklog, s.queued)
		if len(s.events) > 0 && s.events[0].at == s.now {
			continue
		}
		s.checkRecovery()
		if s.now == s.w.DurationUs {
			return nil
		}
	}
}
