package benchmarks

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/orchestration"
)

var stabilityDuration = flag.Duration("stability", 0, "run the mixed stability test for this duration (e.g. 3s; disabled by default)")

const stabilitySource = `
	import { all, child, pipeline, sleep, step } from "@nebula/sdk"
	import { signal } from "@nebula/sdk/events"

	const resources = { cpu: 0.25 }
	const inc = step<number, number>("inc", { resources })
	const write = step<number, number>("write", { resources, concurrency: { group: "sink", limit: 1 } })
	const release = signal("release", raw => Number(raw))

	const branch = pipeline("branch", async (n: number) => {
		const value = await write(n)
		const gate = await release({ key: "gate", timeout: "1m" })
		if (gate.status !== "received") throw Error("missing release")
		return [value, await inc(gate.data)]
	})
	export default pipeline("mixed", async (n: number) => {
		if (!n) return step("stop")()
		const [a, b, c, result] = await all([
			inc(n + 1), write(n + 2), write(n + 3), child(branch, n), sleep(100)
		])
		return [a, b, c, result]
	})
`

type stabilitySoak struct {
	program *orchestration.Program
	base    engine.Run
	dbMax   int64
	walMax  int64
	resumes int
	latency [256]time.Duration
}

type retained struct {
	heap            uint64
	goroutines, fds int
}

