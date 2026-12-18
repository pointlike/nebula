package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"nebula/internal/engine"
)

func TestDurableWaitReason(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := journal(t)
		run := engine.Run{ID: "job", Definition: "test", History: db}
		run.Children = func(ctx context.Context, pending []engine.ChildRequest) ([]engine.Result, error) {
			return db.ChildResults(ctx, run.ID)
		}
		calls := 0
		run.Steps = engine.Registry{"echo": engine.Step(func(_ context.Context, n int) (int, error) {
			calls++
			if calls == 1 {
				return 0, errors.New("try again")
			}
			return n, nil
		})}
		turn := batch(1)
		turn.Commands[0].Retry = &engine.Retry{Attempts: 2, DelayMs: 2000, MaxDelayMs: 2000}
		for _, delay := range []string{"1000", "3000"} {
			id := engine.ID(len(turn.Commands) + 1)
			turn.Invocations = append(turn.Invocations, engine.Invocation{ID: id, Kind: "timer", Name: "sleep"})
			turn.Commands = append(turn.Commands, engine.Command{ID: id, Input: json.RawMessage(delay)})
		}
		waitFor(&turn, "private-key", 1000) // The signal wins the tie with the first sleep.
		addChild(&turn, "build", "null")

		for _, want := range []string{"signal", "retry", "sleep", "child"} {
			var waiting *engine.WaitingError
			if _, err := run.Execute(t.Context(), once(turn)); !errors.As(err, &waiting) {
				t.Fatalf("want %s suspension: %v", want, err)
			}
			events := load(t, db)
			last := &events[len(events)-1]
			if last.Kind != engine.Waiting || last.WaitReason != want {
				t.Fatalf("want %s, got %+v", want, last)
			}
			last.WaitReason = "" // Inspection also works on pre-hint journals.
			trace, err := engine.Inspect(events)
			if err != nil || trace.WaitReason() != want {
				t.Fatalf("want %s, inspected %q: %v", want, trace.WaitReason(), err)
			}
			live, err := engine.Inspect(events[:len(events)-1])
			if err != nil || live.WaitReason() != "" {
				t.Fatalf("not suspended yet, got %q: %v", live.WaitReason(), err)
			}
			run.Resume = true
			time.Sleep(time.Second)
		}
		finishChild(t, db, 5, turn.Commands[4].Input, "true")
		if _, err := run.Execute(t.Context(), once(turn)); err != nil {
			t.Fatal(err)
		}
		events := load(t, db)
		for i := range events {
			events[i].WaitReason = ""
		}
		run.History, run.Steps, run.Children = replayHistory(events), nil, nil
		if _, err := run.Execute(t.Context(), once(turn)); err != nil {
			t.Fatalf("legacy replay: %v", err)
		}
	})
}
