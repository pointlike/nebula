package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/runs"
)

func historyScales(local []int, large int) []int {
	if os.Getenv("NEBULA_BENCH_SCALE") == "large" {
		return append(local, large)
	}
	return local
}

const (
	buildOutput = `"build-abc123"`
	seedRunID   = "run-00000000"
	waitVersion = 5 // start, dispatch, completion, signal registration, suspension
)

// A standalone pipeline with a cheap Go step and an optional external signal.
// The engine writes real dispatches, previews and private checkpoints. The
// resume adapter needs only the definition, rather than a full source bundle.
func buildRun(db *Store) engine.Run {
	return engine.Run{
		History: db, Definition: "build-v1",
		Steps: engine.Registry{"build": engine.Step(func(_ context.Context, revision string) (string, error) {
			return "build-" + revision, nil
		})},
	}
}

func buildWorkflow(wait bool) engine.Advance {
	var output json.RawMessage
	return func(results []engine.Result) (engine.Turn, error) {
		var turn engine.Turn
		if results == nil {
			turn.Invocations = []engine.Invocation{
				{ID: 1, Kind: "pipeline", Name: "release"},
				{ID: 2, Kind: "step", Name: "build", Parent: 1},
			}
			turn.Commands = []engine.Command{{ID: 2, Input: json.RawMessage(`"abc123"`)}}
			return turn, nil
		}
		if results[0].Invocation == 2 {
			output = results[0].Output
			if wait {
				turn.Invocations = []engine.Invocation{{ID: 3, Kind: "signal", Name: "published", Parent: 1, Control: []engine.ID{2}}}
				turn.Commands = []engine.Command{{ID: 3, Input: json.RawMessage(`{"key":"release","timeoutMs":86400000}`)}}
				return turn, nil
			}
		} else if string(results[0].Output) != `{"status":"received","data":true}` {
			return turn, fmt.Errorf("unexpected signal: %s", results[0].Output)
		}
		turn.Settled = []engine.Settlement{{ID: 1, Status: "passed"}}
		turn.Output = output
		return turn, nil
	}
}

// Logical main database pages, including committed pages still in the WAL.
// This excludes journal file overhead and does not measure physical I/O.
func databaseBytes(b *testing.B, db *Store) int64 {
	b.Helper()
	var size int64
	if err := db.db.QueryRowContext(b.Context(), `SELECT page_count * page_size FROM pragma_page_count, pragma_page_size`).Scan(&size); err != nil {
		b.Fatal(err)
	}
	return size
}

// One op is a simultaneous burst on the service's shared WAL/FULL adapter.
// Latency is per run, from release of the burst through the terminal commit,
// including queueing. Report nearest ranks across all bursts.
func BenchmarkSQLiteConcurrentRuns(b *testing.B) {
	for _, concurrency := range historyScales([]int{1, 16, 100}, 1000) {
		b.Run(fmt.Sprintf("concurrency=%d", concurrency), func(b *testing.B) {
			db := statsDB(b, filepath.Join(b.TempDir(), "runs.db"))
			// A saturated writer can queue for longer than the engine's
			// five-second commit grace period for cancelable executions.
			ctx := context.WithoutCancel(b.Context())
			base := buildRun(db)
			before := databaseBytes(b, db)
			latency := make([]time.Duration, concurrency*b.N)
			b.ReportAllocs()
			b.ResetTimer()
			for wave := range b.N {
				var wg sync.WaitGroup
				var start time.Time
				gate := make(chan struct{})
				for i := range concurrency {
					index := wave*concurrency + i
					wg.Go(func() {
						run := base
						run.ID = fmt.Sprintf("run-%08d", index)
						<-gate
						out, err := run.Execute(ctx, buildWorkflow(false))
						latency[index] = time.Since(start)
						if err != nil || string(out) != buildOutput {
							b.Errorf("%s: output %s: %v", run.ID, out, err)
						}
					})
				}
				start = time.Now()
				close(gate)
				wg.Wait()
			}
			b.StopTimer()
			var completed int
			err := db.db.QueryRowContext(ctx, `SELECT count(*) FROM events
				WHERE seq=4 AND json_extract(CAST(body AS TEXT),'$.kind')='finished'`).Scan(&completed)
			if err != nil || completed != len(latency) {
				b.Fatalf("persisted %d of %d runs: %v", completed, len(latency), err)
			}
			b.ReportMetric(float64(completed), "samples")
			b.ReportMetric(float64(completed)/b.Elapsed().Seconds(), "runs/s")
			b.ReportMetric(float64(databaseBytes(b, db)-before)/float64(completed), "growth-B/run")
			slices.Sort(latency)
			for _, p := range []int{50, 95, 99} {
				d := latency[(len(latency)*p-1)/100]
				b.ReportMetric(float64(d)/float64(time.Millisecond), fmt.Sprintf("p%d-ms/run", p))
			}
		})
	}
}