func sampleRetained(t *testing.T) retained {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	r := retained{m.HeapAlloc, runtime.NumGoroutine(), -1}
	if runtime.GOOS == "linux" {
		files, err := os.ReadDir("/proc/self/fd")
		if err == nil {
			r.fds = len(files)
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	return r
}

// go test ./benchmarks -run '^TestStability$' -count=1 -v -args -stability=3s
func TestStability(t *testing.T) {
	if *stabilityDuration == 0 {
		t.Skip("opt in with -args -stability=3s; see stability.md")
	}
	if *stabilityDuration < 0 {
		t.Fatal("-stability must be positive")
	}
	program, err := orchestration.Compile("stability.ts", stabilitySource)
	if err != nil {
		t.Fatal(err)
	}
	s := stabilitySoak{program: program, base: engine.Run{Parallelism: 2, Private: true}}
	if err := s.base.UseLocalScheduler(); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	start := time.Now()
	next := start
	var baseline retained
	for cycle := 1; ; cycle++ {
		s.cycle(t, root)
		done := time.Since(start) >= *stabilityDuration
		if !done && time.Now().Before(next) {
			continue
		}
		now := sampleRetained(t)
		if cycle == 1 {
			baseline = now
		}
		window := slices.Clone(s.latency[:min(s.resumes, len(s.latency))])
		slices.Sort(window)
		t.Logf("elapsed=%s cycles=%d resumes=%d grants=%d resume_p50=%s resume_p95=%s resume_max=%s db_max_bytes=%d wal_max_bytes=%d heap_bytes=%d goroutines=%d fds=%d",
			time.Since(start).Round(time.Millisecond), cycle, s.resumes, s.base.Scheduler.Stats().Reservations,
			window[(len(window)-1)/2], window[(95*len(window)-1)/100], window[len(window)-1],
			s.dbMax, s.walMax, now.heap, now.goroutines, now.fds)
		if now.heap > baseline.heap+32<<20 || now.goroutines > baseline.goroutines+8 || now.fds > baseline.fds+8 {
			t.Fatalf("retained resource growth since first cycle: baseline=%+v now=%+v", baseline, now)
		}
		if done {
			return
		}
		next = time.Now().Add(30 * time.Second)
	}
}

func (s *stabilitySoak) cycle(t *testing.T, root string) {
	// One test temp root. Don't accumulate test cleanups or databases with duration.
	dir, err := os.MkdirTemp(root, "cycle-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	stopCtx, stop := context.WithCancel(ctx)
	defer stop()

	var effects, writers atomic.Int32
	inc := func(_ context.Context, n int) (int, error) {
		effects.Add(1)
		return n + 1, nil
	}
	run := s.base
	run.Steps = engine.Registry{
		"inc": engine.Step(inc),
		"write": engine.Step(func(ctx context.Context, n int) (int, error) {
			defer writers.Add(-1)
			if writers.Add(1) != 1 {
				return 0, errors.New("overlapping sink permits")
			}
			time.Sleep(time.Millisecond)
			return inc(ctx, n)
		}),
		"stop": engine.Step(func(ctx context.Context, _ any) (int, error) {
			stop()
			<-ctx.Done()
			return 0, ctx.Err()
		}),
	}

	s.withDB(t, ctx, dir, func(db *history.SQLite) {
		run.History = db
		var wg sync.WaitGroup
		var errs [3]error
		for i := range errs {
			wg.Go(func() {
				r := run
				r.ID = strconv.Itoa(10 * i)
				exec := ctx
				if i == 0 {
					exec = stopCtx
				}
				_, errs[i] = s.program.Execute(exec, json.RawMessage(r.ID), r)
			})
		}
		wg.Wait()
		if !errors.Is(errs[0], context.Canceled) {
			t.Fatalf("expected cancellation, got %v", errs[0])
		}
		for i, err := range errs[1:] {
			var wait *engine.WaitingError
			if !errors.As(err, &wait) {
				t.Fatalf("run %d: expected suspension, got %v", 10*(i+1), err)
			}
		}
		if effects.Load() != 8 {
			t.Fatalf("got %d effects before recovery, want 8", effects.Load())
		}
	})

	// Pace writes and let both timers become due with the database closed.
	time.Sleep(250 * time.Millisecond)
	s.withDB(t, ctx, dir, func(db *history.SQLite) {
		run.History, run.Resume = db, true
		for _, n := range []int{10, 20} {
			run.ID = strconv.Itoa(n)
			pending, err := db.PendingChildren(ctx, run.ID)
			if err != nil || len(pending) != 1 {
				t.Fatalf("run %s: pending children=%d, error=%v", run.ID, len(pending), err)
			}
			msg := history.Signal{Run: pending[0].ID, Name: "release", Key: "gate", ID: "receipt", Data: json.RawMessage(strconv.Itoa(n + 4))}
			if duplicate, err := db.SendSignal(ctx, msg); err != nil || duplicate {
				t.Fatalf("run %s: release duplicate=%t, error=%v", run.ID, duplicate, err)
			}
			want := fmt.Sprintf("[%d,%d,%d,[%d,%d]]", n+2, n+3, n+4, n+1, n+5)
			start := time.Now()
			out, err := s.program.Execute(ctx, json.RawMessage(run.ID), run)
			s.latency[s.resumes%len(s.latency)] = time.Since(start)
			s.resumes++
			if err != nil || string(out) != want {
				t.Fatalf("run %s: resume got %s, want %s, error=%v", run.ID, out, want, err)
			}
			before, err := db.Revision(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if replay, err := s.program.Execute(ctx, json.RawMessage(run.ID), run); err != nil || string(replay) != want {
				t.Fatalf("run %s: replay got %s, want %s, error=%v", run.ID, replay, want, err)
			}
			if after, err := db.Revision(ctx); err != nil || after != before {
				t.Fatalf("run %s: replay changed revision %d -> %d, error=%v", run.ID, before, after, err)
			}
		}
		runs, err := db.List(ctx)
		if err != nil || len(runs) != 5 {
			t.Fatalf("want five journals, got %d, error=%v", len(runs), err)
		}
		for _, r := range runs {
			want := "passed"
			if r.ID == "0" {
				want = engine.Canceled
			}
			if r.Status != want {
				t.Fatalf("run %s: got %s, want %s", r.ID, r.Status, want)
			}
		}
	})
	if effects.Load() != 10 {
		t.Fatalf("got %d effects including recovery and replay, want 10", effects.Load())
	}
	if stats := run.Scheduler.Stats(); stats.Runs != 0 || stats.Active != 0 || stats.Ready != 0 || stats.Used.CPUMillis != 0 {
		t.Fatalf("scheduler failed to drain: %+v", stats)
	}
}

func (s *stabilitySoak) withDB(t *testing.T, ctx context.Context, dir string, work func(*history.SQLite)) {
	path := filepath.Join(dir, "runs.db")
	db, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	work(db)
	// Closing the last connection can checkpoint and remove the WAL.
	size := func(name string) int64 {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		return info.Size()
	}
	s.dbMax = max(s.dbMax, size(path))
	s.walMax = max(s.walMax, size(path+"-wal"))
	if s.dbMax+s.walMax > 16<<20 {
		t.Fatalf("unexpected database growth: db_max=%d wal_max=%d", s.dbMax, s.walMax)
	}
}
