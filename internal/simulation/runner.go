package simulation

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"

	"nebula/internal/scheduler"
)

const (
	defaultAttemptLimit = 2_000_000
	// Each live dynamic run can own an entire JavaScript heap, even if its
	// first command never finds an eligible agent.
	maxLiveFlows = 256
)

// Simulate runs a prepared workload in relative microseconds. The only owner
// of scheduler sessions, leases, flows and the event calendar is this caller.
func Simulate(ctx context.Context, w *Workload, opt Options) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if w == nil || w.Version != Version || w.DurationUs <= 0 || w.DurationUs > maxWindowUs {
		return Result{}, errors.New("invalid simulation workload version or duration")
	}
	if opt.MaxAttempts == 0 {
		opt.MaxAttempts = defaultAttemptLimit
	}
	if opt.MaxAttempts < 0 || opt.MaxItems < 0 || opt.TraceLimit < 0 {
		return Result{}, errors.New("simulation limits must be nonnegative")
	}
	s := &simulator{
		w: w, ctx: ctx, opt: opt,
		random: rand.New(rand.NewPCG(uint64(opt.Seed), 0)),
		fleet:  FleetChange{Agents: w.Agents, Config: w.Config, Drained: w.Drained, Paused: w.Paused},
		faults: make([]bool, len(opt.Faults)),
		agents: make(map[string]*simAgent), live: make(map[*scheduler.Session]*simRun),
		steps: make(map[string]*StepStats), pipelines: make(map[string]*pipelineResults),
	}
	s.result.Waiting = make(map[string]int64)
	cfg := w.Config
	cfg.Now = s.clock
	s.driver = scheduler.NewDriver(cfg)
	if err := s.syncFleet(); err != nil {
		return Result{}, err
	}
	// Sessions use Background so context cancellation never spawns racing
	// scheduler callbacks. This isolated scheduler dies with the simulator;
	// flows can own external VM state and must also close at early exits.
	if opt.Flow != nil {
		defer func() {
			for _, r := range s.live {
				r.closeFlow()
			}
		}()
	}
	if err := s.run(); err != nil {
		return Result{}, err
	}
	return s.report()
}

type simulator struct {
	ctx                   context.Context
	w                     *Workload
	opt                   Options
	result                Result
	driver                *scheduler.Driver
	now, seq, executionUs int64
	events                calendar
	random                *rand.Rand

	fleet    FleetChange
	agents   map[string]*simAgent
	roster   []*simAgent
	faults   []bool
	down     bool
	receipts []*command
	commits  []*simRun
	recovery recoveryWindow

	live              map[*scheduler.Session]*simRun
	staged            []*simRun
	requests          []scheduler.Request
	order             []int
	issued, submitted int
	running, queued   int
	blocked           scheduler.BlockedStats

	steps     map[string]*StepStats
	pipelines map[string]*pipelineResults
	elapsed   []int64
}

type simRun struct {
	*Run
	number     int
	key        string
	session    *scheduler.Session
	flow       Flow
	terminal   string
	closed     bool
	expiredAt  int64 // batch withdrawals at a shared queue deadline
	pipeline   *pipelineResults
	nodes      []simNode
	remaining  int
	batch      []int
	workspaces map[int]*workspace
	best       chain
}

type simNode struct {
	*Step
	stats                             *StepStats
	next                              []int
	unmet                             int
	skipped, done, queued             bool
	queuedAt                          int64
	expiry                            *alarm
	attempts, preemptions, recoveries int
	current                           *command
	workspace                         *workspace
	path                              chain
	execution                         int64
}

type workspace struct {
	run                   *simRun
	pin                   scheduler.Affinity
	agent                 *simAgent
	remaining, busy, slot int
}