// Seed once per population, outside the measured operations. Copies share
// timestamps, payloads and (for waits) a future deadline. Only run IDs vary.
// The SQL copies the engine's exact rows in bounded transactions so neither
// the temporary ID set nor an uncheckpointed transaction grows with scale.
func seedHistory(b *testing.B, n int, suspended bool) (*Store, int64) {
	b.Helper()
	db := statsDB(b, filepath.Join(b.TempDir(), "runs.db"))
	run := buildRun(db)
	run.ID = seedRunID
	if suspended {
		run.Definition = "release-v1"
		run.ResumeKey = "host"
		run.ResumeData = func() ([]byte, error) { return []byte(run.Definition), nil }
	}
	out, err := run.Execute(b.Context(), buildWorkflow(suspended))
	var deadline int64
	if suspended {
		var waiting *engine.WaitingError
		if !errors.As(err, &waiting) {
			b.Fatalf("expected suspension: %v", err)
		}
		deadline = waiting.WakeAt
	} else if err != nil || string(out) != buildOutput {
		b.Fatalf("build output %s: %v", out, err)
	}
	if _, err := db.db.ExecContext(b.Context(), `CREATE TEMP TABLE copies(id TEXT)`); err != nil {
		b.Fatal(err)
	}
	const batch = 4096
	for first := 1; first < n; first += batch {
		copyRuns(b, db, first, min(first+batch, n))
	}
	return db, deadline
}

func copyRuns(b *testing.B, db *Store, first, end int) {
	b.Helper()
	ctx := b.Context()
	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		b.Fatal(err)
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `
		DELETE FROM copies;
		WITH RECURSIVE n(i) AS (SELECT ?2 UNION ALL SELECT i+1 FROM n WHERE i+1<?3)
		INSERT INTO copies SELECT printf('run-%08d',i) FROM n;
		INSERT INTO events SELECT id,seq,body FROM copies CROSS JOIN events WHERE run=?1;
		INSERT INTO previews SELECT id,seq,value FROM copies CROSS JOIN previews WHERE run=?1;
		INSERT INTO checkpoints SELECT id,seq,value FROM copies CROSS JOIN checkpoints WHERE run=?1;
		INSERT INTO wakeups SELECT id,seq,ready,profile,metadata FROM copies CROSS JOIN wakeups WHERE run=?1;
		INSERT INTO signals(run,name,key,invocation,registered,deadline)
			SELECT copies.id,name,key,invocation,registered,deadline
			FROM copies CROSS JOIN signals WHERE run=?1`, seedRunID, first, end)
	if err != nil {
		b.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
}

// Walk the full key space with a stride coprime to the population sizes.
func historyID(i, n int) string {
	return fmt.Sprintf("run-%08d", (n/2+i*7919)%n)
}

