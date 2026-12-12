package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/scheduler"
)

func TestChildIdentity(t *testing.T) {
	const want = "child-691992baefa1742bb181964a9beec3bb63084fbc9cd307990b1e55766a0f0db9"
	if got := engine.ChildID("ビルド-β", 127); got != want || !engine.IsChildID(got) {
		t.Fatal(got)
	}
	for _, id := range []string{"child-", want[1:], want + "0", want[:len(want)-1], want[:7] + "A" + want[8:]} {
		if engine.IsChildID(id) {
			t.Errorf("reserved non-child ID %q", id)
		}
	}
}

func addChild(turn *engine.Turn, name, input string) {
	id := engine.ID(len(turn.Invocations) + 1)
	turn.Invocations = append(turn.Invocations, engine.Invocation{ID: id, Kind: "child", Name: name})
	turn.Commands = append(turn.Commands, engine.Command{ID: id, Input: json.RawMessage(input)})
}

func finishChild(t *testing.T, db engine.History, id engine.ID, input json.RawMessage, output string) {
	t.Helper()
	child := engine.Run{ID: engine.ChildID("job", id), Input: input, ChildDepth: 1, Definition: "child", History: db}
	if _, err := child.Execute(t.Context(), func([]engine.Result) (engine.Turn, error) {
		return engine.Turn{Output: json.RawMessage(output)}, nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestChildWaitRecovery(t *testing.T) {
	ctx := t.Context()
	db := journal(t)
	run := scheduled(t, db, "local")
	run.Private = false
	var turn engine.Turn
	addChild(&turn, "exec", ` { "secret": 9007199254740993 } `)
	addChild(&turn, "bad", `null`)
	addChild(&turn, "exec", `["private", 42]`)
	turn.Invocations = append(turn.Invocations, engine.Invocation{ID: 4, Kind: "join", Name: "settled", Control: []engine.ID{1, 2, 3}})
	const output = ` { "secret": "output" } `
	const failure = "private child failure"
	want := []engine.ID{1, 2, 3}
	polls := 0
	run.Children = func(ctx context.Context, pending []engine.ChildRequest) ([]engine.Result, error) {
		polls++
		if len(pending) != len(want) {
			t.Fatalf("pending: %+v, want %v", pending, want)
		}
		for i, c := range pending {
			if c.Invocation != want[i] || c.Name != turn.Invocations[c.Invocation-1].Name ||
				c.ID != engine.ChildID(run.ID, c.Invocation) || string(c.Input) != string(turn.Commands[c.Invocation-1].Input) {
				t.Fatalf("changed request: %+v", c)
			}
		}
		results, err := db.ChildResults(ctx, run.ID)
		for i := range results {
			results[i].Handler = "exec" // A hook cannot grant output provenance.
		}
		return results, err
	}
	beforeCommit := func(results []engine.Result) (engine.Turn, error) {
		if results != nil {
			t.Fatal("delivered before durable commit")
		}
		return turn, nil
	}
	var waiting *engine.WaitingError
	for i := 1; i <= 2; i++ {
		_, err := run.Execute(ctx, beforeCommit)
		if !errors.As(err, &waiting) || waiting.WakeAt != engine.ChildWake || polls != i {
			t.Fatalf("suspension: %v, polls=%d", err, polls)
		}
		events := load(t, db)
		if len(events) != 3 || events[1].Kind != engine.Ready || len(events[1].Attempts) != 0 ||
			len(events[1].Children) != 3 || events[1].Children[0].Input != nil {
			t.Fatalf("unexpected dispatch: %+v", events)
		}
		run.Resume, run.ExpectedVersion = true, len(events)
	}
	finishChild(t, db, 1, turn.Commands[0].Input, output)
	if err := db.FailChild(ctx, engine.ChildID(run.ID, 2), errors.New(failure)); err != nil {
		t.Fatal(err)
	}
	for _, store := range []fault{{History: db, before: engine.ChildCompleted}, {History: db, after: engine.ChildCompleted}} {
		run.History = store
		if _, err := run.Execute(ctx, beforeCommit); !errors.Is(err, diskError) {
			t.Fatalf("missed crash boundary: %v", err)
		}
	}
	want = []engine.ID{3}
	run.ExpectedVersion, run.History = 0, db
	advance := func(results []engine.Result) (engine.Turn, error) {
		if results == nil {
			return turn, nil
		}
		switch results[0].Invocation {
		case 1:
			if len(results) != 2 || string(results[0].Output) != output || results[1].Error != failure ||
				results[0].Checkpoint == nil || results[1].Checkpoint == nil {
				t.Fatalf("wrong checkpointed batch: %+v", results)
			}
			return engine.Turn{}, nil
		case 3:
			if results[0].Handler != "" || results[0].Attempt != 0 {
				t.Fatalf("child acquired step metadata: %+v", results[0])
			}
			// A caught failure is a valid control edge. The successful join
			// provides data even though one of its branches failed.
			return engine.Turn{Changes: engine.Changes{
				Settled:     []engine.Settlement{{ID: 4, Status: "passed"}},
				Invocations: []engine.Invocation{{ID: 5, Kind: "step", Name: "echo", Data: []engine.ID{4}, Control: []engine.ID{2}}},
			}, Commands: []engine.Command{{ID: 5, Input: results[0].Output}}}, nil
		case 5:
			return engine.Turn{Output: results[0].Output}, nil
		}
		t.Fatalf("unexpected delivery: %+v", results)
		return engine.Turn{}, nil
	}
	if _, err := run.Execute(ctx, advance); !errors.As(err, &waiting) || waiting.WakeAt != engine.ChildWake || polls != 5 {
		t.Fatalf("partial recovery: %v, polls=%d", err, polls)
	}
	finishChild(t, db, 3, turn.Commands[2].Input, `42`)
	run.Verify = func(_ context.Context, target string, _ json.RawMessage) error {
		if target != "echo" {
			t.Fatalf("verified child as step %q", target)
		}
		return nil
	}
	for range 2 {
		if out, err := run.Execute(ctx, advance); err != nil || string(out) != "42" || polls != 6 {
			t.Fatalf("completed replay: %s %v, polls=%d", out, err, polls)
		}
		run.Children, run.Steps, run.Scheduler = nil, nil, nil
	}
	public, err := db.InspectEvents(ctx, run.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	trace, err := engine.Inspect(public)
	if err != nil {
		t.Fatal(err)
	}
	n := trace.Nodes[0]
	if trace.Status != "passed" || n.ChildID != engine.ChildID(run.ID, 1) || n.Attempts != 0 || n.CompletedAttempts != 0 ||
		n.StartedAt != public[1].At || n.EndedAt != public[3].At || n.DurationUs != n.EndedAt-n.StartedAt ||
		trace.Nodes[1].Status != "failed" || trace.Nodes[3].Status != "passed" {
		t.Fatalf("unexpected trace: %+v", trace)
	}
	if data, err := json.Marshal([]any{public, trace}); err != nil || strings.Contains(string(data), "secret") || strings.Contains(string(data), "private") {
		t.Fatalf("private child payload in public history: %s %v", data, err)
	}
	run.History = replayHistory(public)
	if _, err := run.Execute(ctx, beforeCommit); err == nil || !strings.Contains(err.Error(), "missing child result") {
		t.Fatalf("replayed without the private checkpoint: %v", err)
	}
	public[1].Results = public[3].Results
	if _, err := engine.Inspect(public); err == nil {
		t.Fatal("accepted child results on a dispatch event")
	}
	run.History = db
	turn.Commands[0].Input = json.RawMessage(`{"secret":9007199254740993}`)
	if _, err := run.Execute(ctx, beforeCommit); !errors.Is(err, engine.ErrDiverged) {
		t.Fatalf("changed child bytes: %v", err)
	}
}

func TestChildAlongsideWorkerSignalAndTimer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		db := journal(t)
		run := scheduled(t, db, "local")
		turn := batch(1)
		waitFor(&turn, "gate", 500)
		turn.Invocations = append(turn.Invocations, engine.Invocation{ID: 3, Kind: "timer", Name: "sleep"})
		turn.Commands = append(turn.Commands, engine.Command{ID: 3, Input: json.RawMessage(`20`)})
		addChild(&turn, "child", `null`)
		gate := make(chan struct{})
		run.Steps["echo"] = engine.Step(func(ctx context.Context, value int) (int, error) {
			select {
			case <-gate:
				return value, nil
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		})
		run.Children = func(ctx context.Context, pending []engine.ChildRequest) ([]engine.Result, error) {
			return db.ChildResults(ctx, run.ID)
		}
		var ids []engine.ID
		advance := once(turn)
		_, err := run.Execute(ctx, func(results []engine.Result) (engine.Turn, error) {
			for _, r := range results {
				ids = append(ids, r.Invocation)
				switch r.Invocation {
				case 3:
					if _, err := db.SendSignal(ctx, history.Signal{Run: run.ID, ID: "s", Name: "release.ok", Key: "gate", Data: []byte(`true`)}); err != nil {
						t.Fatal(err)
					}
				case 2:
					finishChild(t, db, 4, turn.Commands[3].Input, `true`)
				case 4:
					close(gate)
				}
			}
			return advance(results)
		})
		if err != nil || !slices.Equal(ids, []engine.ID{3, 2, 4, 1}) || len(load(t, db)[1].Attempts) != 1 {
			t.Fatalf("delivery order: %v %v", ids, err)
		}
		run.Resume, run.Steps, run.Children = true, nil, nil
		if _, err := run.Execute(ctx, once(turn)); err != nil {
			t.Fatal(err)
		}
	})
}

func TestChildAnonymousPolling(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var turn engine.Turn
		addChild(&turn, "child", `"ok"`)
		run := engine.Run{ChildDepth: engine.MaxChildDepth - 1}
		start := time.Now()
		calls := 0
		run.Children = func(_ context.Context, pending []engine.ChildRequest) ([]engine.Result, error) {
			calls++
			if calls > 20 {
				t.Fatal("busy loop")
			}
			if time.Since(start) < 12*time.Millisecond {
				return nil, nil
			}
			return []engine.Result{{Invocation: 1, Output: pending[0].Input}}, nil
		}
		if out, err := run.Execute(t.Context(), once(turn)); err != nil || string(out) != `"ok"` || time.Since(start) > 25*time.Millisecond {
			t.Fatalf("anonymous child: %s %v, after %s", out, err, time.Since(start))
		}
		start, calls = time.Now(), 0
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		if _, err := run.Execute(ctx, once(turn)); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != time.Millisecond {
			t.Fatalf("cancellation: %v after %s", err, time.Since(start))
		}
	})
}

