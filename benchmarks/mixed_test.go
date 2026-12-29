package benchmarks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"nebula/internal/dashboard"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/orchestration"
	"nebula/internal/runs"
	"nebula/internal/scheduler"
)

const mixedRuns = 20

const mixedSource = `
	import { all, pipeline, step } from "@nebula/sdk"
	const resources = { cpu: 0.25 }
	const prepare = step<number, number>("prepare", { resources, concurrency: { group: "source", limit: 1 } })
	const build = step<number, number>("build", { resources })

	export default pipeline("mixed", async (run: number) => {
		const n = await prepare(run)
		return all([build(n), build(n + 1), build(n + 2), build(n + 3)])
	})
`

// One burst shares a four-slot scheduler and one SQLite writer. Both cases
// keep a build running in one slot so the same live detail is always available.
// runs/s ends at the last measured build, even if clients are still reading.
func BenchmarkMixed(b *testing.B) {
	program, err := orchestration.Compile("mixed.ts", mixedSource)
	if err != nil {
		b.Fatal(err)
	}
	load := 8
	if os.Getenv("NEBULA_BENCH_SCALE") == "large" {
		load = 50
	}
	for _, clients := range []int{0, load} {
		b.Run(fmt.Sprintf("clients=%d", clients), func(b *testing.B) {
			b.StopTimer()
			var builds, reads []time.Duration
			var perEndpoint [3][]time.Duration
			var elapsed time.Duration
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				runTimes := make([]time.Duration, mixedRuns)
				visits := make([][]time.Duration, clients)
				mixedBurst(b, program, runTimes, visits)
				elapsed += slices.Max(runTimes)
				builds = append(builds, runTimes...)
				for i, samples := range visits {
					if len(samples) != 3 {
						b.Fatalf("client %d completed %d of 3 dashboard reads", i, len(samples))
					}
					reads = append(reads, samples...)
					for i, elapsed := range samples {
						perEndpoint[i] = append(perEndpoint[i], elapsed)
					}
				}
			}
			p95 := func(samples []time.Duration) float64 {
				slices.Sort(samples)
				return float64(samples[(len(samples)*95-1)/100]) / float64(time.Millisecond)
			}
			b.ReportMetric(float64(len(builds))/elapsed.Seconds(), "runs/s")
			b.ReportMetric(p95(builds), "p95-run-ms")
			if len(reads) != 0 {
				b.ReportMetric(float64(len(reads))/float64(b.N), "reads/op")
				b.ReportMetric(p95(reads), "p95-read-ms")
				for i, name := range []string{"history", "detail", "logs"} {
					b.ReportMetric(p95(perEndpoint[i]), "p95-"+name+"-ms")
				}
			}
		})
	}
}

