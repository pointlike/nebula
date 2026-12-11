package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
)

func batch(size int) engine.Turn {
	var turn engine.Turn
	for i := range size {
		id := engine.ID(i + 1)
		turn.Invocations = append(turn.Invocations, engine.Invocation{ID: id, Name: "echo", Kind: "step"})
		turn.Commands = append(turn.Commands, engine.Command{ID: id, Input: json.RawMessage(strconv.Itoa(i))})
	}
	return turn
}

func once(turn engine.Turn) engine.Advance {
	var remaining int
	var output json.RawMessage
	return func(results []engine.Result) (engine.Turn, error) {
		if results == nil {
			remaining = len(turn.Commands)
			return turn, nil
		}
		for _, result := range results {
			if result.Invocation == turn.Commands[0].ID {
				output = result.Output
			}
		}
		remaining -= len(results)
		if remaining != 0 {
			return engine.Turn{}, nil
		}
		return engine.Turn{Output: output}, nil
	}
}

type replayHistory []engine.Event

func (h replayHistory) Load(context.Context, string) ([]engine.Event, error) { return h, nil }
func (replayHistory) Append(context.Context, string, int, engine.Event) error {
	return errors.New("unexpected append during replay")
}

func TestResultRequiresInvocationAndAttempt(t *testing.T) {
	db := journal(t)
	run := engine.Run{ID: "job", Definition: "test", History: db, Steps: engine.Registry{
		"echo": engine.Step(func(_ context.Context, i int) (int, error) { return i, nil }),
	}}
	turn := batch(1)
	if _, err := run.Execute(t.Context(), once(turn)); err != nil {
		t.Fatal(err)
	}
	events := load(t, db)
	run.Resume, run.History, run.Steps = true, replayHistory(events), nil
	r := &events[2].Results[0]
	for _, id := range []struct {
		invocation engine.ID
		attempt    int
	}{{0, 1}, {1, 0}, {1, 2}} {
		r.Invocation, r.Attempt = id.invocation, id.attempt
		if _, err := engine.Inspect(events); err == nil {
			t.Errorf("inspected invalid result %+v", id)
		}
		if _, err := run.Execute(t.Context(), once(turn)); err == nil {
			t.Errorf("replayed invalid result %+v", id)
		}
	}
}

func TestBoundedDispatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	turn := batch(50)
	var active, started atomic.Int32
	gate := make(chan struct{})
	run := engine.Run{Parallelism: 2, Steps: engine.Registry{
		"echo": engine.Step(func(ctx context.Context, i int) (int, error) {
			if active.Add(1) > 2 {
				t.Error("exceeded parallelism limit")
			}
			defer active.Add(-1)
			if started.Add(1) == 2 {
				close(gate)
			}
			select {
			case <-gate:
			case <-ctx.Done():
				return 0, ctx.Err()
			}
			return i, nil
		}),
	}}
	seen := map[engine.ID]bool{}
	_, err := run.Execute(ctx, func(results []engine.Result) (engine.Turn, error) {
		if results == nil {
			return turn, nil
		}
		for _, result := range results {
			if seen[result.Invocation] || string(result.Output) != strconv.Itoa(int(result.Invocation)-1) {
				t.Fatalf("duplicate or misdirected result: %+v", result)
			}
			seen[result.Invocation] = true
		}
		if len(seen) < len(turn.Commands) {
			return engine.Turn{}, nil
		}
		return engine.Turn{Output: json.RawMessage("null")}, nil
	})
	if err != nil || started.Load() != 50 {
		t.Fatalf("started = %d, error = %v", started.Load(), err)
	}
}