func (s *simulator) arrive(i int) error {
	if s.opt.Flow != nil && len(s.live) >= maxLiveFlows {
		return fmt.Errorf("more than %d simultaneous dynamic flows; lower arrival frequency or use trace replay", maxLiveFlows)
	}
	spec := &s.w.Runs[i]
	r := &simRun{Run: spec, number: i + 1, key: strconv.Itoa(i + 1)}
	if err := s.driver.BeginScoped(r.key, r.Policy, r.Scope); err != nil {
		return err
	}
	var err error
	jobs := r.Parallelism
	if s.opt.Flow != nil {
		r.flow, err = s.opt.Flow(s.ctx, *spec)
		if err != nil {
			return err
		}
		if r.flow == nil {
			return errors.New("flow factory returned nil")
		}
		if limits, ok := r.flow.(interface{ Jobs() int }); ok && jobs == 0 {
			jobs = limits.Jobs()
		}
	}
	r.session, err = s.driver.Open(context.Background(), r.key, jobs)
	if err != nil {
		r.closeFlow()
		return err
	}
	s.live[r.session] = r
	s.result.Arrivals++
	r.pipeline = s.pipelines[r.Pipeline]
	if r.pipeline == nil {
		r.pipeline = &pipelineResults{PipelineStats: PipelineStats{Pipeline: r.Pipeline}}
		s.pipelines[r.Pipeline] = r.pipeline
	}
	r.pipeline.Arrivals++
	s.record("arrival", r, 0, "", "")
	if r.flow != nil {
		return s.resume(r, 0, Outcome{})
	}
	r.terminal = cmp.Or(spec.Outcome, "passed")
	return s.issue(r, spec.Steps, 0)
}

func (r *simRun) closeFlow() {
	if r.flow != nil {
		r.flow.Close()
		r.flow = nil
	}
}

func (s *simulator) resume(r *simRun, id int, outcome Outcome) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	issued, terminal, err := r.flow.Advance(id, outcome)
	if err != nil {
		return err
	}
	r.terminal = terminal
	return s.issue(r, issued, id)
}

// Resolve forward references within a turn before admitting any work. For a
// dynamic flow a completion also establishes a control dependency: no issued
// step could be ready before the turn that created it.
func (s *simulator) issue(r *simRun, steps []Step, parent int) error {
	limit := s.opt.itemLimit()
	if len(steps) > limit-s.issued {
		return errors.New("simulation step limit exceeded")
	}
	s.issued += len(steps)
	base := len(r.nodes)
	r.nodes = slices.Grow(r.nodes, len(steps))
	r.remaining += len(steps)
	hasEdges := false
	for i := range steps {
		if i%1024 == 0 {
			if err := s.ctx.Err(); err != nil {
				return err
			}
		}
		spec := &steps[i]
		// Live flows can issue dependencies that were absent at preparation.
		if spec.Options != nil {
			s.issued += len(spec.Options.Bindings)
			if s.issued > limit {
				return errExpansion
			}
		}
		if spec.DelayUs < 0 || spec.DelayUs > maxWindowUs || !validTiming(spec.DurationUs, spec.TransferUs) || !spec.validRetry() {
			return fmt.Errorf("invalid timing or retry for step %q", spec.Name)
		}
		n := simNode{Step: spec}
		hasEdges = hasEdges || len(n.After) != 0
		if parent != 0 {
			n.path = r.nodes[parent-1].path
		}
		if !n.Wait {
			n.stats = s.steps[n.Name]
			if n.stats == nil {
				n.stats = &StepStats{Name: n.Name}
				s.steps[n.Name] = n.stats
			}
			if n.Workspace != 0 {
				if r.workspaces == nil {
					r.workspaces = make(map[int]*workspace)
				}
				if r.workspaces[n.Workspace] == nil {
					r.workspaces[n.Workspace] = &workspace{run: r}
				}
				n.workspace = r.workspaces[n.Workspace]
				n.workspace.remaining++
			}
		}
		r.nodes = append(r.nodes, n)
	}
	if hasEdges {
		if err := s.link(r, base); err != nil {
			return err
		}
	}
	for i := base; i < len(r.nodes); i++ {
		if r.nodes[i].unmet == 0 {
			if err := s.release(r, i+1); err != nil {
				return err
			}
		}
	}
	return s.drained(r)
}