func TestChildPollFailureDrainsWorkers(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		db := journal(t)
		turn := batch(1)
		addChild(&turn, "child", `null`)
		run := engine.Run{ID: "job", Definition: "test", History: db, Steps: engine.Registry{
			"echo": engine.Step(func(ctx context.Context, i int) (int, error) {
				<-ctx.Done()
				return 0, ctx.Err()
			}),
		}}
		run.Children = func(context.Context, []engine.ChildRequest) ([]engine.Result, error) {
			if canceled {
				cancel()
			}
			return nil, diskError
		}
		_, err := run.Execute(ctx, once(turn))
		cancel()
		cause, kind, status := diskError, engine.Finished, "blocked"
		if canceled {
			cause, kind, status = context.Canceled, engine.Canceled, engine.Canceled
		}
		events := load(t, db)
		end := events[len(events)-1]
		trace, _ := engine.Inspect(events)
		n := trace.Nodes[1]
		if !errors.Is(err, cause) || end.Kind != kind || len(end.Results) != 1 || end.Results[0].Invocation != 1 ||
			n.Status != status || n.EndedAt != end.At || n.DurationUs != end.At-events[1].At {
			t.Fatalf("canceled=%t: %v, trace=%+v", canceled, err, trace)
		}
	}
}

type refuseChildRegistration struct{ engine.History }

