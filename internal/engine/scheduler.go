package engine

import (
	"container/heap"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"nebula/internal/scheduler"
)

// The owner is the only writer to the trace, deadline queues and VM.
// Workers see just the ready physical attempts.
type execution struct {
	*journal
	run         Run
	pool        *workers
	localID     string // scheduler session only; anonymous handlers stay anonymous
	pending     map[ID]Command
	recovered   []Command
	positions   map[ID]int
	retries     map[ID]Command // only opt-in commands, reconstructed by replay
	children    []ChildRequest // original commands, reconstructed by replay
	pollAt      int64
	queueTimers timers // only explicitly limited ready attempts; one owner alarm

	checkedBindings bool // validate the run's catalog once, on first live use
}

// Filter by command position, not by result order. On replay all evidence
// comes from the current journal, including the inherited input hashes.
func (s *execution) physicalCommands(commands []Command, e *Event) ([]Command, error) {
	if len(e.Reused) > len(commands) || len(e.Reused) != len(e.Results) {
		return nil, ErrDiverged
	}
	work := make([]Command, 0, len(commands)-len(e.Reused))
	start := 0
	for i, u := range e.Reused {
		if u.Position < start || u.Position >= len(commands) {
			return nil, ErrDiverged
		}
		if s.replaying() && (len(e.Results[i].Output) == 0 || !sameAttempt(u.Attempt, s.attempt(commands[u.Position], 1))) {
			return nil, ErrDiverged
		}
		work = append(work, commands[start:u.Position]...)
		start = u.Position + 1
	}
	return append(work, commands[start:]...), nil
}

func (s *execution) dispatch(ctx context.Context, commands []Command, event *Event) ([]Command, error) {
	// An unnamed run can apply dispatches directly, without allocating a
	// journal batch for every turn. Both paths use the same trace checks.
	event.Kind = Dispatched
	// Leave the common steps-only slice intact.
	if waits := event.waitCount(); waits != 0 {
		steps := make([]Command, 0, len(commands)-waits)
		for _, cmd := range commands {
			if !invocation(s.trace.Nodes, event.Invocations, cmd.ID).isWait() {
				steps = append(steps, cmd)
			}
		}
		commands = steps
		if len(event.Children) != 0 {
			s.children = append(s.children, event.Children...)
			s.pollAt = 0
		}
	}
	replay := s.replaying()
	if replay && s.past[s.version].Kind == Ready {
		past := &s.past[s.version]
		event.Kind, event.Reused, event.Results = Ready, past.Reused, past.Results
	}
	if len(event.Reused) != 0 {
		// Keep the physical remainder ready across a crash. This checkpoint
		// delivers inherited results but grants no permission to execute.
		event.Kind = Ready
		var err error
		commands, err = s.physicalCommands(commands, event)
		if err != nil {
			return nil, err
		}
	} else if !replay {
		if s.run.Scheduler == nil {
			for _, cmd := range commands {
				if cmd.Options != nil || len(s.recovered) != 0 {
					if err := s.run.UseLocalScheduler(); err != nil {
						return nil, err
					}
					break
				}
			}
		}
		if s.run.Scheduler != nil {
			event.Kind = Ready
		}
	}
	prepared := len(event.Attempts) != 0
	if s.store == nil {
		if err := s.trace.update(event.Changes); err != nil {
			return nil, err
		}
		if event.Kind == Ready && event.At == 0 {
			event.At = s.timestamp()
		}
	} else if !prepared {
		event.Attempts = make([]Attempt, 0, len(commands))
	}
	for _, cmd := range commands {
		if cmd.mayRetry() {
			if s.retries == nil {
				s.retries = make(map[ID]Command)
			}
			s.retries[cmd.ID] = cmd
		}
		if prepared {
			continue // inherit already hashed this command.
		}
		attempt := s.attempt(cmd, 1)
		if s.store == nil {
			if err := s.trace.dispatch([]Attempt{attempt}, event.At, event.Kind == Ready); err != nil {
				return nil, err
			}
		} else {
			event.Attempts = append(event.Attempts, attempt)
		}
	}
	if s.store == nil {
		if event.waitCount() != 0 {
			return commands, s.trace.registerWaits(event)
		}
		return commands, nil
	}
	if err := s.commit(ctx, *event); err != nil {
		if errors.Is(err, ErrCanceled) {
			// Dispatch lost the cancellation fence. No attempt from
			// this batch was authorized; drain only earlier dispatches.
			if event.Kind == Dispatched {
				s.trace.pending -= len(commands)
			}
			return nil, s.cancelClaim(ctx, err)
		}
		return nil, err
	}
	if replay || len(event.Reused) != 0 {
		// Inherited results are already deliverable. The first subsequent
		// wait for physical work submits its ready siblings in demand order.
		if event.Kind == Ready && len(commands) != 0 {
			s.remember(commands)
		}
		return nil, nil
	}
	return commands, nil
}

