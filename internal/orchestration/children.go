package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"time"

	"github.com/grafana/sobek"

	"nebula/internal/engine"
)

// The store commits the launch with the parent's dispatch and the result
// with the child's terminal event. Reading a result does not consume it.
type childStore interface {
	engine.History
	ChildResults(context.Context, string) ([]engine.Result, error)
	DueBranches(context.Context, string, int64) ([]engine.ID, error)
	RequestCancel(context.Context, string, int64) (bool, error)
}

type childRecorder interface {
	ChildStore() engine.History
	RecordChild(context.Context, *engine.Run) (context.Context, func() error)
}

// A child can narrow the inherited launch budget. Keep these optional limits
// alongside target and args in the private, replay-checked request.
type childSettings struct {
	Target          int
	Jobs, TimeoutMs positiveLimit
}

func (l portableLimits) child(input json.RawMessage, request *childSettings) (portableLimits, error) {
	if err := json.Unmarshal(input, request); err != nil || request.Jobs > MaxJobs {
		return portableLimits{}, errors.New("invalid child pipeline limits")
	}
	if jobs := int(request.Jobs); jobs > 0 && (l.jobs == 0 || jobs < l.jobs) {
		l.jobs = jobs
	}
	if timeout := time.Duration(request.TimeoutMs) * time.Millisecond; timeout > 0 && (l.timeout == 0 || timeout < l.timeout) {
		l.timeout = timeout
	}
	return l, nil
}

func (s Snapshot) Child(input json.RawMessage) (Snapshot, error) {
	var request childSettings
	limits, err := (portableLimits{s.Jobs, s.Timeout}).child(input, &request)
	if err != nil {
		return Snapshot{}, err
	}
	s.Input, s.Queue, s.Priority = string(input), "", ""
	if s.childPolicies != nil {
		if request.Target < 1 || request.Target > len(s.childPolicies) {
			return Snapshot{}, errors.New("invalid child pipeline target")
		}
		policy := s.childPolicies[request.Target-1]
		s.Queue, s.Priority = policy.Queue, policy.Priority
	}
	s.Jobs, s.Timeout = limits.jobs, limits.timeout
	s.ChildDepth++
	return s, nil
}

type childPolicy struct{ Queue, Priority string }

// InspectChildren reads the same one-based declaration table as childEntry.
// The command input and executable bundle are replay-pinned: adding fields
// to either would invalidate existing journals. Inspect the verified module
// once per batch in a hook-free VM, without invoking any pipeline or group.
func (s *Snapshot) InspectChildren(ctx context.Context, p *Program) error {
	if p.childDeclarations == "" {
		return errors.New("missing child pipeline declarations")
	}
	const inspect = `
		JSON.stringify(__nebulaEntries.map(fn => {
			const {queue, priority} = Object.getOwnPropertyDescriptor(fn, "__nebulaMetadata").value;
			return {queue, priority};
		}))
	}`
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	vm, unhandled, stop := newVM(ctx)
	defer stop()
	value, err := vm.RunScript(p.modules.entry, p.childDeclarations+inspect)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	data, ok := value.(sobek.String)
	if err != nil || len(unhandled) != 0 || !ok || data.Length() > 1<<20 || json.Unmarshal([]byte(data.String()), &s.childPolicies) != nil {
		return errors.New("invalid or oversized child pipeline metadata")
	}
	return nil
}

// A standalone tree shares the compiled bundle and host grants. Each node
// gets its own VM, journal, monitor and set of invocation IDs.
type localTree struct {
	program *Program
	limits  portableLimits
	profile engine.Run
	store   childStore
	record  childRecorder
	forks   chan struct{}
}

func (p *Program) execute(ctx context.Context, input json.RawMessage, run engine.Run, limits portableLimits, first *boundVM) (json.RawMessage, error) {
	// Most programs need no supervisor. The coordinator always supplies its
	// own callback and owns admission, execution and recovery of its runs.
	if !p.children || run.Children != nil {
		return p.executeVM(ctx, input, run, limits, first)
	}
	jobs := run.Parallelism
	if jobs <= 0 {
		jobs = max(2, runtime.GOMAXPROCS(0))
	}
	run.Parallelism = jobs
	if err := run.UseLocalScheduler(); err != nil {
		return nil, err
	}
	tree := localTree{program: p, limits: limits, profile: run, forks: make(chan struct{}, jobs-1)}
	// A cached prefix only belongs to the first replay of this exact run.
	if h, ok := tree.profile.History.(*wakeHistory); ok {
		tree.profile.History = h.History
	}
	if r, ok := tree.profile.History.(childRecorder); ok {
		tree.record, tree.profile.History = r, r.ChildStore()
	}
	tree.store, _ = tree.profile.History.(childStore)
	return tree.execute(ctx, input, run, first)
}

