package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/scheduler"
)

func TestPreemptionHasSeparateBudgetAndReplays(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	db := journal(t)
	run := scheduled(t, db, "local")
	var calls atomic.Int32
	started := make(chan struct{})
	run.Steps["echo"] = func(ctx context.Context, input json.RawMessage) (engine.Result, error) {
		switch calls.Add(1) {
		case 1, 3:
			started <- struct{}{}
			<-ctx.Done()
			return engine.Result{}, ctx.Err()
		case 2:
			return engine.Result{}, engine.ErrOutcomeLost
		case 4:
			return engine.Result{}, errors.New("transient error")
		default:
			return engine.Result{Output: input}, nil
		}
	}
	turn := batch(1)
	turn.Commands[0].Recovery = "repeat"
	turn.Commands[0].Retry = &engine.Retry{Attempts: 2}
	turn.Commands[0].Options = &scheduler.Options{Preemption: "restart"}
	done := make(chan error, 1)
	go func() { _, err := run.Execute(ctx, once(turn)); done <- err }()
	for range 2 {
		select {
		case <-started:
		case err := <-done:
			t.Fatalf("early return: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if err := run.Scheduler.Preempt("job"); err != nil {
			t.Fatal(err)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	run.Resume = true
	if _, err := run.Execute(ctx, once(turn)); err != nil {
		t.Fatal(err)
	}
	trace, _ := engine.Inspect(load(t, db))
	n := trace.Nodes[0]
	if n.Attempts != 5 || n.Preemptions != 2 || n.Recoveries != 1 || calls.Load() != 5 ||
		n.History[1].Status != "interrupted" || n.History[3].Status != "failed" || n.Status != "passed" {
		t.Fatalf("unexpected accounting: %+v", n)
	}
}

func TestLostOfferRequeuesWithoutNewAttempt(t *testing.T) {
	db := journal(t)
	run := scheduled(t, db, "remote")
	var offers int
	run.Offer = func(_ context.Context, a engine.Assignment) (engine.Reservation, error) {
		offers++
		if offers == 1 {
			return engine.Reservation{}, engine.ErrOfferLost
		}
		return engine.Reservation{Start: run.Steps["echo"]}, nil
	}
	if _, err := run.Execute(t.Context(), once(batch(1))); err != nil {
		t.Fatal(err)
	}
	trace, _ := engine.Inspect(load(t, db))
	if offers != 2 || trace.Nodes[0].Attempts != 1 {
		t.Fatalf("offers=%d trace=%+v", offers, trace)
	}
}