func TestCommitFailureStopsOutstandingWorkers(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db, err := history.Open(ctx, filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	started, stopped := make(chan struct{}), make(chan struct{})
	run := engine.Run{
		ID: "test", Definition: "v1", History: failCompletion{db}, Parallelism: 2,
		Steps: engine.Registry{"echo": engine.Step(func(ctx context.Context, i int) (int, error) {
			if i == 0 {
				close(started)
				<-ctx.Done()
				close(stopped)
				return 0, ctx.Err()
			}
			select {
			case <-started:
				return i, nil
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		})},
	}
	_, err = run.Execute(ctx, func(results []engine.Result) (engine.Turn, error) {
		if results != nil {
			t.Fatal("delivered an uncommitted outcome")
		}
		return batch(2), nil
	})
	if !errors.Is(err, diskError) || ctx.Err() != nil {
		t.Fatalf("expected prompt commit failure, got %v", err)
	}
	select {
	case <-stopped:
	default:
		t.Fatal("worker outlived Execute")
	}
}

func TestPrematureDispatchRejectsEntireBatch(t *testing.T) {
	run := engine.Run{Steps: engine.Registry{
		"echo": func(context.Context, json.RawMessage) (engine.Result, error) {
			t.Error("handler ran before its input was ready")
			return engine.Result{}, errors.New("unexpected invocation")
		},
	}}
	turn := batch(2)
	turn.Invocations[1].Data = []engine.ID{1}
	if _, err := run.Execute(t.Context(), once(turn)); err == nil {
		t.Fatal("expected dependency error")
	}
}

// Model a storage failure after an external side effect, before its outcome
// can be committed. A second process must never silently execute it again.
type failCompletion struct{ engine.History }

var diskError = errors.New("disk full")

func (s failCompletion) Append(ctx context.Context, id string, version int, e engine.Event) error {
	if e.Kind == engine.Completed {
		return diskError
	}
	return s.History.Append(ctx, id, version, e)
}

func TestAmbiguousEffectAndDivergentReplay(t *testing.T) {
	ctx := t.Context()
	db, err := history.Open(ctx, filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	calls := 0
	run := engine.Run{
		ID: "demo", Definition: "v1", History: failCompletion{db},
		Steps: engine.Registry{"echo": engine.Step(func(_ context.Context, i int) (int, error) {
			calls++
			return i, nil
		})},
	}
	turn := batch(1)
	if _, err := run.Execute(ctx, once(turn)); !errors.Is(err, diskError) {
		t.Fatalf("expected commit failure, got %v", err)
	}
	run.History = db
	if _, err := run.Execute(ctx, once(turn)); !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("duplicate start: %v", err)
	}
	run.Resume = true
	if _, err := run.Execute(ctx, once(turn)); !errors.Is(err, engine.ErrIndeterminate) {
		t.Fatalf("ambiguous dispatch: %v", err)
	}
	turn.Commands[0].Input = json.RawMessage("42")
	if _, err := run.Execute(ctx, once(turn)); !errors.Is(err, engine.ErrDiverged) {
		t.Fatalf("changed command: %v", err)
	}
	if calls != 1 {
		t.Fatalf("effect ran %d times", calls)
	}
}

func TestStep2RejectsMalformedInputs(t *testing.T) {
	handler := engine.Step2(func(context.Context, string, int) (bool, error) {
		t.Fatal("invalid input reached the handler")
		return false, nil
	})
	for _, input := range []string{`null`, `{}`, `[]`, `["x"]`, `["x",1,2]`, `[1,"x"]`} {
		if _, err := handler(t.Context(), json.RawMessage(input)); err == nil {
			t.Errorf("accepted %s", input)
		}
	}
}

func BenchmarkExecute(b *testing.B) {
	for _, size := range []int{1, 64} {
		for _, durable := range []bool{false, true} {
			b.Run(fmt.Sprintf("steps=%d/sqlite=%t", size, durable), func(b *testing.B) {
				advance := once(batch(size))
				run := engine.Run{Parallelism: 4, Definition: "bench", Steps: engine.Registry{
					"echo": func(_ context.Context, input json.RawMessage) (engine.Result, error) {
						return engine.Result{Output: input}, nil
					},
				}}
				if durable {
					db, err := history.Open(b.Context(), filepath.Join(b.TempDir(), "history.db"))
					if err != nil {
						b.Fatal(err)
					}
					defer db.Close()
					run.History = db
				}
				b.ReportAllocs()
				for i := 1; b.Loop(); i++ {
					if durable {
						run.ID = strconv.Itoa(i)
					}
					if _, err := run.Execute(b.Context(), advance); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