type childOutcome struct {
	result engine.Result // named children deliver payloads through the store
	wait   *engine.WaitingError
	err    error // supervisor or journal failure, never a JS rejection
}

// Only the parent's owner mutates this queue. A child sends one notification
// after its VM and monitor have stopped, including when it suspended.
type localChildren struct {
	tree    *localTree
	id      string
	depth   int
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan childOutcome
	ready   chan struct{}
	seen    map[engine.ID]int64 // zero while queued/active, otherwise the subtree's earliest wake
	queue   []engine.ChildRequest
	active  int
	wakeAt  int64
	checked int64
	err     error
}

func (t *localTree) execute(ctx context.Context, input json.RawMessage, run engine.Run, first *boundVM) (output json.RawMessage, err error) {
	children := localChildren{tree: t, id: run.ID, depth: run.ChildDepth, wakeAt: engine.ChildWake}
	children.ready = make(chan struct{}, 1)
	run.Children, run.ChildrenReady = children.poll, children.ready
	defer func() {
		children.stop()
		// During a child-only wait the engine has already released the VM.
		// Cancel the owned tree once, even if the interrupt arrived between
		// segments. Pure replay never starts a supervisor or acquires this right.
		if ctx.Err() != nil && children.done != nil && t.store != nil && run.ID == t.profile.ID {
			commit, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_, failure := t.store.RequestCancel(commit, run.ID, 0)
			err = errors.Join(err, failure)
		}
	}()
	for {
		output, err = t.program.executeVM(ctx, input, run, t.limits, first)
		first = nil
		var wait *engine.WaitingError
		if children.err != nil {
			return nil, children.err
		}
		if !errors.As(err, &wait) || children.done == nil {
			return output, err
		}
		// A named parent has committed its wait and released the VM. Replay
		// only on a wake. A suspended subtree needs no resident VM.
		if err := children.await(wait); err != nil {
			return nil, err
		}
		run.Resume, run.ExpectedVersion = true, 0
	}
}

// A slow child must not prevent a timer or signal in its parent from
// releasing another branch. No polling is needed for child-only waits.
func (c *localChildren) await(wait *engine.WaitingError) error {
	var poll <-chan time.Time
	var alarm <-chan time.Time
	deadline := engine.ChildWake
	for c.active != 0 {
		// A suspended sibling may have an earlier timer than the parent.
		if next := min(wait.WakeAt, c.wakeAt); next < deadline {
			deadline = next
			alarm = time.After(time.Until(time.UnixMicro(next)))
			if poll == nil && c.tree.program.events {
				tick := time.NewTicker(100 * time.Millisecond)
				defer tick.Stop()
				poll = tick.C
			}
		}
		select {
		case <-c.ctx.Done():
			return c.ctx.Err()
		case <-alarm:
			return nil
		case now := <-poll:
			ready, err := c.refresh(now.UnixMicro())
			if err != nil || ready {
				return err
			}
		case outcome := <-c.done:
			c.finished(outcome)
			if outcome.wait == nil {
				return outcome.err
			}
			c.start()
		}
	}
	if c.wakeAt < wait.WakeAt {
		return &engine.WaitingError{WakeAt: c.wakeAt, Reason: engine.WaitReasonChild}
	}
	return wait
}

func (c *localChildren) refresh(now int64) (bool, error) {
	c.checked = now
	due, err := c.tree.store.DueBranches(c.ctx, c.id, now)
	ready := false
	for _, id := range due {
		if id == 0 || c.seen[id] != 0 {
			delete(c.seen, id)
			ready = true
		}
	}
	return ready, err
}

func (c *localChildren) poll(ctx context.Context, pending []engine.ChildRequest) ([]engine.Result, error) {
	// A callback error with physical work in flight is a terminal scheduler
	// rejection. Surface infrastructure failures outside the parent journal
	// after that work has drained, leaving the interrupted tree recoverable.
	if c.err != nil {
		return nil, nil
	}
	if c.done == nil {
		if c.id != "" && c.tree.store == nil {
			return nil, errors.New("history does not support child runs")
		}
		c.ctx, c.cancel = context.WithCancel(ctx)
		c.done = make(chan childOutcome, 1)
		c.seen = make(map[engine.ID]int64)
	}
	var results []engine.Result
drain:
	for c.active != 0 {
		select {
		case outcome := <-c.done:
			c.finished(outcome)
			if outcome.err != nil {
				c.err = outcome.err
				return nil, nil
			}
			if c.id == "" {
				results = append(results, outcome.result)
			}
		default:
			break drain
		}
	}
	if c.id != "" {
		ready, err := c.tree.store.ChildResults(ctx, c.id)
		if err != nil {
			c.err = err
			return nil, nil
		}
		if len(ready) != 0 {
			return ready, nil
		}
	}
	// Replay reconstructs and checks the private input against the original
	// dispatch. Retain the request by value, not the engine's working slice.
	now := time.Now().UnixMicro()
	if c.wakeAt < engine.ChildWake && c.tree.program.events && now-c.checked >= 100_000 {
		if _, err := c.refresh(now); err != nil {
			c.err = err
			return nil, nil
		}
	}
	c.wakeAt = engine.ChildWake
	for _, request := range pending {
		at, seen := c.seen[request.Invocation]
		if !seen || at != 0 && at <= now {
			c.seen[request.Invocation] = 0
			c.queue = append(c.queue, request)
		} else if at != 0 {
			c.wakeAt = min(c.wakeAt, at)
		}
	}
	c.start()
	return results, nil
}

