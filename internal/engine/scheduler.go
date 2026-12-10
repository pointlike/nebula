package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// The owner is the only writer to the trace, timer queue and VM. Workers
// see just the ready physical attempts, never sleeps or backoff delays.
type scheduler struct {
	*journal
	run     Run
	pool    *workers
	retries map[ID]Command // only opt-in commands, reconstructed by replay
}

func (s *scheduler) dispatch(ctx context.Context, turn Turn) ([]Command, error) {
	// An unnamed run can apply dispatches directly, without allocating a
	// journal batch for every turn. Both paths use the same trace checks.
	event := Event{Kind: Dispatched, Changes: turn.Changes}
	if s.store != nil {
		event.Attempts = make([]Attempt, 0, len(turn.Commands))
	} else if err := s.trace.update(turn.Changes); err != nil {
		return nil, err
	}
	commands := turn.Commands
	// Avoid copying the common steps-only batch. Split out timers lazily.
	for i, cmd := range turn.Commands {
		node := invocation(s.trace.Nodes, turn.Invocations, cmd.ID)
		if node.Kind == "timer" {
			if event.Timers == nil {
				event.At = s.timestamp()
				commands = append(make([]Command, 0, len(turn.Commands)-1), turn.Commands[:i]...)
			}
			var delay int64
			if err := json.Unmarshal(cmd.Input, &delay); err != nil || delay < 0 || delay > maxDelayMs {
				return nil, fmt.Errorf("invalid sleep duration for invocation %d", cmd.ID)
			}
			event.Timers = append(event.Timers, Timer{cmd.ID, event.At + 1000*delay})
			continue
		}
		if event.Timers != nil {
			commands = append(commands, cmd)
		}
		if cmd.Retry != nil {
			if s.retries == nil {
				s.retries = make(map[ID]Command)
			}
			s.retries[cmd.ID] = cmd
		}
		attempt := s.attempt(cmd, 1)
		if s.store == nil {
			if err := s.trace.dispatch([]Attempt{attempt}, 0); err != nil {
				return nil, err
			}
		} else {
			event.Attempts = append(event.Attempts, attempt)
		}
	}
	if s.store == nil {
		for _, timer := range event.Timers {
			if err := s.trace.schedule(timer, event.At); err != nil {
				return nil, err
			}
		}
		return commands, nil
	}
	replay := s.replaying()
	if err := s.commit(ctx, event); err != nil || replay {
		return nil, err
	}
	return commands, nil
}

func (s *scheduler) attempt(cmd Command, number int) Attempt {
	a := Attempt{Invocation: cmd.ID, Number: number, Retry: cmd.Retry}
	if s.store != nil {
		a.InputHash = digest(cmd.Input)
		if !s.replaying() && !s.private && number == 1 && len(cmd.Input) <= PreviewLimit {
			a.Input = cmd.Input
		}
	}
	return a
}

func (s *scheduler) timestamp() int64 {
	if s.replaying() {
		return s.past[s.version].At
	}
	return time.Now().UnixMicro()
}

