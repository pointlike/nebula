package scheduler

import (
	"cmp"
	"slices"
)

type Snapshot struct {
	Total   int          `json:"total"`
	Agents  []AgentState `json:"agents"`
	Queues  []QueueState `json:"queues"`
	Waiting []Work       `json:"waiting"`
	Active  []Work       `json:"active"`
}

type AgentState struct {
	Agent
	Used        Resources `json:"used"`
	Running     int       `json:"running"`
	Draining    bool      `json:"draining"`
	Maintenance bool      `json:"maintenance,omitempty"`
	Pins        int       `json:"pins,omitempty"`
}

type QueueState struct {
	Queue
	Name       string `json:"name"`
	ActiveRuns int    `json:"activeRuns"`
	Running    int    `json:"running"`
	Waiting    int    `json:"waiting"`
	Paused     bool   `json:"paused"`
}

type Work struct {
	Preemptible       bool              `json:"preemptible,omitempty"`
	State             string            `json:"state"`
	Blocked           map[string]string `json:"blocked,omitempty"`
	Preemptions       int               `json:"preemptions,omitempty"`
	Run               string            `json:"run"`
	Invocation        int               `json:"invocation"`
	Attempt           int               `json:"attempt"`
	Handler           string            `json:"handler"`
	Queue             string            `json:"queue"`
	Priority          string            `json:"priority"`
	EffectivePriority string            `json:"effectivePriority"`
	QueuedAt          int64             `json:"queuedAt"`
	Since             int64             `json:"since"`
	Options           Options           `json:"options"`
	Agent             string            `json:"agent,omitempty"`
	Reason            string            `json:"reason,omitempty"`
}

func (t *ticket) work(now int64, agent, reason string) Work {
	r := t.owner.run
	return Work{State: "queued", Preemptions: t.Preemptions, Run: r.id, Invocation: t.Invocation, Attempt: t.Attempt, Handler: t.Handler,
		Queue: r.queue.name, Priority: priorities[r.priority], EffectivePriority: priorities[t.priority(now)],
		QueuedAt: t.QueuedAt, Since: t.QueuedAt, Options: t.Options.Clone(), Agent: agent, Reason: reason}
}

func (s *Scheduler) Snapshot() Snapshot {
	return s.Inspect("", 0)
}

// Agents avoids walking any queued or running work on inventory requests.
func (s *Scheduler) Agents() []AgentState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.agentStates()
}

// Inventory starts tracking fleet changes on the first read. Later reads
// return a zero timestamp if nothing changed. An analytics worker can thus
// coalesce changes without copying an idle fleet, walking pending work, or
// recording a connection at the later time of the next flush.
func (s *Scheduler) Inventory(after int64) (at int64, agents []AgentState, paused []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inventoryAt == 0 {
		s.inventoryAt = max(1, s.now().UnixMicro())
	}
	if s.inventoryAt <= after {
		return 0, nil, nil
	}
	for name, q := range s.queues {
		if q.paused {
			paused = append(paused, name)
		}
	}
	slices.Sort(paused)
	return s.inventoryAt, s.agentStates(), paused
}

func (s *Scheduler) inventoryChanged() {
	if s.inventoryAt != 0 {
		s.inventoryAt = max(s.inventoryAt+1, s.now().UnixMicro())
	}
}

func (s *Scheduler) agentStates() []AgentState {
	states := make([]AgentState, 0, len(s.agents))
	for _, a := range s.fleet {
		states = append(states, AgentState{
			Agent: a.Agent.clone(), Used: a.used, Running: a.active,
			Draining: a.draining(), Maintenance: a.maintenance, Pins: a.pins,
		})
	}
	return states
}

// Inspect limits work before copying options or computing placement
// explanations, so a dashboard poll does not expand a wide fan-out.
func (s *Scheduler) Inspect(run string, limit int) Snapshot {
	s.mu.Lock()
	ids := make([]string, 0, len(s.runs))
	total := 0
	for id, r := range s.runs {
		if r.session != nil && (run == "" || id == run) {
			ids = append(ids, id)
			total += len(r.session.ready)
		}
	}
	count := total
	if limit > 0 {
		count = min(limit, count)
	}
	result := Snapshot{
		Total:  total,
		Agents: s.agentStates(), Queues: make([]QueueState, 0, len(s.queues)),
		Waiting: make([]Work, 0, count), Active: make([]Work, 0, len(s.active)),
	}
	type counts struct{ running, reserved int }
	work := make(map[*queue]counts)
	for l := range s.active {
		q := l.ticket.owner.run.queue
		n := work[q]
		if l.executing() {
			n.running++
		} else {
			n.reserved++
		}
		work[q] = n
	}
	for _, q := range s.queues {
		n := work[q]
		result.Queues = append(result.Queues, QueueState{q.Queue, q.name, q.activeRuns, n.running, q.waiting + n.reserved, q.paused})
	}
	now := s.now().UnixMicro()
	var held *runner
	if s.protect != nil {
		_, held, _ = s.placement(s.protect, nil)
	}
	slices.Sort(ids)
	for _, id := range ids {
		r := s.runs[id]
		if len(result.Waiting) >= count {
			continue
		}
		for ready := r.session.ready; len(ready) > 0 && len(result.Waiting) < count; {
			t := ready[0]
			reason := r.session.blocked()
			if reason == "" {
				if t == s.protect && held != nil {
					reason = "collecting capacity on " + held.ID
				} else {
					_, _, reason = s.placement(t, held)
				}
			}
			blocked := map[string]string{}
			for _, a := range s.agents {
				why := a.static(t)
				if why == "" {
					why = a.blocked(t, held)
				}
				if why == "" {
					why = reason
				}
				blocked[a.ID] = why
			}
			for _, sibling := range ready[:min(t.width, count-len(result.Waiting))] {
				w := sibling.work(now, "", reason)
				w.Blocked = blocked
				result.Waiting = append(result.Waiting, w)
			}
			ready = ready[t.width:]
		}
	}
	for l := range s.active {
		if run != "" && l.ticket.owner.run.id != run {
			continue
		}
		w := l.ticket.work(now, l.Agent, "")
		w.Since, w.State = l.since, l.state
		w.Preemptible = l.cancel != nil
		result.Active = append(result.Active, w)
	}
	s.mu.Unlock()

	slices.SortFunc(result.Agents, func(a, b AgentState) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(result.Queues, func(a, b QueueState) int { return cmp.Compare(a.Name, b.Name) })
	compare := func(a, b Work) int {
		return cmp.Or(cmp.Compare(a.QueuedAt, b.QueuedAt), cmp.Compare(a.Run, b.Run), cmp.Compare(a.Invocation, b.Invocation))
	}
	slices.SortFunc(result.Waiting, compare)
	slices.SortFunc(result.Active, compare)
	return result
}