func (c *localChildren) start() {
	for len(c.queue) != 0 && c.ctx.Err() == nil {
		// The first child can always descend, even at --jobs 1. Only a
		// parallel branch consumes a fork, shared across the entire tree.
		if c.active != 0 {
			select {
			case c.tree.forks <- struct{}{}:
			default:
				return
			}
		}
		request := c.queue[0]
		c.queue[0] = engine.ChildRequest{}
		c.queue = c.queue[1:]
		c.active++
		go func() {
			c.done <- c.tree.child(c.ctx, c.depth+1, request)
			// Publish before notifying. The engine can be waiting on a
			// worker or a timer, or the supervisor can already be draining.
			select {
			case c.ready <- struct{}{}:
			default:
			}
		}()
	}
}

func (c *localChildren) finished(outcome childOutcome) {
	c.active--
	if c.active != 0 {
		<-c.tree.forks
	}
	if outcome.wait != nil {
		c.seen[outcome.result.Invocation] = outcome.wait.WakeAt
		c.wakeAt = min(c.wakeAt, outcome.wait.WakeAt)
	}
}

func (c *localChildren) stop() {
	if c.cancel != nil {
		c.cancel()
		for range c.active {
			c.finished(<-c.done)
		}
	}
}

func (t *localTree) child(ctx context.Context, depth int, request engine.ChildRequest) childOutcome {
	limits, err := t.limits.child(request.Input, &childSettings{})
	if err != nil {
		return childOutcome{err: err}
	}
	exec := ctx
	if limits != t.limits {
		// Preserve the shared scheduler and fork budget across all branches.
		branch := *t
		if limits.jobs != 0 {
			branch.profile.Parallelism = min(branch.profile.Parallelism, limits.jobs)
		}
		if limits.timeout != t.limits.timeout {
			var cancel context.CancelFunc
			exec, cancel = context.WithTimeout(ctx, limits.timeout)
			defer cancel()
		}
		if t.limits.timeout != 0 {
			branch.limits = limits
		}
		t = &branch
	}
	run := t.profile
	run.Rerun = nil
	run.ChildDepth, run.ExpectedVersion = depth, 0
	run.ApplyPolicy, run.Observe, run.StartData, run.ResumeData = nil, nil, nil, nil
	if t.store == nil {
		output, err := t.execute(exec, request.Input, run, nil)
		result := engine.Result{Invocation: request.Invocation, Output: output}
		if err != nil {
			result.Error = err.Error()
		}
		return childOutcome{result: result}
	}
	run.ID = request.ID
	if owner, ok := t.store.(interface{ Claim(string) (func(), error) }); ok {
		release, err := owner.Claim(run.ID)
		if err != nil {
			return childOutcome{err: err}
		}
		defer release()
	}
	events, err := t.store.Load(ctx, run.ID)
	if err != nil {
		return childOutcome{err: err}
	}
	var flush func() error
	if t.record != nil {
		exec, flush = t.record.RecordChild(exec, &run)
	}
	run.Resume = len(events) != 0
	if run.Resume {
		usePrefix(&run, events)
	}
	_, err = t.execute(exec, request.Input, run, nil)
	if flush != nil {
		if failure := flush(); failure != nil {
			return childOutcome{err: errors.Join(err, failure)}
		}
	}
	var wait *engine.WaitingError
	if err == nil || errors.As(err, &wait) {
		return childOutcome{result: engine.Result{Invocation: request.Invocation}, wait: wait}
	}
	// Only a committed terminal decision is a catchable child failure.
	// In particular, never turn an interrupted dispatch into a JS error.
	events, loadErr := t.store.Load(ctx, run.ID)
	if loadErr == nil && len(events) != 0 {
		switch events[len(events)-1].Kind {
		case engine.Finished, engine.Canceled:
			return childOutcome{}
		}
	}
	return childOutcome{err: errors.Join(err, loadErr)}
}