// Exercise the live dashboard query with interleaved catalog history. Each
// project owns every tenth run, so a scoped window spans 500 ordered keys.
func BenchmarkScopedHistory(b *testing.B) {
	const n = 10_000
	db, _ := seedHistory(b, n, false)
	if _, err := db.db.ExecContext(b.Context(), `INSERT INTO pipeline_runs
		SELECT run,'project-'||substr(run,-1),'build','rev',X'00' FROM events WHERE seq=1`); err != nil {
		b.Fatal(err)
	}
	for _, test := range []struct {
		name  string
		scope *runs.Scope
		last  string
	}{
		{"admin", nil, "run-00009950"},
		{"all-catalog", &runs.Scope{Projects: []string{"*"}}, "run-00009950"},
		{"pipeline", &runs.Scope{Pipelines: []string{"project-9/build"}}, "run-00009509"},
	} {
		b.Run(test.name, func(b *testing.B) {
			q := runs.PageQuery{Limit: 50, Scope: test.scope}
			b.ReportAllocs()
			for b.Loop() {
				page, err := db.Page(b.Context(), q)
				if err != nil || len(page.Runs) != 50 || page.Next == nil || page.Next.ID != test.last {
					b.Fatalf("scoped page: %d rows, next %+v, %v", len(page.Runs), page.Next, err)
				}
			}
		})
	}
}

// The only failure predates all completed catalog runs. Its standalone
// journal has no synchronous outcome, just like older catalog journals.
func BenchmarkHistoryStatus(b *testing.B) {
	const n = 10_000
	db, _ := seedHistory(b, n, false)
	if _, err := db.db.ExecContext(b.Context(), `
		INSERT INTO pipeline_runs SELECT run,'p','ci','rev',X'00' FROM events WHERE seq=1;
		INSERT INTO run_endings SELECT run,'passed',json_extract(CAST(body AS TEXT),'$.at')
			FROM events WHERE seq=4`); err != nil {
		b.Fatal(err)
	}
	record(b, db, "old", engine.Event{Kind: engine.Started, At: 1},
		engine.Event{Kind: engine.Finished, At: 2, Failure: "error"})
	for _, status := range []string{"passed", "failed", "active"} {
		b.Run(status, func(b *testing.B) {
			q := runs.PageQuery{Limit: 50, History: true, Status: status}
			b.ReportAllocs()
			for b.Loop() {
				page, err := db.Page(b.Context(), q)
				if err != nil || status == "passed" && (len(page.Runs) != 50 || page.Next == nil) ||
					status == "failed" && (len(page.Runs) != 1 || page.Runs[0].ID != "old") ||
					status == "active" && len(page.Runs) != 0 {
					b.Fatalf("%s: %d rows: %v", status, len(page.Runs), err)
				}
			}
		})
	}
}

func BenchmarkSQLiteHistory(b *testing.B) {
	for _, n := range historyScales([]int{1000, 10_000}, 1_000_000) {
		b.Run(fmt.Sprintf("runs=%d", n), func(b *testing.B) {
			db, _ := seedHistory(b, n, false)
			b.Run("List", func(b *testing.B) {
				first := fmt.Sprintf("run-%08d", n-1)
				b.ReportAllocs()
				for b.Loop() {
					list, err := db.List(b.Context())
					if err != nil || len(list) != n || list[0].ID != first || list[0].Status != "passed" || list[0].Name != "release" {
						b.Fatalf("expected %d completed runs, got %d: %v", n, len(list), err)
					}
				}
				b.ReportMetric(float64(databaseBytes(b, db)), "db-B")
			})
			b.Run("Page", func(b *testing.B) {
				service := runs.Service{Store: db}
				q := runs.PageQuery{Limit: 100}
				check := func(b *testing.B, end int) {
					first := fmt.Sprintf("run-%08d", end-1)
					last := fmt.Sprintf("run-%08d", end-q.Limit)
					b.ReportAllocs()
					for b.Loop() {
						page, err := service.Page(b.Context(), q)
						if err != nil || len(page.Runs) != q.Limit || page.Runs[0].ID != first ||
							page.Runs[0].Status != "passed" || page.Runs[0].Name != "release" || page.Next == nil || page.Next.ID != last {
							b.Fatalf("page %s..%s: %d runs, next %+v: %v", first, last, len(page.Runs), page.Next, err)
						}
					}
				}
				b.Run("first", func(b *testing.B) { check(b, n) })
				// Every timestamp ties. A time-only seek would still walk
				// half the population to find the start of this page.
				page, err := service.Page(b.Context(), q)
				if err != nil || page.Next == nil {
					b.Fatal("first page:", err)
				}
				q.Before = &runs.Cursor{StartedAt: page.Next.StartedAt, ID: fmt.Sprintf("run-%08d", n/2)}
				b.Run("deep", func(b *testing.B) { check(b, n/2) })
			})
			b.Run("Inspect", func(b *testing.B) {
				service := runs.Service{Store: db}
				b.ReportAllocs()
				for i := 0; b.Loop(); i++ {
					id := historyID(i, n)
					d, err := service.Inspect(b.Context(), id, true)
					if err != nil || d.Status != "passed" || string(d.Values[2].Output) != buildOutput {
						b.Fatalf("inspect %s: status %q: %v", id, d.Status, err)
					}
				}
			})
		})
	}
}

