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

func TestRetryFilter(t *testing.T) {
	p := engine.Retry{Attempts: 2, When: &engine.RetryWhen{Kinds: []string{"handler", "process"}, ExitCodes: []int{75}}}
	for _, tc := range []struct {
		failure *engine.Failure
		match   bool
	}{
		{&engine.Failure{Kind: "handler"}, true},
		{&engine.Failure{Kind: "process", ExitCode: new(75)}, true},
		{&engine.Failure{Kind: "process", ExitCode: new(1)}, false},
		{&engine.Failure{Kind: "process"}, false},
		{&engine.Failure{Kind: "indeterminate"}, false},
		{&engine.Failure{Kind: "invalid-input"}, false},
		{&engine.Failure{Kind: "invalid-result"}, false},
		{&engine.Failure{Kind: "timeout"}, false},
		{&engine.Failure{Kind: "queue-timeout"}, false},
		{&engine.Failure{Kind: "canceled"}, false},
		{nil, false},
	} {
		if _, ok := p.Backoff(1, tc.failure, 0); ok != tc.match {
			t.Errorf("failure %+v: retry = %t", tc.failure, ok)
		}
	}
	for _, when := range []*engine.RetryWhen{
		{}, {Kinds: []string{}}, {ExitCodes: []int{}}, {Kinds: []string{"handler", "handler"}},
		{Kinds: []string{"timeout"}}, {ExitCodes: []int{0}}, {ExitCodes: []int{256}},
		{ExitCodes: []int{7, 7}}, {Kinds: []string{"handler"}, ExitCodes: []int{75}},
	} {
		p.When = when
		if p.Valid() {
			t.Errorf("accepted filter %+v", when)
		}
	}
}

func TestRetryJitterCheckpoint(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := journal(t)
		calls := 0
		run := engine.Run{ID: "job", Definition: "test", History: db, Steps: engine.Registry{
			"echo": engine.Step(func(context.Context, int) (int, error) {
				calls++
				if calls == 1 {
					return 0, errors.New("busy")
				}
				return 1, nil
			}),
		}}
		turn := batch(1)
		turn.Commands[0].Retry = &engine.Retry{
			Attempts: 2, DelayMs: 2000, MaxDelayMs: 1000, Jitter: true,
			When: &engine.RetryWhen{Kinds: []string{"handler"}},
		}
		wait := func() int64 {
			t.Helper()
			var waiting *engine.WaitingError
			if _, err := run.Execute(t.Context(), once(turn)); !errors.As(err, &waiting) {
				t.Fatal(err)
			}
			return waiting.WakeAt
		}
		start := time.Now()
		deadline := wait()
		if delay := time.UnixMicro(deadline).Sub(start); delay < 500*time.Millisecond || delay > time.Second {
			t.Fatalf("out-of-bounds jitter: %v", delay)
		}
		run.Resume = true
		time.Sleep(100 * time.Millisecond)
		if got := wait(); got != deadline {
			t.Fatalf("moved deadline from %d to %d", deadline, got)
		}
		time.Sleep(time.Until(time.UnixMicro(deadline)))
		for range 2 {
			if out, err := run.Execute(t.Context(), once(turn)); err != nil || string(out) != "1" || calls != 2 {
				t.Fatalf("retry: %s %v, %d calls", out, err, calls)
			}
			run.Steps = nil
		}
		events := load(t, db)
		if _, err := engine.Inspect(events); err != nil {
			t.Fatal(err)
		}
		events[2].Results[0].RetryAt++
		if _, err := engine.Inspect(events); err == nil {
			t.Fatal("accepted a changed jittered deadline")
		}
		turn.Commands[0].Retry.When = &engine.RetryWhen{Kinds: []string{"process"}}
		if _, err := run.Execute(t.Context(), once(turn)); !errors.Is(err, engine.ErrDiverged) {
			t.Fatalf("replayed with a different filter: %v", err)
		}
	})
}