func (s *execution) attempt(cmd Command, number int) Attempt {
	a := Attempt{Invocation: cmd.ID, Number: number, Retry: cmd.Retry, Options: cmd.Options, Recovery: cmd.Recovery}
	if cmd.Retry != nil && cmd.Retry.Jitter {
		a.JitterSeed = cmd.Retry.JitterSeed(s.id, cmd.ID)
	}
	if s.store != nil {
		a.InputHash = digest(cmd.Input)
		if !s.replaying() && number == 1 {
			a.Input = cmd.Input
		}
	}
	return a
}

func (s *execution) timestamp() int64 {
	if s.replaying() {
		return s.past[s.version].At
	}
	return time.Now().UnixMicro()
}

// Commit physical outcomes together in enqueue order. Retryable failures
// schedule deadlines in the very same checkpoint, without settling JS.
func (s *execution) complete(ctx context.Context, results []Result, joined bool) ([]Result, error) {
	e := Event{Kind: Completed, Results: results, Joined: joined}
	if s.store == nil && len(s.retries) == 0 {
		return results, s.trace.complete(e)
	}
	if s.replaying() {
		results = s.past[s.version].Results
		for _, r := range results {
			if r.Failure != nil && r.Failure.Kind == queueTimeout {
				if _, ok := s.positions[r.Invocation]; !ok {
					return nil, ErrDiverged
				}
				s.forgetReady(r.Invocation)
			}
		}
	} else if len(s.retries) != 0 {
		e.At = s.timestamp()
		for i := range results {
			r := &results[i]
			n := &s.trace.Nodes[r.Invocation-1]
			if r.Failure != nil && r.Failure.lost && n.CanRepeat() {
				r.Error, r.Failure.Kind = "attempt interrupted: outcome unknown", "interrupted"
			}
			r.RetryAt = n.retryAt(e.At, *r)
		}
	}
	if err := s.commit(ctx, e); err != nil {
		return nil, err
	}
	if len(s.retries) == 0 {
		return results, nil
	}
	var delivery []Result
	for i, result := range results {
		if result.RetryAt != 0 {
			if delivery == nil {
				delivery = append(make([]Result, 0, len(results)-1), results[:i]...)
			}
			continue
		}
		delete(s.retries, result.Invocation)
		if delivery != nil {
			delivery = append(delivery, result)
		}
	}
	if delivery == nil {
		return results, nil
	}
	return delivery, nil
}

func (s *execution) fire(ctx context.Context, timer Timer) ([]Command, []Result, error) {
	e := Event{Kind: Fired, At: s.timestamp(), Timers: []Timer{timer}}
	var commands []Command
	var results []Result
	if cmd, retry := s.retries[timer.Invocation]; retry {
		cmd.attempt = s.trace.Nodes[cmd.ID-1].Attempts + 1
		e.Attempts = []Attempt{s.attempt(cmd, cmd.attempt)}
		if s.replaying() {
			e.Queued = s.past[s.version].Queued
			if e.Queued {
				s.remember([]Command{cmd})
			}
		} else {
			handler := s.trace.Nodes[cmd.ID-1].target()
			if s.run.Scheduler == nil && (cmd.Options != nil || s.run.ContainerOnly && scheduler.SupportsEnvironment(handler)) {
				if err := s.run.UseLocalScheduler(); err != nil {
					return nil, nil, err
				}
			}
			e.Queued = s.run.Scheduler != nil
			if s.run.Steps[handler] == nil {
				return nil, nil, fmt.Errorf("missing handler for retry of invocation %d", cmd.ID)
			}
			commands = []Command{cmd}
		}
	} else {
		results = []Result{{Invocation: timer.Invocation, Output: json.RawMessage("null")}}
	}
	// A firing claims the timer. Scheduled retries still need capacity
	// and a separate authorization before any execution.
	return commands, results, s.commit(ctx, e)
}

