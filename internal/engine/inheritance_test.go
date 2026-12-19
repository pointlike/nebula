package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"nebula/internal/engine"
	"nebula/internal/environment"
	"nebula/internal/resource"
	"nebula/internal/scheduler"
)

func recordSource(t *testing.T, db engine.History, turn engine.Turn) {
	t.Helper()
	run := engine.Run{
		ID: "source", Definition: "test", History: db, Private: true,
		Steps: engine.Registry{"echo": func(_ context.Context, b json.RawMessage) (engine.Result, error) {
			return engine.Result{Output: b, Cache: &engine.CacheInfo{Status: "hit"}, Usage: &resource.Usage{CPUUs: 42}}, nil
		}},
	}
	if _, err := run.Execute(t.Context(), once(turn)); err != nil {
		t.Fatal(err)
	}
}

func selectedStep(id engine.ID) *engine.Rerun {
	return &engine.Rerun{Source: "source", Root: "source", Mode: "selected", Steps: []engine.ID{id}}
}

func TestInheritedOrderAndDivergence(t *testing.T) {
	db := journal(t)
	turn := batch(3)
	// Demand order and delivery order can differ. The first resolved
	// promise can decide which branch the orchestration takes.
	turn.Commands[0], turn.Commands[2] = turn.Commands[2], turn.Commands[0]
	run := engine.Run{History: db, Definition: "test", Parallelism: 1, ID: "source",
		Steps: engine.Registry{"echo": func(_ context.Context, b json.RawMessage) (engine.Result, error) {
			return engine.Result{Output: b}, nil
		}}}
	if _, err := run.Execute(t.Context(), once(turn)); err != nil {
		t.Fatal(err)
	}
	turn.Commands[0], turn.Commands[2] = turn.Commands[2], turn.Commands[0]
	run.ID, run.Rerun = "job", selectedStep(2)
	var delivered []engine.ID
	next := once(turn)
	advance := func(results []engine.Result) (engine.Turn, error) {
		for _, r := range results {
			delivered = append(delivered, r.Invocation)
		}
		return next(results)
	}
	for range 2 {
		delivered = nil
		if _, err := run.Execute(t.Context(), advance); err != nil || !slices.Equal(delivered, []engine.ID{3, 1, 2}) {
			t.Fatalf("delivery order %v: %v", delivered, err)
		}
		run.Resume, run.Rerun = true, nil
	}
	// A changed input makes later matching IDs ambiguous. A restart
	// between those turns must reach the same decision.
	turn.Commands[0].Input = json.RawMessage("42")
	run.ID, run.Resume, run.Rerun = "changed", false, selectedStep(2)
	advance = func(results []engine.Result) (engine.Turn, error) {
		if results == nil {
			return engine.Turn{Changes: turn.Changes, Commands: turn.Commands[:1]}, nil
		}
		if results[0].Invocation == 1 {
			return engine.Turn{Commands: turn.Commands[1:]}, nil
		}
		if results[len(results)-1].Invocation == 3 {
			return engine.Turn{Output: results[len(results)-1].Output}, nil
		}
		return engine.Turn{}, nil
	}
	run.History = fault{History: db, after: engine.Completed}
	if _, err := run.Execute(t.Context(), advance); !errors.Is(err, diskError) {
		t.Fatalf("missed crash: %v", err)
	}
	run.History, run.Resume, run.Rerun = db, true, nil
	if _, err := run.Execute(t.Context(), advance); err != nil {
		t.Fatal(err)
	}
	events, err := db.Load(t.Context(), "changed")
	if err != nil {
		t.Fatal(err)
	}
	trace, err := engine.Inspect(events)
	if err != nil || trace.Nodes[2].CompletedAttempts != 1 {
		t.Fatalf("incorrect reuse after divergence: %+v, %v", trace.Nodes, err)
	}
}

