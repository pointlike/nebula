package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"nebula/internal/engine"
	"nebula/internal/scheduler"
)

func TestAttemptTimeoutBounds(t *testing.T) {
	for _, ms := range []int64{-1, 0, 1, 3153600000000, 3153600000001} {
		opt := scheduler.Options{TimeoutMs: ms}
		if err := opt.ValidateFor("exec"); (err != nil) != (ms == -1 || ms == 3153600000001) {
			t.Errorf("timeoutMs=%d: %v", ms, err)
		}
	}
}

func TestAttemptTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := journal(t)
		run := scheduled(t, db, "local")
		turn := batch(2)
		cmd := &turn.Commands[1]
		cmd.Options = &scheduler.Options{TimeoutMs: 10, Preemption: "restart"}
		cmd.Retry, cmd.Recovery = &engine.Retry{Attempts: 3}, "repeat"
		calls := 0
		run.Steps["echo"] = engine.Step(func(ctx context.Context, input int) (int, error) {
			if input == 0 {
				time.Sleep(50 * time.Millisecond) // hold the only slot past the other step's budget
				return 42, nil
			}
			calls++
			if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) != 10*time.Millisecond {
				t.Errorf("attempt %d did not get a fresh deadline: %v", calls, deadline)
			}
			if calls == 1 {
				time.Sleep(7 * time.Millisecond)
				return 0, errors.New("transient failure")
			}
			<-ctx.Done()
			if ctx.Err() != context.DeadlineExceeded || context.Cause(ctx) != engine.ErrAttemptTimeout {
				t.Errorf("unexpected cancellation: %v", context.Cause(ctx))
			}
			time.Sleep(time.Millisecond) // cleanup must finish before release
			if len(run.Scheduler.Snapshot().Active) != 1 {
				t.Error("released a still-running attempt")
			}
			return 99, nil // a late success cannot escape to orchestration
		})
		for range 2 {
			out, err := run.Execute(t.Context(), once(turn))
			if err != nil || string(out) != "42" || calls != 2 || len(run.Scheduler.Snapshot().Active) != 0 {
				t.Fatalf("out=%s err=%v calls=%d", out, err, calls)
			}
			run.Resume = true
		}
		trace, _ := engine.Inspect(load(t, db))
		n := trace.Nodes[1]
		if trace.Status != "passed" || n.CompletedAttempts != 2 || n.Failure == nil || n.Failure.Kind != "timeout" ||
			n.DurationUs != 11000 || n.History[0].StartedAt-n.History[0].QueuedAt != 50000 {
			t.Fatalf("unexpected timeout: %+v", n)
		}
		cmd.Options.TimeoutMs++
		if _, err := run.Execute(t.Context(), once(turn)); !errors.Is(err, engine.ErrDiverged) {
			t.Fatalf("changed timeout replayed: %v", err)
		}
	})
}

type slowAuthorization struct{ engine.History }

func (h slowAuthorization) Append(ctx context.Context, id string, version int, e engine.Event) error {
	if e.Kind == engine.Authorized {
		time.Sleep(20 * time.Millisecond)
	}
	return h.History.Append(ctx, id, version, e)
}

func TestAttemptExpiredBeforeStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		run := scheduled(t, slowAuthorization{journal(t)}, "remote")
		turn := batch(1)
		turn.Commands[0].Options = &scheduler.Options{TimeoutMs: 10}
		released := 0
		run.Offer = func(context.Context, engine.Assignment) (engine.Reservation, error) {
			return engine.Reservation{
				Start: func(context.Context, json.RawMessage) (engine.Result, error) {
					t.Error("expired offer started")
					return engine.Result{}, nil
				},
				Release:   func() { released++ },
				Committed: func() { t.Error("acknowledged an unstarted offer") },
			}, nil
		}
		_, err := run.Execute(t.Context(), func(results []engine.Result) (engine.Turn, error) {
			if results == nil {
				return turn, nil
			}
			if r := results[0]; r.Failure == nil || r.Failure.Kind != "timeout" || r.Attempt != 0 {
				t.Fatalf("not an unstarted timeout: %+v", r)
			}
			return engine.Turn{Output: json.RawMessage("null")}, nil
		})
		if err != nil || released != 1 || len(run.Scheduler.Snapshot().Active) != 0 {
			t.Fatalf("err=%v releases=%d", err, released)
		}
	})
}

func TestAttemptTimeoutPreservesUncertainty(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		run := scheduled(t, journal(t), "remote")
		turn := batch(1)
		turn.Commands[0].Options = &scheduler.Options{TimeoutMs: 10}
		turn.Commands[0].Recovery = "repeat"
		run.Offer = func(_ context.Context, a engine.Assignment) (engine.Reservation, error) {
			if a.Attempt != 1 {
				t.Error("repeated an unconfirmed cancellation")
			}
			return engine.Reservation{
				Start: func(ctx context.Context, _ json.RawMessage) (engine.Result, error) {
					<-ctx.Done()
					return engine.Result{}, errors.Join(engine.ErrOutcomeLost, ctx.Err())
				},
				Committed: func() { t.Error("acknowledged an unknown outcome") },
			}, nil
		}
		_, err := run.Execute(t.Context(), func(results []engine.Result) (engine.Turn, error) {
			if results == nil {
				return turn, nil
			}
			if r := results[0]; r.Failure == nil || r.Failure.Kind != "indeterminate" {
				t.Fatalf("lost evidence: %+v", r)
			}
			return engine.Turn{Output: json.RawMessage("null")}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}

func TestTurnDeadlineWinsAttemptTie(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := journal(t)
		run := scheduled(t, db, "local")
		turn := batch(1)
		turn.Commands[0].Options = &scheduler.Options{TimeoutMs: 10}
		run.Steps["echo"] = engine.Step(func(ctx context.Context, input int) (int, error) {
			<-ctx.Done()
			if context.Cause(ctx) != context.DeadlineExceeded {
				t.Errorf("attempt won over parent: %v", context.Cause(ctx))
			}
			return 0, ctx.Err()
		})
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
		defer cancel()
		_, err := run.Execute(ctx, once(turn))
		events := load(t, db)
		if !errors.Is(err, context.DeadlineExceeded) || events[len(events)-1].Kind != engine.Canceled {
			t.Fatalf("turn ended as a step timeout: %v %+v", err, events)
		}
	})
}