// Consume the recorded prefix up to the next continuation. Only after
// verifying the last event can we consider outstanding authorizations.
func (s *execution) replay(ctx context.Context, delivery []Result) ([]Result, error) {
	for s.replaying() && ctx.Err() == nil {
		if len(delivery) != 0 && !s.past[s.version].Joined {
			return delivery, nil
		}
		var results []Result
		var err error
		switch s.past[s.version].Kind {
		case Authorized:
			err = s.replayAuthorization(ctx)
		case Waiting:
			if !s.trace.hasWaits() {
				return nil, ErrDiverged
			}
			err = s.commit(ctx, Event{Kind: Waiting, WakeAt: s.trace.deadline()})
		case Signaled:
			results, err = s.deliverSignal(ctx, s.past[s.version].Signal)
		case ChildCompleted:
			results, err = s.deliverChildren(ctx, s.past[s.version].Results)
		case Fired:
			if len(s.trace.timers) == 0 {
				return nil, ErrDiverged
			}
			_, results, err = s.fire(ctx, s.trace.timers[0])
		case Finished:
			recorded := s.past[s.version]
			failure := errLiveScope
			if recorded.Issue != nil && (recorded.Issue.Kind == "scheduling" || recorded.Issue.Kind == "agent_access") {
				failure = errors.New(recorded.Failure)
			} else if recorded.Failure != errLiveScope.Error() {
				return nil, ErrDiverged
			}
			_, err := s.finish(ctx, Turn{}, failure, nil, nil)
			return nil, err
		default:
			results, err = s.complete(ctx, nil, len(delivery) != 0)
		}
		if err != nil {
			return nil, err
		}
		delivery = joinDelivery(delivery, results)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if s.trace.pending != s.trace.queued {
		return s.reconcilePending(ctx, delivery)
	}
	return delivery, nil
}

func joinDelivery(prior, more []Result) []Result {
	if len(prior) == 0 {
		// The history owns the original backing array.
		return slices.Clip(more)
	}
	return append(prior, more...)
}

// Wait until at least one logical result can be delivered. A recorded
// delivery always wins over today's wall clock during replay.
func (s *execution) await(ctx context.Context, commands []Command, inherited []Result) ([]Result, error) {
	if s.version <= len(s.past) {
		results, err := s.replay(ctx, slices.Clip(inherited))
		if err != nil || len(results) != 0 {
			return results, err
		}
		// A wait-only dispatch or retry checkpoint can be the last
		// recorded event, with no logical result to return to the VM.
		if s.version == len(s.past) && (s.trace.hasWaits() || s.trace.queued != 0) {
			if err := s.checkResume(nil); err != nil {
				return nil, err
			}
		}
	} else if len(inherited) != 0 {
		return inherited, nil
	}
	for ctx.Err() == nil {
		var err error
		commands, err = s.recoverReady(commands)
		if err != nil {
			return nil, err
		}
		results, err := s.live(ctx, commands)
		commands = nil
		// A receipt won the writer lock between polling and claiming.
		// Only the choice of wake is stale, never resubmit physical work.
		if errors.Is(err, ErrSignalChanged) {
			s.pollAt = 0
			continue
		}
		if err != nil || len(results) != 0 {
			return results, err
		}
	}
	remaining := s.pool.drain()
	for _, cmd := range commands {
		if s.trace.Nodes[cmd.ID-1].Status == Dispatched {
			remaining = append(remaining, notStarted(cmd.ID, ctx.Err()))
		}
	}
	return nil, s.cancel(ctx, remaining)
}

func (s *execution) suspend(ctx context.Context, deadline int64) error {
	if len(s.run.active) != 0 {
		_, err := s.finish(ctx, Turn{}, errLiveScope, nil, nil)
		return err
	}
	if s.trace.Status == Waiting {
		return &WaitingError{WakeAt: deadline, Reason: s.trace.WaitReason()}
	}
	event := Event{Kind: Waiting, WakeAt: deadline}
	if s.run.ResumeData != nil {
		data, err := s.run.ResumeData()
		if err != nil {
			return err
		}
		event.ResumeKey, event.ResumeData = s.run.ResumeKey, data
	}
	if err := s.commit(ctx, event); err != nil {
		if errors.Is(err, ErrCanceled) {
			return s.cancelClaim(ctx, err)
		}
		return err
	}
	return &WaitingError{WakeAt: deadline, Reason: s.trace.WaitReason()}
}

func (s *execution) cancelClaim(ctx context.Context, cause error) error {
	e := Event{Kind: Canceled, Results: s.pool.drain(), Failure: context.Canceled.Error(), Issue: classify(context.Canceled)}
	return errors.Join(cause, s.commit(ctx, e))
}

// A refused admission must not strand earlier authorizations. There is
// no result for work which never got past the ready fence.
func (s *execution) reject(ctx context.Context, cause error) error {
	results := s.pool.drain()
	if ctx.Err() != nil {
		return s.cancel(ctx, results)
	}
	e := Event{Kind: Finished, Results: results, Failure: cause.Error(), Issue: &Failure{Kind: "scheduling"}}
	if errors.Is(cause, scheduler.ErrAccess) {
		e.Issue.Kind = "agent_access"
	}
	return errors.Join(cause, s.commit(ctx, e))
}

func (s *execution) submit(ctx context.Context, commands []Command) error {
	if s.pool == nil {
		s.pool = newWorkers(ctx, s.run)
	}
	if s.run.Scheduler != nil {
		if err := s.enqueue(commands); err != nil {
			if s.pool.session == nil && ctx.Err() == nil {
				return err // No owner: never terminate a competing writer.
			}
			return s.reject(ctx, err)
		}
		for _, cmd := range commands {
			if at := cmd.Options.QueueDeadline(s.trace.Nodes[cmd.ID-1].QueuedAt); at != 0 {
				heap.Push(&s.queueTimers, Timer{cmd.ID, at})
			}
		}
		return nil
	}
	s.pool.submit(commands, s.trace.Nodes)
	return nil
}

// A read failure alone leaves the wait recoverable. If attempts are
// outstanding, stop and journal their outcomes before releasing ownership.
func (s *execution) checkPoll(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return s.cancel(ctx, s.pool.drain())
	}
	if err != nil && s.trace.pending != 0 {
		return s.reject(ctx, err)
	}
	return err
}