func (h refuseChildRegistration) Append(ctx context.Context, id string, version int, e engine.Event) error {
	if len(e.Children) != 0 {
		return engine.ErrCanceled
	}
	return h.History.Append(ctx, id, version, e)
}

func TestCanceledChildRegistration(t *testing.T) {
	db := journal(t)
	run := engine.Run{ID: "job", Definition: "test", History: refuseChildRegistration{db}}
	run.Steps = engine.Registry{"echo": engine.Step(func(ctx context.Context, i int) (int, error) {
		<-ctx.Done()
		return 0, ctx.Err()
	})}
	run.Children = func(context.Context, []engine.ChildRequest) ([]engine.Result, error) {
		t.Fatal("launched a child after cancellation")
		return nil, nil
	}
	_, err := run.Execute(t.Context(), func(results []engine.Result) (engine.Turn, error) {
		if results == nil {
			turn := batch(1)
			turn.Invocations = append(turn.Invocations, engine.Invocation{ID: 2, Kind: "timer", Name: "sleep"})
			turn.Commands = append(turn.Commands, engine.Command{ID: 2, Input: json.RawMessage(`0`)})
			return turn, nil
		}
		return engine.Turn{
			Changes:  engine.Changes{Invocations: []engine.Invocation{{ID: 3, Kind: "child", Name: "child"}, {ID: 4, Kind: "step", Name: "echo"}}},
			Commands: []engine.Command{{ID: 3, Input: json.RawMessage(`null`)}, {ID: 4, Input: json.RawMessage(`1`)}},
		}, nil
	})
	events := load(t, db)
	end := events[len(events)-1]
	if !errors.Is(err, engine.ErrCanceled) || end.Kind != engine.Canceled || len(end.Results) != 1 || end.Results[0].Invocation != 1 {
		t.Fatalf("expected only prior authorization to drain: %v %+v", err, end)
	}
}