func mixedBurst(b *testing.B, program *orchestration.Program, runTimes []time.Duration, visits [][]time.Duration) {
	dir := b.TempDir()
	// Discard each database before the next iteration, even with a long benchtime.
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			b.Error(err)
		}
	}()
	ctx, cancel := context.WithTimeout(b.Context(), 30*time.Second)
	defer cancel()
	path := filepath.Join(dir, "runs.db")
	db, err := history.Open(ctx, path)
	if err != nil {
		b.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			b.Error(err)
		}
	}()
	handler := dashboard.Handler(runs.Service{Store: db}, path)
	live, release := make(chan struct{}), make(chan struct{})
	firstWrite := make(chan struct{})
	startReads := sync.OnceFunc(func() { close(firstWrite) })
	var preparing atomic.Bool
	var built [4 * (mixedRuns + 1)]atomic.Bool
	base := engine.Run{Parallelism: 4, History: db, Steps: engine.Registry{
		"prepare": engine.Step(func(ctx context.Context, n int) (int, error) {
			if preparing.Swap(true) {
				return 0, errors.New("overlapping source permits")
			}
			defer preparing.Store(false)
			run, id, attempt := engine.ObservedAttempt(ctx)
			line := runs.Log{ID: id, Attempt: attempt, At: time.Now().UnixMicro(), Stream: "stdout", Text: "prepared\n"}
			if err := db.AppendLogs(ctx, run, []runs.Log{line}); err != nil {
				return 0, err
			}
			if n != 0 {
				startReads()
			}
			return 4 * n, nil
		}),
		"build": engine.Step(func(ctx context.Context, n int) (int, error) {
			if n < 0 || n >= len(built) || built[n].Swap(true) {
				return 0, fmt.Errorf("unexpected or repeated build %d", n)
			}
			if n == 0 {
				close(live)
				select {
				case <-release:
				case <-ctx.Done():
					return 0, ctx.Err()
				}
			}
			return n + 1, nil
		}),
	}}
	if err := base.UseLocalScheduler(); err != nil {
		b.Fatal(err)
	}
	execute := func(i int) error {
		run := base
		run.ID = strconv.Itoa(i)
		out, err := program.Execute(ctx, json.RawMessage(run.ID), run)
		n := 4 * i
		want := fmt.Sprintf("[%d,%d,%d,%d]", n+1, n+2, n+3, n+4)
		if err != nil || string(out) != want {
			return fmt.Errorf("run %d: got %s, want %s: %v", i, out, want, err)
		}
		return nil
	}

	// The watched step holds one slot from durable authorization until
	// both the measured builds and their observers have drained.
	done := make(chan error, 1)
	go func() { done <- execute(0) }()
	select {
	case <-live:
	case err := <-done:
		b.Fatalf("watched run ended before the burst: %v", err)
	}

	var wg sync.WaitGroup
	var start time.Time
	gate := make(chan struct{})
	b.StartTimer()
	for i := range runTimes {
		wg.Go(func() {
			<-gate
			err := execute(i + 1)
			runTimes[i] = time.Since(start)
			if err != nil {
				b.Error(err)
				cancel()
			}
		})
	}
	// Launch the visits together after the first measured prepare writes
	// its log, so clients see more than the pre-existing watched run.
	for i := range visits {
		wg.Go(func() {
			select {
			case <-firstWrite:
			case <-ctx.Done():
				b.Error(ctx.Err())
				return
			}
			samples, err := mixedVisit(ctx, handler)
			if err != nil {
				b.Errorf("client %d: %v", i, err)
			}
			visits[i] = samples
		})
	}
	start = time.Now()
	close(gate)
	wg.Wait()
	b.StopTimer()
	close(release)
	if err := <-done; err != nil {
		b.Fatal(err)
	}

	list, err := db.List(ctx)
	if err != nil || len(list) != mixedRuns+1 {
		b.Fatalf("got %d journals, want %d: %v", len(list), mixedRuns+1, err)
	}
	for _, run := range list {
		logs, err := db.Logs(ctx, run.ID, 0)
		if err != nil || run.Status != "passed" || len(logs.Logs) != 1 || logs.Cursor != run.LogCursor {
			b.Fatalf("run %s: status %q, logs %d, cursor %d (listed %d): %v", run.ID, run.Status, len(logs.Logs), logs.Cursor, run.LogCursor, err)
		}
	}
	for i := range built {
		if !built[i].Load() {
			b.Fatalf("missing build %d", i)
		}
	}
	stats := base.Scheduler.Stats()
	if stats.Reservations != 5*(mixedRuns+1) || stats.Runs != 0 || stats.ActiveRuns != 0 ||
		stats.Active != 0 || stats.Ready != 0 || stats.Used != (scheduler.Resources{}) {
		b.Fatalf("expected five grants per run and an idle scheduler: %+v", stats)
	}
	// A leaked reference would still enforce the old group's limit of one.
	free, err := base.Scheduler.RestorePermit(scheduler.Concurrency{Group: "source", Limit: 2})
	if err != nil {
		b.Fatal(err)
	}
	free()
}

// Include the HTTP handler and client JSON decoding, without a network or browser.
func mixedVisit(ctx context.Context, h http.Handler) ([]time.Duration, error) {
	var page runs.Page
	var detail runs.Detail
	var logs runs.LogPage
	requests := []struct {
		path string
		dst  any
	}{
		{"/api/runs?history=1", &page},
		{"/api/run?id=0&limit=200", &detail},
		{"/api/logs?id=0", &logs},
	}
	samples := make([]time.Duration, 0, len(requests))
	for _, req := range requests {
		start := time.Now()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+req.path, nil))
		if w.Code != http.StatusOK {
			return nil, fmt.Errorf("%s: HTTP %d: %s", req.path, w.Code, w.Body)
		}
		if err := json.Unmarshal(w.Body.Bytes(), req.dst); err != nil {
			return nil, fmt.Errorf("%s: %w", req.path, err)
		}
		samples = append(samples, time.Since(start))
	}
	if len(page.Runs) < 2 || !slices.ContainsFunc(page.Runs, func(r runs.Summary) bool {
		return r.ID == "0" && r.EndedAt == 0 && r.LogCursor != 0
	}) {
		return nil, errors.New("missing watched build or measured runs from runs page")
	}
	if detail.EndedAt != 0 || len(detail.Nodes) != 7 || string(detail.Values[2].Output) != "0" {
		return nil, fmt.Errorf("live detail: status %q, %d nodes, prepare output %s", detail.Status, len(detail.Nodes), detail.Values[2].Output)
	}
	if len(logs.Logs) != 1 || logs.Logs[0].Text != "prepared\n" {
		return nil, fmt.Errorf("unexpected logs: %+v", logs)
	}
	return samples, nil
}
