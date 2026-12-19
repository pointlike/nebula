package scheduler

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

// All state transitions, including reservations and their notifications,
// happen under one mutex. No user code or I/O runs with the mutex held.
type Scheduler struct {
	clock              func() time.Time
	driver             *Driver
	preemptForCritical bool
	mu                 sync.Mutex
	queues             map[string]*queue
	runs               map[string]*run
	others             heads
	agents             map[string]*runner
	fleet              []*runner // ordered by ID
	inventoryAt        int64     // last topology change, only while recording
	groups             map[string]*group
	active             map[*Lease]struct{}
	maxReady, waiting  int
	sequence, grants   uint64
	virtual            float64
	protect            *ticket
	batches            readyBatches
	blocked            BlockedStats
	decisionDuration   DurationHistogram
}

type runner struct {
	Agent
	used        Resources
	active      int
	hardDrain   bool
	maintenance bool
	pins        int
	pinWaiters  int // queued operations with a workspace hold
	heldDisk    int64
	recent      map[string]struct{}
	order       []string
}

func (a *runner) draining() bool { return a.hardDrain || a.maintenance }

type queue struct {
	Queue
	heads               heads
	name                string
	paused              bool
	activeRuns, waiting int
	pass                float64
	last                uint64
}

type run struct {
	id       string
	queue    *queue
	scope    *agentScope
	priority int
	last     uint64
	active   int
	session  *Session
	started  bool
}

type group struct {
	limit, active, refs int
}

var priorities = [...]string{"idle", "low", "normal", "high", "critical"}

func New(config Config) *Scheduler {
	s := &Scheduler{
		clock:  config.Now,
		queues: make(map[string]*queue), runs: make(map[string]*run), agents: make(map[string]*runner),
		groups: make(map[string]*group), active: make(map[*Lease]struct{}),
	}
	s.reconfigure(config)
	return s
}

// Reconfigure updates placement policy in one pass. Queues are never replaced:
// runs, ready heaps and outstanding leases all refer to the same queue, including
// after admission to it closes. Pauses and the scheduler clock are independent.
// Returns whether the effective policy changed.
func (s *Scheduler) Reconfigure(config Config) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.reconfigure(config) {
		return false
	}
	s.inventoryChanged()
	s.schedule()
	return true
}

func (s *Scheduler) reconfigure(config Config) bool {
	changed := s.maxReady != config.MaxReady || s.preemptForCritical != config.PreemptForCritical
	s.maxReady, s.preemptForCritical = config.MaxReady, config.PreemptForCritical
	for name, policy := range config.Queues {
		policy.Weight = max(1, policy.Weight)
		if q := s.queues[name]; q == nil {
			s.queues[name] = &queue{name: name, Queue: policy}
			changed = true
		} else if q.Queue != policy {
			q.Queue = policy
			changed = true
		}
	}
	if s.queues["default"] == nil {
		s.queues["default"] = &queue{name: "default", Queue: Queue{Weight: 1}}
	}
	return changed
}

func (s *Scheduler) now() time.Time {
	if s.clock != nil {
		return s.clock()
	}
	return time.Now()
}

func (s *Scheduler) Register(agent Agent) error {
	return s.RegisterDrained(agent, false)
}