func TestInheritedBatchCrashRetryAndReplay(t *testing.T) {
	db := journal(t)
	turn := batch(3)
	for i := range turn.Commands {
		turn.Commands[i].Retry = &engine.Retry{Attempts: 2, Jitter: true}
		turn.Commands[i].Options = &scheduler.Options{TimeoutMs: 2000, QueueTimeoutMs: 3000}
	}
	recordSource(t, db, turn)
	run := scheduled(t, fault{History: db, after: engine.Ready}, "remote")
	run.Rerun = selectedStep(2)
	var attempts atomic.Int32
	run.Offer = func(_ context.Context, a engine.Assignment) (engine.Reservation, error) {
		if a.Invocation != 2 || string(a.Input) != "1" {
			t.Errorf("inherited command reached placement: %+v", a)
		}
		return engine.Reservation{Start: func(context.Context, json.RawMessage) (engine.Result, error) {
			if attempts.Add(1) == 1 {
				return engine.Result{}, errors.New("retry")
			}
			return engine.Result{Output: json.RawMessage("11")}, nil
		}}, nil
	}
	if _, err := run.Execute(t.Context(), once(turn)); !errors.Is(err, diskError) {
		t.Fatalf("missed crash: %v", err)
	}
	events := load(t, db)
	if len(events) != 2 || len(events[1].Reused) != 2 || len(events[1].Results) != 2 ||
		len(events[1].Attempts) != 1 || events[1].Attempts[0].Invocation != 2 || run.Scheduler.Stats().Reservations != 0 {
		t.Fatalf("incomplete ready checkpoint: %+v", events)
	}
	run.Resume, run.Rerun, run.History = true, nil, db
	var order []engine.ID
	for range 2 {
		var got []engine.ID
		out, err := run.Execute(t.Context(), func(results []engine.Result) (engine.Turn, error) {
			if results == nil {
				return turn, nil
			}
			for _, r := range results {
				got = append(got, r.Invocation)
				if r.Invocation == 2 {
					if r.Attempt != 2 || string(r.Output) != "11" {
						t.Fatalf("physical attempt: %+v", r)
					}
					continue
				}
				if r.Attempt != 0 || r.Timing != nil || r.Cache != nil || r.Usage != nil ||
					string(r.Output) != string(turn.Commands[r.Invocation-1].Input) {
					t.Fatalf("unexpected inherited result: %+v", r)
				}
			}
			if len(got) == 3 {
				return engine.Turn{Output: json.RawMessage("true")}, nil
			}
			return engine.Turn{}, nil
		})
		if err != nil || string(out) != "true" || len(got) != 3 || got[2] != 2 || got[0] == got[1] ||
			attempts.Load() != 2 || order != nil && !slices.Equal(got, order) {
			t.Fatalf("out=%s err=%v attempts=%d delivery=%v, prior=%v", out, err, attempts.Load(), got, order)
		}
		order = got
		events = load(t, db)
		if run.Scheduler != nil && run.Scheduler.Stats().Reservations != 2 {
			t.Fatalf("unexpected reservations: %+v", run.Scheduler.Stats())
		}
		run.History, run.Scheduler, run.Steps, run.Offer = replayHistory(events), nil, nil, nil
	}
	tr, err := engine.Inspect(events)
	if err != nil || !tr.Rerun.Equal(selectedStep(2)) || tr.Nodes[1].CompletedAttempts != 2 {
		t.Fatalf("trace=%+v err=%v", tr, err)
	}
	for _, n := range []engine.Node{tr.Nodes[0], tr.Nodes[2]} {
		if n.Status != "passed" || n.ReusedFrom != n.ID || n.Attempts != 0 || n.CompletedAttempts != 0 ||
			n.Agent != "" || n.AuthorizedAt != 0 || n.QueuedAt != 0 || n.Timing != nil || n.Usage != nil ||
			n.Cache != nil || len(n.History) != 0 {
			t.Fatalf("fabricated execution: %+v", n)
		}
	}
	turn.Commands[0].Options.TimeoutMs++
	if _, err := run.Execute(t.Context(), once(turn)); !errors.Is(err, engine.ErrDiverged) {
		t.Fatalf("accepted modified inherited command: %v", err)
	}
	events[1].Results[0].Attempt = 1
	if _, err := engine.Inspect(events); err == nil {
		t.Fatal("accepted a physical attempt for an inherited result")
	}
}

