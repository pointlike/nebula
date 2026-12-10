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
	return func(results []engine.Result) (engine.Turn, error) {
		if results == nil {
			return turn, nil
		}
		return engine.Turn{Output: results[0].Output}, nil
	}
}

func TestBoundedDispatchInRequestOrder(t *testing.T) {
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
	_, err := run.Execute(ctx, func(results []engine.Result) (engine.Turn, error) {
		if results == nil {
			return turn, nil
		}
		for i, result := range results {
			if string(result.Output) != strconv.Itoa(i) {
				t.Fatalf("result %d: %+v", i, result)
			}
		}
		return engine.Turn{Output: json.RawMessage("null")}, nil
	})
	if err != nil || started.Load() != 50 {
		t.Fatalf("started = %d, error = %v", started.Load(), err)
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