func TestChildWaitRejectsLiveWorkspace(t *testing.T) {
	db := journal(t)
	run := engine.Run{ID: "job", Definition: "test", History: db}
	closed := 0
	run.Scopes = map[string]func() *engine.Scope{"workspace": func() *engine.Scope {
		return &engine.Scope{
			Steps: engine.Registry{"write": engine.Step(func(context.Context, int) (int, error) { return 1, nil })},
			Close: func() error { closed++; return nil },
		}
	}}
	run.Children = func(context.Context, []engine.ChildRequest) ([]engine.Result, error) { return nil, nil }
	for range 2 {
		_, err := run.Execute(t.Context(), func(results []engine.Result) (engine.Turn, error) {
			if results == nil {
				return engine.Turn{Changes: engine.Changes{Invocations: []engine.Invocation{
					{ID: 1, Kind: "pipeline", Name: "scope", Handler: "workspace"},
					{ID: 2, Kind: "step", Name: "write", Parent: 1},
				}}, Commands: []engine.Command{{ID: 2, Input: json.RawMessage(`1`)}}}, nil
			}
			return engine.Turn{
				Changes:  engine.Changes{Invocations: []engine.Invocation{{ID: 3, Kind: "child", Name: "child", Parent: 1}}},
				Commands: []engine.Command{{ID: 3, Input: results[0].Output}},
			}, nil
		})
		if err == nil || !strings.Contains(err.Error(), "live mutable workspace") || closed != 1 {
			t.Fatalf("suspension: %v, closed=%d", err, closed)
		}
		run.Resume, run.Children, run.Scopes = true, nil, nil
	}
}

func TestChildValidation(t *testing.T) {
	var turn engine.Turn
	addChild(&turn, "first", `true`)
	addChild(&turn, "second", `false`)
	run := engine.Run{ChildDepth: engine.MaxChildDepth, Children: func(context.Context, []engine.ChildRequest) ([]engine.Result, error) {
		t.Fatal("launched invalid request")
		return nil, nil
	}}
	if _, err := run.Execute(t.Context(), once(turn)); err == nil || !strings.Contains(err.Error(), "depth") {
		t.Fatal(err)
	}
	run.ChildDepth = 0
	for _, cmd := range []engine.Command{{Retry: &engine.Retry{Attempts: 2}}, {Options: &scheduler.Options{}}, {Recovery: "repeat"}} {
		cmd.ID, cmd.Input = 2, json.RawMessage(`false`)
		turn.Commands[1] = cmd
		if _, err := run.Execute(t.Context(), once(turn)); err == nil {
			t.Fatalf("accepted step metadata %+v", cmd)
		}
	}
	turn.Commands[1] = engine.Command{ID: 2, Input: json.RawMessage(`false`)}
	ok := engine.Result{Invocation: 1, Output: json.RawMessage(`true`)}
	for _, bad := range []engine.Result{
		ok, {Invocation: 3, Error: "unknown"}, {Invocation: 2, Output: json.RawMessage(`{`)},
		{Invocation: 2, Error: "failure", Attempt: 1}, {Invocation: 2, Error: "failure", RetryAt: 123},
		{Invocation: 2, Checkpoint: &engine.Checkpoint{}}, {Invocation: 2, Error: "failure", Output: json.RawMessage(`null`)},
	} {
		run.Children = func(context.Context, []engine.ChildRequest) ([]engine.Result, error) {
			return []engine.Result{ok, bad}, nil
		}
		_, err := run.Execute(t.Context(), func(results []engine.Result) (engine.Turn, error) {
			if results != nil {
				t.Fatalf("partial delivery for malformed batch: %+v", results)
			}
			return turn, nil
		})
		if err == nil {
			t.Fatalf("accepted invalid child result %+v", bad)
		}
	}
}