func TestInheritanceCopiesCheckpointsAndTrustedExports(t *testing.T) {
	db := journal(t)
	first := batch(2)
	first.Invocations[0].Handler = "snapshot"
	first.Invocations[1].Name, first.Invocations[1].Handler = "snapshot", "echo"
	digest := "sha256:" + strings.Repeat("a", 64)
	fake := "sha256:" + strings.Repeat("b", 64)
	for i, d := range []string{digest, fake} {
		first.Commands[i].Input = json.RawMessage(` {"kind":"tree","size":42,"digest":"` + d + `"} `)
	}
	advance := func() engine.Advance {
		pending := 2
		return func(results []engine.Result) (engine.Turn, error) {
			if results == nil {
				return first, nil
			}
			if pending == 0 {
				return engine.Turn{Output: results[0].Output}, nil
			}
			pending -= len(results)
			if pending != 0 {
				return engine.Turn{}, nil
			}
			return buildTurn(3, "echo", nil), nil
		}
	}
	var calls atomic.Int32
	handler := func(_ context.Context, b json.RawMessage) (engine.Result, error) {
		calls.Add(1)
		return engine.Result{Output: b}, nil
	}
	run := engine.Run{History: db, Definition: "test", Private: true, Steps: engine.Registry{"snapshot": handler, "echo": handler}}
	for i, id := range []string{"source", "job", "next"} {
		run.ID = id
		if _, err := run.Execute(t.Context(), advance()); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if calls.Load() != int32(3+i) || !db.HasExport(t.Context(), id, digest) || db.HasExport(t.Context(), id, fake) {
			t.Fatalf("%s: incorrect execution or artifact provenance, calls=%d", id, calls.Load())
		}
		if i != 0 {
			events, err := db.LoadRerun(t.Context(), id)
			if err != nil || len(events[1].Attempts) != 0 || len(events[1].Results) != 2 {
				t.Fatalf("%s: inherited delivery %v %v", id, events, err)
			}
			for j, a := range events[1].StepCommands() {
				if string(a.Input) != string(first.Commands[j].Input) {
					t.Fatalf("lost private input of inherited command %d", a.Invocation)
				}
			}
			for _, result := range events[1].Results {
				if result.Checkpoint == nil || string(result.Output) != string(first.Commands[result.Invocation-1].Input) {
					t.Fatalf("invalid copied checkpoint: %+v", result)
				}
			}
		}
		run.Rerun = selectedStep(3)
		run.Rerun.Source = id
	}
}

func TestInheritedContinuationAddsWorkAlongsideReadySibling(t *testing.T) {
	db := journal(t)
	turn := batch(2)
	recordSource(t, db, turn)
	run := engine.Run{
		ID: "job", Definition: "test", History: db, Parallelism: 2, Rerun: selectedStep(2),
		Steps: engine.Registry{"echo": func(ctx context.Context, b json.RawMessage) (engine.Result, error) {
			_, id, attempt := engine.ObservedAttempt(ctx)
			if id != 2 && id != 3 || attempt != 1 {
				t.Errorf("unexpected execution %d/%d", id, attempt)
			}
			return engine.Result{Output: b}, nil
		}},
	}
	for range 2 {
		seen := map[engine.ID]bool{}
		_, err := run.Execute(t.Context(), func(results []engine.Result) (engine.Turn, error) {
			if results == nil {
				return turn, nil
			}
			for _, r := range results {
				if seen[r.Invocation] || r.Error != "" {
					t.Fatalf("duplicate or failed delivery: %+v", r)
				}
				seen[r.Invocation] = true
			}
			if len(seen) == 1 && seen[1] {
				work := buildTurn(3, "echo", nil)
				work.Invocations[0].Data = []engine.ID{1}
				return work, nil
			}
			if len(seen) == 3 {
				return engine.Turn{Output: json.RawMessage("true")}, nil
			}
			return engine.Turn{}, nil
		})
		if err != nil || len(seen) != 3 {
			t.Fatalf("seen=%v err=%v", seen, err)
		}
		run.Resume, run.Steps = true, nil
	}
}