func (s *Scheduler) RegisterDrained(agent Agent, drained bool) error {
	if err := agent.Normalize(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.agents[agent.ID] != nil {
		return fmt.Errorf("agent %q already registered", agent.ID)
	}
	a := &runner{Agent: agent.clone(), hardDrain: drained}
	s.agents[agent.ID] = a
	i, _ := slices.BinarySearchFunc(s.fleet, a.ID, func(r *runner, id string) int { return cmp.Compare(r.ID, id) })
	s.fleet = slices.Insert(s.fleet, i, a)
	s.inventoryChanged()
	s.schedule()
	return nil
}

// A lease points to this registration, never to a future agent reusing
// its name. A disconnect cannot release another agent's capacity.
func (s *Scheduler) Remove(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.agents[id]
	if a == nil {
		return
	}
	delete(s.agents, id)
	i := slices.Index(s.fleet, a)
	s.fleet = slices.Delete(s.fleet, i, i+1)
	s.inventoryChanged()
	for _, r := range s.runs {
		if r.session == nil {
			continue
		}
		for _, t := range r.session.ready {
			if t.Affinity.runner == a {
				r.session.closeLocked(fmt.Errorf("workspace agent %q disconnected", id))
				break
			}
		}
	}
	s.schedule()
}

// Drain blocks all placements, including continuations of pinned workspaces.
func (s *Scheduler) Drain(id string, drain bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.agents[id]
	if a == nil {
		return fmt.Errorf("unknown agent %q", id)
	}
	if a.hardDrain != drain {
		a.hardDrain = drain
		s.inventoryChanged()
	}
	s.schedule()
	return nil
}

// Maintenance stops new placements on this registration while letting
// existing workspaces finish. It never overrides a hard drain.
func (s *Scheduler) Maintenance(id string, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.agents[id]
	if a == nil {
		return fmt.Errorf("unknown agent %q", id)
	}
	if a.maintenance != on {
		a.maintenance = on
		s.inventoryChanged()
		s.schedule()
	}
	return nil
}

// Gate is the coordinator's effective placement policy for one agent.
type Gate struct {
	ID                string
	Hard, Maintenance bool
}

// ApplyGates publishes a whole batch before dispatching. In particular,
// undraining a pool must not send its entire backlog to the first agent.
// The coordinator restores offline agents' gates when they register.
func (s *Scheduler) ApplyGates(gates []Gate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for _, g := range gates {
		a := s.agents[g.ID]
		if a != nil && (a.hardDrain != g.Hard || a.maintenance != g.Maintenance) {
			a.hardDrain, a.maintenance = g.Hard, g.Maintenance
			changed = true
		}
	}
	if changed {
		s.inventoryChanged()
		s.schedule()
	}
}

func (s *Scheduler) Pause(name string, paused bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := s.queues[name]
	if q == nil {
		return fmt.Errorf("unknown queue %q", name)
	}
	if q.paused != paused {
		q.paused = paused
		s.inventoryChanged()
	}
	s.schedule()
	return nil
}

func (s *Scheduler) Begin(id string, policy Policy) error {
	return s.BeginScoped(id, policy, nil)
}

// BeginScoped registers a run with a snapshot of its execution scope.
func (s *Scheduler) BeginScoped(id string, policy Policy, scope *Scope) error {
	r := &run{id: id, scope: scope.snapshot()}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runs[id] != nil {
		return fmt.Errorf("run %q already registered", id)
	}
	if err := s.configure(r, policy); err != nil {
		return err
	}
	s.runs[id] = r
	return nil
}

// Configure supplies root defaults after evaluating the module but before
// the first ready request. Never replace an active scheduling session.
func (s *Scheduler) Configure(id string, policy Policy) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.runs[id]
	if r == nil || r.session != nil || r.active != 0 {
		return fmt.Errorf("run %q cannot change queue", id)
	}
	return s.configure(r, policy)
}

func (s *Scheduler) configure(r *run, policy Policy) error {
	q := s.queues[cmp.Or(policy.Queue, "default")]
	if q == nil {
		return fmt.Errorf("unknown queue %q", policy.Queue)
	}
	p := slices.Index(priorities[:], cmp.Or(policy.Priority, "normal"))
	if p < 0 {
		return fmt.Errorf("unknown priority %q", policy.Priority)
	}
	r.queue, r.priority = q, p
	return nil
}

func (s *Scheduler) SetPriority(id, priority string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.runs[id]
	if r == nil {
		return fmt.Errorf("unknown run %q", id)
	}
	p := slices.Index(priorities[:], priority)
	if p < 0 {
		return fmt.Errorf("unknown priority %q", priority)
	}
	r.priority = p
	if r.session != nil {
		r.session.indexReady()
	}
	s.schedule()
	return nil
}

func (s *Scheduler) End(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.runs[id]; r != nil {
		if r.session != nil {
			r.session.closeLocked(errors.New("run ended"))
		}
		delete(s.runs, id)
		s.schedule()
	}
}