func BenchmarkSQLiteSuspended(b *testing.B) {
	for _, n := range historyScales([]int{1000, 10_000}, 1_000_000) {
		b.Run(fmt.Sprintf("runs=%d", n), func(b *testing.B) {
			db, deadline := seedHistory(b, n, true)
			var waiting int
			err := db.db.QueryRowContext(b.Context(), `SELECT count(*) FROM wakeups
				WHERE profile='host' AND metadata IS NOT NULL`).Scan(&waiting)
			if err != nil || waiting != n {
				b.Fatalf("seeded %d of %d waits: %v", waiting, n, err)
			}
			b.Run("NextWake", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					w, err := db.NextWake(b.Context(), "host")
					if err != nil || w.ID == "" || w.Version != waitVersion || w.Ready != deadline || w.Metadata != nil {
						b.Fatalf("future wake: %+v: %v", w, err)
					}
				}
				b.ReportMetric(float64(databaseBytes(b, db)), "db-B")
			})
			b.Run("Load", func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; b.Loop(); i++ {
					id := historyID(i, n)
					events, err := db.Load(b.Context(), id)
					if err != nil || len(events) != waitVersion || events[waitVersion-1].Kind != engine.Waiting || events[waitVersion-1].WakeAt != deadline ||
						len(events[2].Results) != 1 || string(events[2].Results[0].Output) != buildOutput {
						b.Fatalf("load %s: %d events: %v", id, len(events), err)
					}
				}
			})

			// Keep the template at index zero. Replenish consumed waits in
			// small batches outside the timer; completed histories accumulate.
			const refill = 32
			next := 1
			b.Run("SignalAndRecover", func(b *testing.B) {
				ctx := b.Context()
				b.ReportAllocs()
				for b.Loop() {
					if used := next - 1; used > 0 && used%refill == 0 {
						b.StopTimer()
						copyRuns(b, db, n+used-refill, n+used)
						b.StartTimer()
					}
					id := fmt.Sprintf("run-%08d", next)
					next++
					dup, err := db.SendSignal(ctx, Signal{Run: id, Name: "published", Key: "release", ID: "ok", Data: json.RawMessage("true")})
					if err != nil || dup {
						b.Fatalf("signal %s: duplicate=%t: %v", id, dup, err)
					}
					w, err := db.NextWake(ctx, "host")
					if err != nil || w.ID != id || w.Version != waitVersion || w.Ready >= deadline || string(w.Metadata) != "release-v1" {
						b.Fatalf("due wake for %s: %+v: %v", id, w, err)
					}
					// No handler: the build must come from the verified checkpoint.
					run := engine.Run{History: db, ID: w.ID, Definition: string(w.Metadata), Resume: true, ExpectedVersion: w.Version}
					out, err := run.Execute(ctx, buildWorkflow(true))
					if err != nil || string(out) != buildOutput {
						b.Fatalf("recover %s: output %s: %v", id, out, err)
					}
				}
				w, err := db.NextWake(ctx, "host")
				if err != nil || w.Ready != deadline {
					b.Fatalf("left a due wake: %+v: %v", w, err)
				}
			})
		})
	}
}