const queueTimeout = "queue-timeout"

// Remove stale heap entries lazily. Only the owner can authorize or
// expire a request. Replayed Ready events retain their original queue age.
func (s *execution) queueDeadline() int64 {
	for len(s.queueTimers) > 0 {
		t := s.queueTimers[0]
		n := &s.trace.Nodes[t.Invocation-1]
		if n.Status == Ready && n.Options.QueueDeadline(n.QueuedAt) == t.Deadline {
			return t.Deadline
		}
		heap.Pop(&s.queueTimers)
	}
	return 0
}

func (s *execution) expireQueue(ctx context.Context, now int64) ([]Result, error) {
	var results []Result
	for at := s.queueDeadline(); at != 0 && at <= now; at = s.queueDeadline() {
		id := heap.Pop(&s.queueTimers).(Timer).Invocation
		// An immediate retry can share its predecessor's timestamp. Both
		// heap entries may be due, but only one ready command still exists.
		if _, ok := s.pending[id]; !ok {
			continue
		}
		delete(s.pending, id)
		delete(s.retries, id)
		results = append(results, Result{Invocation: id, Error: "queue timeout waiting for capacity", Failure: &Failure{Kind: queueTimeout}})
	}
	s.pool.session.Expire(now)
	// No physical outcome or retry decision; journal the rejection before
	// delivering it just like any other logical result.
	return results, s.commit(ctx, Event{Kind: Completed, At: now, Results: results})
}

