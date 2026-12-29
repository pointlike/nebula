package engine_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"nebula/internal/engine"
)

type seedHistory struct{ replayHistory }

func (h *seedHistory) Append(_ context.Context, _ string, version int, event engine.Event) error {
	if version != len(h.replayHistory) {
		return engine.ErrConflict
	}
	h.replayHistory = append(h.replayHistory, event)
	return nil
}

// Replay a fixed number of tiny commands from memory. Vary how many
// invocations were declared per turn, keeping the Go adapter work small.
func BenchmarkReplayCommands(b *testing.B) {
	const steps = 1000
	for _, width := range []int{1, steps} {
		b.Run(fmt.Sprintf("steps=%d/width=%d", steps, width), func(b *testing.B) {
			all := batch(steps)
			var done int
			next := func(results []engine.Result) (engine.Turn, error) {
				if results == nil {
					done = 0
				}
				for _, r := range results {
					if string(r.Output) != string(all.Commands[r.Invocation-1].Input) {
						b.Fatalf("wrong result for invocation %d: %s", r.Invocation, r.Output)
					}
				}
				done += len(results)
				if done == steps {
					return engine.Turn{Output: json.RawMessage("null")}, nil
				}
				if done%width != 0 {
					return engine.Turn{}, nil
				}
				return engine.Turn{
					Changes:  engine.Changes{Invocations: all.Invocations[done : done+width]},
					Commands: all.Commands[done : done+width],
				}, nil
			}

			var seed seedHistory
			run := engine.Run{ID: "job", Definition: "bench", History: &seed, Parallelism: 4, Steps: engine.Registry{
				"echo": func(_ context.Context, input json.RawMessage) (engine.Result, error) {
					return engine.Result{Output: input}, nil
				},
			}}
			if _, err := run.Execute(b.Context(), next); err != nil {
				b.Fatal(err)
			}
			run.Resume, run.History, run.Steps = true, seed.replayHistory, nil
			b.ReportAllocs()
			for b.Loop() {
				if _, err := run.Execute(b.Context(), next); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