// Commit physical outcomes together in enqueue order. Retryable failures
// schedule deadlines in the very same checkpoint, without settling JS.
func (s *scheduler) complete(ctx context.Context, results []Result) ([]Result, error) {
	e := Event{Kind: Completed, Results: results}
	if s.store == nil && len(s.retries) == 0 {
		return results, s.trace.complete(e)
	}
	if s.replaying() {
		results = EventAt(s.past, s.version).Results
	} else if len(s.retries) != 0 {
		e.At = s.timestamp()
		for i, r := range results {
			results[i].RetryAt = s.trace.Nodes[r.Invocation-1].retryAt(e.At, r)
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

func (s *scheduler) fire(ctx context.Context, timer Timer) ([]Command, []Result, error) {
	e := Event{Kind: Fired, At: s.timestamp(), Timers: []Timer{timer}}
	var commands []Command
	var results []Result
	if cmd, retry := s.retries[timer.Invocation]; retry {
		cmd.attempt = s.trace.Nodes[cmd.ID-1].Attempts + 1
		e.Attempts = []Attempt{s.attempt(cmd, cmd.attempt)}
		if !s.replaying() {
			if s.run.Steps[s.trace.Nodes[cmd.ID-1].target()] == nil {
				return nil, nil, fmt.Errorf("missing handler for retry of invocation %d", cmd.ID)
			}
			commands = []Command{cmd}
		}
	} else {
		results = []Result{{Invocation: timer.Invocation, Output: json.RawMessage("null")}}
	}
	// The firing is also the retry's dispatch fence. Losing owners cannot
	// deliver a sleep or start a handler.
	return commands, results, s.commit(ctx, e)
}

// Wait until at least one logical result can be delivered. A recorded
// delivery always wins over today's wall clock during replay.
func (s *scheduler) await(ctx context.Context, commands []Command) ([]Result, error) {
	for ctx.Err() == nil {
		var results []Result
		var err error
		if s.replaying() {
			switch s.past[s.version].Kind {
			case Waiting:
				if len(s.trace.timers) == 0 {
					return nil, ErrDiverged
				}
				err = s.commit(ctx, Event{Kind: Waiting, WakeAt: s.trace.timers[0].Deadline})
			case Fired:
				if len(s.trace.timers) == 0 {
					return nil, ErrDiverged
				}
				_, results, err = s.fire(ctx, s.trace.timers[0])
			case Finished:
				if s.past[s.version].Failure != errLiveScope.Error() {
					return nil, ErrDiverged
				}
				_, err := s.finish(ctx, Turn{}, errLiveScope, nil, nil)
				return nil, err
			default:
				results, err = s.complete(ctx, nil)
			}
		} else {
			// A timer-only dispatch or retry checkpoint can be the last
			// recorded event, with no logical result to return to the VM.
			if s.version == len(s.past) && len(s.trace.timers) != 0 {
				if err := s.run.checkResume(s.trace.Nodes, nil); err != nil {
					return nil, err
				}
			}
			results, err = s.live(ctx, commands)
			commands = nil
		}
		if err != nil || len(results) != 0 {
			return results, err
		}
	}
	remaining := s.pool.drain()
	for _, cmd := range commands {
		remaining = append(remaining, notStarted(cmd.ID, ctx.Err()))
	}
	return nil, s.cancel(ctx, remaining)
}

func (s *scheduler) suspend(ctx context.Context, deadline int64) error {
	if len(s.run.active) != 0 {
		_, err := s.finish(ctx, Turn{}, errLiveScope, nil, nil)
		return err
	}
	if s.trace.Status == Waiting {
		return &WaitingError{WakeAt: deadline}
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
			return errors.Join(err, s.commit(ctx, Event{Kind: Canceled, Failure: context.Canceled.Error(), Issue: classify(context.Canceled)}))
		}
		return err
	}
	return &WaitingError{WakeAt: deadline}
}

func (s *scheduler) submit(ctx context.Context, commands []Command) {
	if s.pool == nil {
		s.pool = newWorkers(ctx, s.run)
	}
	s.pool.submit(commands, s.trace.Nodes)
}

func (s *scheduler) live(ctx context.Context, commands []Command) ([]Result, error) {
	if len(commands) == 1 && s.trace.pending == 1 && len(s.trace.timers) == 0 {
		cmd := commands[0]
		result := s.run.work(ctx, cmd, s.run.handler(&s.trace.Nodes[cmd.ID-1]))
		if ctx.Err() != nil {
			return nil, s.cancel(ctx, []Result{result})
		}
		return s.complete(ctx, []Result{result})
	}
	if len(commands) > 0 {
		s.submit(ctx, commands)
	}
	var deadline int64
	if len(s.trace.timers) != 0 {
		deadline = s.trace.timers[0].Deadline
	}
	// Select between the worker queue and the clock even for overdue
	// timers: a stream of zero-delay sleeps must not starve completions.
	if s.trace.pending != 0 {
		results := s.pool.take(deadline)
		if ctx.Err() != nil {
			return nil, s.cancel(ctx, append(results, s.pool.drain()...))
		}
		if len(results) != 0 {
			return s.complete(ctx, results)
		}
	}
	if delay := time.Until(time.UnixMicro(deadline)); delay > 0 {
		if s.trace.pending != 0 {
			return nil, nil // The wall clock moved while the alarm was armed.
		}
		if s.store != nil {
			return nil, s.suspend(ctx, deadline)
		}
		alarm := time.NewTimer(delay)
		select {
		case <-alarm.C:
		case <-ctx.Done():
			alarm.Stop()
		}
		return nil, nil
	}
	retry, results, err := s.fire(ctx, s.trace.timers[0])
	if err == nil && len(retry) > 0 {
		s.submit(ctx, retry)
	}
	return results, err
}