func (s *simulator) link(r *simRun, base int) error {
	s.order = s.order[:0]
	for id := base + 1; id <= len(r.nodes); id++ {
		n := &r.nodes[id-1]
		for _, dep := range n.After {
			if dep <= 0 || dep > len(r.nodes) {
				return fmt.Errorf("step %d: invalid dependency %d", id, dep)
			}
			p := &r.nodes[dep-1]
			if p.done {
				n.path = n.path.longer(p.path)
				continue
			}
			p.next = append(p.next, id)
			if dep > base {
				n.unmet++
			}
		}
		if n.unmet == 0 {
			s.order = append(s.order, id)
		}
	}
	// Kahn's algorithm only visits this turn. Older nodes cannot refer to
	// future turns, so an edge to an earlier turn cannot introduce a cycle.
	for i := 0; i < len(s.order); i++ {
		for _, id := range r.nodes[s.order[i]-1].next {
			n := &r.nodes[id-1]
			n.unmet--
			if n.unmet == 0 {
				s.order = append(s.order, id)
			}
		}
	}
	if len(s.order) != len(r.nodes)-base {
		return errors.New("cyclic step dependencies")
	}
	for i := base; i < len(r.nodes); i++ {
		n := &r.nodes[i]
		for _, dep := range n.After {
			if !r.nodes[dep-1].done {
				n.unmet++
			}
		}
	}
	return nil
}

func (s *simulator) release(r *simRun, id int) error {
	n := &r.nodes[id-1]
	if n.Wait {
		s.schedule(&alarm{at: s.now + n.DelayUs + n.DurationUs, kind: waitDone, run: r, id: id})
		s.record("wait", r, id, "", "")
		return nil
	}
	if n.DelayUs > 0 {
		s.schedule(&alarm{at: s.now + n.DelayUs, kind: ready, run: r, id: id})
		return nil
	}
	return s.activate(r, id)
}

func (s *simulator) activate(r *simRun, id int) error {
	if s.submitted >= s.opt.MaxAttempts {
		return fmt.Errorf("simulation attempt limit %d exceeded", s.opt.MaxAttempts)
	}
	s.submitted++
	n := &r.nodes[id-1]
	if ws := n.workspace; ws != nil {
		// The production engine rejects overlapping handlers in one scope.
		if ws.busy != 0 && ws.busy != id {
			return fmt.Errorf("overlapping operations in workspace %d", n.Workspace)
		}
		ws.busy = id
	}
	n.queued, n.queuedAt = true, s.now
	if at := n.Options.QueueDeadline(s.now); at > 0 && at <= s.w.DurationUs {
		n.expiry = &alarm{at: at, run: r, kind: queueExpiry, id: id}
		s.schedule(n.expiry)
	}
	s.queued++
	if len(r.batch) == 0 {
		s.staged = append(s.staged, r)
	}
	r.batch = append(r.batch, id)
	s.record("queued", r, id, "", "")
	return nil
}

func (s *simulator) submit(r *simRun) error {
	// Limit scratch space even for a million-way fan-out. A configured
	// ready limit instead requires validating the complete turn atomically.
	width := 4096
	if s.fleet.Config.MaxReady > 0 {
		width = len(r.batch)
	}
	for batch := range slices.Chunk(r.batch, width) {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		s.requests = slices.Grow(s.requests[:0], len(batch))
		for _, id := range batch {
			n := &r.nodes[id-1]
			req := scheduler.Request{Invocation: id, Handler: cmp.Or(n.Handler, n.Name), Attempt: n.attempts + 1, Preemptions: n.preemptions}
			if n.Options != nil {
				req.Options = *n.Options
			}
			if n.workspace != nil {
				req.Affinity = n.workspace.pin
			}
			s.requests = append(s.requests, req)
		}
		if err := r.session.Submit(s.requests); err != nil {
			if errors.Is(err, scheduler.ErrQueueFull) || errors.Is(err, scheduler.ErrAccess) {
				s.abort(r, "failed", err.Error())
				return nil
			}
			return fmt.Errorf("run %d: %w", r.number, err)
		}
	}
	r.batch = r.batch[:0]
	return nil
}

