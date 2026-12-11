package orchestration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"

	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/orchestration"
)

// Keep the bundle, step payloads and ordered output identical across shapes.
const benchmarkSource = `
	import { all, map, pipeline, step } from "@nebula/sdk"
	const increment = step<number, number>("increment")
	type Input = { shape: "Sequential" | "Parallel" | "Map8" | "Map64", items: number[] }
	export default pipeline("bench", async ({ shape, items }: Input) => {
		switch (shape) {
			case "Sequential":
				const results: number[] = []
				for (const item of items) results.push(await increment(item))
				return results
			case "Parallel":
				return all(items.map(item => increment(item)))
			case "Map8":
			case "Map64":
				return map(items, { concurrency: shape === "Map8" ? 8 : 64 }, item => increment(item))
		}
	})
`

func BenchmarkOrchestration(b *testing.B) {
	compile := func(b *testing.B) *orchestration.Program {
		p, err := orchestration.Compile("bench.ts", benchmarkSource)
		if err != nil {
			b.Fatal(err)
		}
		return p
	}
	b.Run("Compile", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			compile(b)
		}
		b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "compiles/s")
	})

	// Execute always creates a fresh VM. An empty pipeline isolates that
	// per-run cost, including SDK initialization and the engine round trip.
	p := compile(b)
	b.Run("Startup", func(b *testing.B) {
		input := json.RawMessage(`{"shape":"Sequential","items":[]}`)
		b.ReportAllocs()
		for b.Loop() {
			out, err := p.Run(b.Context(), input, nil)
			if err != nil || string(out) != "[]" {
				b.Fatalf("startup: output %s, error %v", out, err)
			}
		}
		b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "runs/s")
	})

	large := os.Getenv("NEBULA_BENCH_SCALE") == "large"
	for _, workload := range []struct {
		shape        string
		local, large int
	}{
		{"Sequential", 100, 10_000},
		{"Parallel", 1_000, 100_000},
		{"Map8", 1_000, 100_000},
		{"Map64", 1_000, 100_000},
	} {
		for _, n := range []int{workload.local, workload.large} {
			if n == workload.large && !large {
				continue
			}
			b.Run(fmt.Sprintf("%s/steps=%d", workload.shape, n), func(b *testing.B) {
				benchmarkRuns(b, p, workload.shape, n)
			})
		}
	}
}

func benchmarkRuns(b *testing.B, p *orchestration.Program, shape string, n int) {
	items, results := make([]int, n), make([]int, n)
	for i := range items {
		items[i], results[i] = i, i+1
	}
	input, err := json.Marshal(map[string]any{"shape": shape, "items": items})
	if err != nil {
		b.Fatal(err)
	}
	want, err := json.Marshal(results)
	if err != nil {
		b.Fatal(err)
	}

	measure := func(b *testing.B, store engine.History, replay bool) {
		var effects atomic.Int64
		run := engine.Run{History: store, Parallelism: 8, Steps: engine.Registry{
			"increment": engine.Step(func(_ context.Context, x int) (int, error) {
				effects.Add(1)
				return x + 1, nil
			}),
		}}
		execute := func(wantEffects int) {
			out, err := p.Execute(b.Context(), input, run)
			if err != nil {
				b.Fatal(err)
			}
			if !bytes.Equal(out, want) {
				b.Fatalf("expected ordered results 1..%d, got %.100s", n, out)
			}
			if got := effects.Swap(0); got != int64(wantEffects) {
				b.Fatalf("got %d effects, want %d", got, wantEffects)
			}
		}

		wantEffects := n
		if replay {
			// Seed once and keep the handler registered to catch repeated work.
			run.ID = "completed"
			execute(n)
			run.Resume, wantEffects = true, 0
			runtime.GC() // Drop the seed VM before measuring its replay.
		}
		// The engine's owner is the only writer. Count actual journal writes
		// rather than assuming a fixed number of completions per turn.
		journal := countingJournal{History: store}
		if store != nil {
			run.History = &journal
		}
		b.ReportAllocs()
		for i := 1; b.Loop(); i++ {
			if store != nil && !replay {
				run.ID = strconv.Itoa(i)
			}
			execute(wantEffects)
		}
		b.ReportMetric(float64(n), "steps/op")
		b.ReportMetric(float64(n)*float64(b.N)/b.Elapsed().Seconds(), "steps/s")
		if replay && journal.writes != 0 {
			b.Fatalf("completed replay appended %d events", journal.writes)
		}
		if !replay && store != nil {
			b.ReportMetric(float64(journal.writes)/float64(b.N), "commits/op")
		}
	}

	b.Run("Memory/Live", func(b *testing.B) { measure(b, nil, false) })
	b.Run("Memory/Replay", func(b *testing.B) { measure(b, new(benchmarkHistory), true) })
	b.Run("SQLite/Live", func(b *testing.B) { measure(b, benchmarkSQLite(b), false) })
	b.Run("SQLite/Replay", func(b *testing.B) { measure(b, benchmarkSQLite(b), true) })
}

type countingJournal struct {
	engine.History
	writes int
}

func (j *countingJournal) Append(ctx context.Context, id string, version int, event engine.Event) error {
	j.writes++
	return j.History.Append(ctx, id, version, event)
}

// A single completed run, replayed directly from the engine's immutable events.
type benchmarkHistory []engine.Event

func (h *benchmarkHistory) Load(context.Context, string) ([]engine.Event, error) {
	return *h, nil
}

func (h *benchmarkHistory) Append(_ context.Context, _ string, version int, event engine.Event) error {
	if version != len(*h) {
		return engine.ErrConflict
	}
	*h = append(*h, event)
	return nil
}

func benchmarkSQLite(b *testing.B) *history.SQLite {
	db, err := history.Open(b.Context(), filepath.Join(b.TempDir(), "history.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := db.Close(); err != nil {
			b.Error(err)
		}
	})
	return db
}
