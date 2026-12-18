package scheduler

import (
	"cmp"
	"slices"
)

type Snapshot struct {
	Total    int          `json:"total"`
	Agents   []AgentState `json:"agents"`
	Queues   []QueueState `json:"queues"`
	Waiting  []Work       `json:"waiting"`
	Active   []Work       `json:"active"`
	At       int64        `json:"at,omitempty"`
	Selected *Work        `json:"selected,omitempty"`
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
	OldestAt   int64  `json:"oldestAt,omitempty"`
}

type Work struct {
	Preemptible       bool              `json:"preemptible,omitempty"`
	State             string            `json:"state"`
	Blocked           map[string]string `json:"blocked,omitempty"`
	Preemptions       int               `json:"preemptions,omitempty"`
	Run               string            `json:"run"`
	Invocation        int               `json:"invocation"`
	Attempt           int               `json:"attempt"`
	Step              string            `json:"step,omitempty"`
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

// QueueCounts samples the configured queues and outstanding leases, without
// inspecting ready work, computing placement or copying agent advertisements.
func (s *Scheduler) QueueCounts() (at int64, states []QueueState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.now().UnixMicro(), s.queueStates(false)
}

func (s *Scheduler) queueStates(oldest bool) []QueueState {
	states := make([]QueueState, 0, len(s.queues))
	byQueue := make(map[*queue]*QueueState, len(s.queues))
	for _, q := range s.queues {
		states = append(states, QueueState{
			Queue: q.Queue, Name: q.name, ActiveRuns: q.activeRuns, Waiting: q.waiting, Paused: q.paused,
		})
		byQueue[q] = &states[len(states)-1]
	}
	if oldest {
		for _, r := range s.runs {
			if r.session == nil {
				continue
			}
			for ready := r.session.ready; len(ready) > 0; {
				byQueue[r.queue].noteOldest(ready[0].QueuedAt)
				ready = ready[r.session.orderedPrefix(ready):]
			}
		}
	}
	for l := range s.active {
		q := byQueue[l.ticket.owner.run.queue]
		if l.executing() {
			q.Running++
		} else {
			q.Waiting++
			if oldest {
				q.noteOldest(l.ticket.QueuedAt)
			}
		}
	}
	return states
}

func (q *QueueState) noteOldest(at int64) {
	if q.OldestAt == 0 || at < q.OldestAt {
		q.OldestAt = at
	}
}

func (s *Scheduler) snapshot(run string, now int64, dashboard bool) Snapshot {
	result := Snapshot{
		Agents: s.agentStates(), Queues: s.queueStates(dashboard),
		Active: make([]Work, 0, len(s.active)),
	}
	for l := range s.active {
		if run != "" && l.ticket.owner.run.id != run {
			continue
		}
		w := l.ticket.work(now, l.Agent, "")
		w.Since, w.State = l.since, l.state
		w.Preemptible = l.cancel != nil
		if dashboard {
			w.Step = l.ticket.Step
		}
		result.Active = append(result.Active, w)
	}
	return result
}

func (s *Scheduler) heldAgent() *runner {
	if s.protect == nil {
		return nil
	}
	_, held, _ := s.placement(s.protect, nil)
	return held
}

// Equivalent siblings normally share a placement decision. Only the first
// ticket owns a reservation; the others may be blocked by that reservation.
func (s *Scheduler) reason(t *ticket, held *runner) (string, int) {
	if reason := t.owner.blocked(); reason != "" {
		return reason, t.width
	}
	if t == s.protect && held != nil {
		return "collecting capacity on " + held.ID, 1
	}
	_, _, reason := s.placement(t, held)
	return reason, t.width
}

func (s *Scheduler) blockers(t *ticket, held *runner, reason string) map[string]string {
	if t == s.protect {
		held = nil // Report the slot or resources the reservation owner still needs.
	}
	blocked := make(map[string]string, len(s.fleet))
	for _, a := range s.fleet {
		why := a.static(t)
		if why == "" {
			why = a.blocked(t, held)
		}
		blocked[a.ID] = cmp.Or(why, reason)
	}
	return blocked
}

func compareWork(a, b Work) int {
	return cmp.Or(cmp.Compare(a.QueuedAt, b.QueuedAt), cmp.Compare(a.Run, b.Run), cmp.Compare(a.Invocation, b.Invocation))
}

func (s *Snapshot) sortInventory() {
	// agentStates already follows the ID-ordered fleet.
	slices.SortFunc(s.Queues, func(a, b QueueState) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(s.Active, compareWork)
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
	now := s.now().UnixMicro()
	result := s.snapshot(run, now, false)
	result.Total, result.Waiting = total, make([]Work, 0, count)
	held := s.heldAgent()
	slices.Sort(ids)
	for _, id := range ids {
		r := s.runs[id]
		if len(result.Waiting) >= count {
			continue
		}
		for ready := r.session.ready; len(ready) > 0 && len(result.Waiting) < count; {
			t := ready[0]
			reason, width := s.reason(t, held)
			blocked := s.blockers(t, held, reason)
			for _, sibling := range ready[:min(width, count-len(result.Waiting))] {
				w := sibling.work(now, "", reason)
				w.Blocked = blocked
				result.Waiting = append(result.Waiting, w)
			}
			ready = ready[width:]
		}
	}
	s.mu.Unlock()

	result.sortInventory()
	slices.SortFunc(result.Waiting, compareWork)
	return result
}