func (s *simulator) dispatch() error {
	for {
		for _, r := range s.staged {
			if !r.closed {
				if err := s.submit(r); err != nil {
					return err
				}
			}
		}
		clear(s.staged)
		s.staged = s.staged[:0]
		if s.down || s.now == s.w.DurationUs {
			return nil
		}
		grants, blocked := s.driver.Dispatch()
		s.blocked = blocked
		for _, l := range grants {
			if err := s.ctx.Err(); err != nil {
				return err
			}
			s.start(s.live[l.Session()], l)
		}
		l := s.driver.TakeInterruption()
		if l == nil {
			return nil
		}
		n := &s.live[l.Session()].nodes[l.Invocation-1]
		if err := s.stop(n.current, "preempted"); err != nil {
			return err
		}
	}
}

// Settle delivers exactly one final result. Recorded failures may have been
// caught; only a new failure blocks a static dependency. Flow decides this
// itself and can issue fallback work or settle before a sibling drains.
func (s *simulator) settle(r *simRun, id int, outcome Outcome, failed bool) error {
	n := &r.nodes[id-1]
	n.done = true
	r.remaining--
	n.leaveWorkspace()
	if n.execution > 0 {
		n.path = chain{total: n.path.total + n.execution, tail: id, previous: n.path.tail}
		r.best = r.best.longer(n.path)
	}
	if failed && r.flow == nil {
		r.terminal = "failed"
	}
	// Iteratively propagate blocked dependencies, including very deep DAGs.
	s.order = append(s.order[:0], id)
	for i := 0; i < len(s.order); i++ {
		p := &r.nodes[s.order[i]-1]
		for _, child := range p.next {
			c := &r.nodes[child-1]
			c.path = c.path.longer(p.path)
			c.skipped = c.skipped || p.skipped || failed
			c.unmet--
			if c.unmet != 0 {
				continue
			}
			if c.skipped {
				c.done = true
				c.leaveWorkspace()
				r.remaining--
				s.order = append(s.order, child)
			} else if err := s.release(r, child); err != nil {
				return err
			}
		}
	}
	if r.flow != nil && r.terminal == "" {
		return s.resume(r, id, outcome)
	}
	return s.drained(r)
}

func (s *simulator) drained(r *simRun) error {
	if r.remaining > 0 {
		return nil
	}
	if r.terminal == "" {
		return errors.New("flow stalled without pending work or a terminal status")
	}
	if r.TailUs > 0 {
		s.schedule(&alarm{at: s.now + r.TailUs, kind: tailDone, run: r})
	} else {
		s.finish(r)
	}
	return nil
}

func (s *simulator) abort(r *simRun, status, reason string) {
	r.terminal = status
	s.record("aborted", r, 0, "", reason)
	for i := range r.nodes {
		n := &r.nodes[i]
		if n.queued {
			s.dequeue(n)
		}
		if c := n.current; c != nil {
			if !c.stopped {
				s.halt(c)
			}
			s.result.WastedUs += c.spent
			c.release()
		}
	}
	s.finish(r)
}

func (s *simulator) finish(r *simRun) {
	r.closed = true
	r.closeFlow()
	for _, ws := range r.workspaces {
		ws.release()
	}
	s.driver.End(r.key)
	delete(s.live, r.session)
	if s.down {
		s.commits = append(s.commits, r)
		return
	}
	s.completeRun(r)
}