func (s *execution) live(ctx context.Context, commands []Command) ([]Result, error) {
	if s.run.Scheduler == nil && len(commands) == 1 && s.trace.pending == 1 && !s.trace.hasWaits() {
		cmd := commands[0]
		n := &s.trace.Nodes[cmd.ID-1]
		result := s.run.work(ctx, cmd, n.Name, s.run.handler(n))
		if ctx.Err() != nil {
			return nil, s.cancel(ctx, []Result{result})
		}
		return s.complete(ctx, []Result{result}, false)
	}
	if len(commands) > 0 {
		if err := s.submit(ctx, commands); err != nil {
			return nil, err
		}
	}
	deadline := s.trace.deadline()
	alarm := deadline
	poll := len(s.trace.signals) != 0 || s.trace.children != 0
	// Select between the worker queue and the clock even for overdue
	// timers: a stream of zero-delay sleeps must not starve completions.
	if s.trace.pending != 0 {
		if poll {
			if s.pollAt == 0 {
				s.pollAt = time.Now().UnixMicro()
			}
			alarm = min(deadline, s.pollAt)
		}
		if at := s.queueDeadline(); at != 0 {
			if now := time.Now().UnixMicro(); now >= at {
				return s.expireQueue(ctx, now)
			}
			if alarm == 0 || at < alarm {
				alarm = at
			}
		}
		results, err := s.take(ctx, alarm)
		if err != nil && (s.trace.Status != "running" || !errors.Is(err, ctx.Err())) {
			return nil, err
		}
		if ctx.Err() != nil {
			return nil, s.cancel(ctx, append(results, s.pool.drain()...))
		}
		if len(results) != 0 {
			return s.complete(ctx, results, false)
		}
		if alarm == 0 {
			return nil, nil
		}
	}
	now := time.Now()
	if s.trace.pending != 0 && (!poll || s.pollAt != 0) && now.UnixMicro() < alarm {
		return nil, nil
	}
	if poll {
		s.pollAt = 0
		if len(s.trace.signals) != 0 {
			results, err := s.pollSignal(ctx, now.UnixMicro())
			if err != nil || len(results) != 0 {
				return results, err
			}
		}
		if s.trace.children != 0 {
			results, err := s.pollChildren(ctx)
			if err != nil || len(results) != 0 {
				return results, err
			}
		}
		// Poll external stores while workers are in flight. An in-memory
		// supervisor can notify us directly when a child returns.
		switch {
		case s.store != nil:
			s.pollAt = now.Add(100 * time.Millisecond).UnixMicro()
		case s.run.ChildrenReady != nil && len(s.trace.signals) == 0:
			s.pollAt = deadline
		default:
			s.pollAt = now.Add(5 * time.Millisecond).UnixMicro()
		}
	}
	if delay := time.UnixMicro(deadline).Sub(now); delay > 0 || len(s.trace.timers) == 0 {
		if s.trace.pending != 0 {
			return nil, nil
		}
		if s.store != nil {
			return nil, s.suspend(ctx, deadline)
		}
		if poll {
			delay = min(delay, time.UnixMicro(s.pollAt).Sub(now))
		}
		alarm := time.NewTimer(delay)
		select {
		case <-alarm.C:
		case <-s.run.ChildrenReady:
			alarm.Stop()
		case <-ctx.Done():
			alarm.Stop()
		}
		return nil, nil
	}
	retry, results, err := s.fire(ctx, s.trace.timers[0])
	if errors.Is(err, ErrCanceled) {
		// The store refused the claim; the retry is still waiting in the
		// trace. Only previously authorized workers need to be drained.
		return nil, s.cancelClaim(ctx, err)
	}
	if err == nil && len(retry) > 0 {
		err = s.submit(ctx, retry)
	}
	return results, err
}
