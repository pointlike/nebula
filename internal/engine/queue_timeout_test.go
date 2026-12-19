package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"nebula/internal/engine"
	"nebula/internal/scheduler"
)

func TestQueueTimeoutFencesOffersAndReplays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := journal(t)
		run := scheduled(t, db, "remote")
		turn := batch(3)
		for i := range turn.Commands {
			turn.Commands[i].Options = &scheduler.Options{
				Concurrency:    scheduler.Concurrency{Group: "exclusive", Limit: 1},
				QueueTimeoutMs: []int64{1000, 1000, 2000}[i],
			}
			turn.Commands[i].Retry = &engine.Retry{Attempts: 2}
		}
		var offered, started, released atomic.Int32
		run.Offer = func(ctx context.Context, a engine.Assignment) (engine.Reservation, error) {
			offered.Add(1)
			if a.Invocation == 1 {
				// Return a stale acceptance after timeout. The owner must
				// still release the offer without sending Start.
				<-ctx.Done()
			}
			return engine.Reservation{Start: func(context.Context, json.RawMessage) (engine.Result, error) {
				started.Add(1)
				if a.Invocation != 3 {
					t.Errorf("expired invocation authorized: %d", a.Invocation)
				}
				return engine.Result{Output: json.RawMessage("3")}, nil
			}, Release: func() { released.Add(1) }}, nil
		}
		for range 2 {
			remaining := 3
			out, err := run.Execute(t.Context(), func(results []engine.Result) (engine.Turn, error) {
				if results == nil {
					return turn, nil
				}
				for _, r := range results {
					if r.Invocation == 3 {
						if string(r.Output) != "3" {
							t.Fatalf("surviving sibling: %+v", r)
						}
					} else if r.Failure == nil || r.Failure.Kind != "queue-timeout" || r.Attempt != 0 || !strings.Contains(r.Error, "queue timeout") {
						t.Fatalf("expired sibling: %+v", r)
					}
					remaining--
				}
				if remaining == 0 {
					return engine.Turn{Output: json.RawMessage("true")}, nil
				}
				return engine.Turn{}, nil
			})
			if err != nil || string(out) != "true" || started.Load() != 1 || offered.Load() != 2 || released.Load() != 2 {
				t.Fatalf("out %s %v, offers %d starts %d releases %d", out, err, offered.Load(), started.Load(), released.Load())
			}
			run.Resume = true
		}
		snap := run.Scheduler.Snapshot()
		if len(snap.Active) != 0 || snap.Total != 0 {
			t.Fatalf("leaked reservation: %+v", snap)
		}
		trace, err := engine.Inspect(load(t, db))
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range trace.Nodes[:2] {
			if n.Agent != "" || n.CompletedAttempts != 0 || n.AuthorizedAt != 0 || n.QueueUs != 1000000 || n.Status != "failed" {
				t.Fatalf("unexpected execution: %+v", n)
			}
		}
	})
}

func TestImmediateRetryQueueTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := journal(t)
		run := scheduled(t, db, "local")
		turn := batch(2)
		turn.Commands[0].Options = &scheduler.Options{QueueTimeoutMs: 10, Requires: scheduler.Requirements{Pool: "offline"}}
		turn.Commands[1].Options = &scheduler.Options{QueueTimeoutMs: 10}
		turn.Commands[1].Retry = &engine.Retry{Attempts: 3}
		// The zero-delay retry becomes ready at the same clock tick as
		// its predecessor. Only the new queue entry can expire.
		var calls atomic.Int32
		run.Steps["echo"] = func(context.Context, json.RawMessage) (engine.Result, error) {
			calls.Add(1)
			if err := run.Scheduler.Drain("local", true); err != nil {
				t.Error(err)
			}
			return engine.Result{}, errors.New("busy")
		}
		for range 2 {
			_, err := run.Execute(t.Context(), func(results []engine.Result) (engine.Turn, error) {
				if results == nil {
					return turn, nil
				}
				if len(results) != 2 || results[0].Invocation != 1 || results[1].Invocation != 2 ||
					results[1].Failure == nil || results[1].Failure.Kind != "queue-timeout" {
					t.Fatalf("retry delivery: %+v", results)
				}
				return engine.Turn{Output: json.RawMessage("null")}, nil
			})
			if err != nil || calls.Load() != 1 {
				t.Fatalf("immediate retry: %v, %d calls", err, calls.Load())
			}
			run.Resume = true
		}
	})
}

func TestQueueTimeoutUsesRecoveredAge(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := journal(t)
		run := scheduled(t, fault{db, "", engine.Ready}, "local")
		turn := batch(1)
		turn.Commands[0].Options = &scheduler.Options{QueueTimeoutMs: 2000}
		if _, err := run.Execute(t.Context(), once(turn)); !errors.Is(err, diskError) {
			t.Fatalf("fault: %v", err)
		}
		time.Sleep(3 * time.Second)
		run.History, run.Resume = db, true
		run.Steps["echo"] = func(context.Context, json.RawMessage) (engine.Result, error) {
			t.Error("expired work started on recovery")
			return engine.Result{}, nil
		}
		turn.Commands[0].Options.QueueTimeoutMs++
		if _, err := run.Execute(t.Context(), once(turn)); !errors.Is(err, engine.ErrDiverged) {
			t.Fatalf("modified limit: %v", err)
		}
		turn.Commands[0].Options.QueueTimeoutMs--
		for range 2 {
			_, err := run.Execute(t.Context(), func(results []engine.Result) (engine.Turn, error) {
				if results == nil {
					return turn, nil
				}
				if results[0].Failure == nil || results[0].Failure.Kind != "queue-timeout" {
					t.Fatalf("result: %+v", results)
				}
				return engine.Turn{Output: json.RawMessage("null")}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		events := load(t, db)
		if len(events) != 4 || events[2].Kind != engine.Completed {
			t.Fatalf("unexpected history: %+v", events)
		}
		events[2].At = events[1].At
		if _, err := engine.Inspect(events); err == nil {
			t.Fatal("accepted a premature queue timeout")
		}
	})
}