func TestInheritanceKeepsPhysicalQueueAge(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := journal(t)
		turn := batch(2)
		for i := range turn.Commands {
			turn.Commands[i].Options = &scheduler.Options{QueueTimeoutMs: 1000}
		}
		recordSource(t, db, turn)
		run := scheduled(t, fault{History: db, after: engine.Ready}, "local")
		run.Rerun = selectedStep(2)
		if _, err := run.Execute(t.Context(), once(turn)); !errors.Is(err, diskError) {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Second)
		run.History, run.Resume = db, true
		run.OnAttempt = func(string, int) func(string) {
			t.Error("expired or inherited work started")
			return nil
		}
		for range 2 {
			out, err := run.Execute(t.Context(), once(turn))
			if err != nil || string(out) != "0" {
				t.Fatalf("queue recovery: %s %v", out, err)
			}
		}
		tr, _ := engine.Inspect(load(t, db))
		if n := tr.Nodes[1]; n.Failure == nil || n.Failure.Kind != "queue-timeout" || n.CompletedAttempts != 0 ||
			tr.Nodes[0].QueueUs != 0 || tr.Nodes[0].ReusedFrom != 1 {
			t.Fatalf("incorrect queue accounting: %+v", tr.Nodes)
		}
	})
}

func TestInheritedEnvironmentWithTimerAndPhysicalStep(t *testing.T) {
	db := journal(t)
	turn := batch(3)
	turn.Invocations[1].Kind, turn.Commands[1].Input = "timer", json.RawMessage("0")
	for _, i := range []int{0, 2} {
		turn.Invocations[i].Handler = "exec"
		turn.Commands[i].Options = tools()
	}
	turn.Commands[2].Options.Environment.Name = "other"
	var starts atomic.Int32
	run := engine.Run{
		ID: "source", Definition: "test", History: db,
		ResolveEnvironment: func(context.Context, environment.Spec, scheduler.Requirements) (environment.Pin, error) {
			return hostPin(), nil
		},
		Steps: engine.Registry{"exec": func(ctx context.Context, b json.RawMessage) (engine.Result, error) {
			starts.Add(1)
			return engine.Result{Output: b}, nil
		}},
	}
	if _, err := run.Execute(t.Context(), once(turn)); err != nil {
		t.Fatal(err)
	}
	run.ID, run.Rerun = "job", selectedStep(3)
	for range 2 {
		out, err := run.Execute(t.Context(), once(turn))
		if err != nil || string(out) != "0" || starts.Load() != 3 {
			t.Fatalf("out=%s starts=%d err=%v", out, starts.Load(), err)
		}
		run.Resume, run.Steps, run.ResolveEnvironment = true, nil, nil
	}
}

func TestCancelAfterInheritance(t *testing.T) {
	db := journal(t)
	turn := batch(2)
	recordSource(t, db, turn)
	run := scheduled(t, db, "local")
	run.Rerun = selectedStep(2)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err := run.Execute(ctx, func(results []engine.Result) (engine.Turn, error) {
		if results == nil {
			return turn, nil
		}
		cancel()
		return engine.Turn{}, nil
	})
	tr, _ := engine.Inspect(load(t, db))
	if !errors.Is(err, context.Canceled) || tr.Status != engine.Canceled || tr.Nodes[0].ReusedFrom != 1 ||
		tr.Nodes[1].Status != engine.Canceled || tr.Nodes[1].CompletedAttempts != 0 || run.Scheduler.Stats().Reservations != 0 {
		t.Fatalf("cancellation: %+v %v", tr, err)
	}
}
