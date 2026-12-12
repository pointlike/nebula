package scheduler_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"nebula/internal/scheduler"
)

func benchmarkSizes(small, medium, large int) []int {
	if os.Getenv("NEBULA_BENCH_SCALE") == "large" {
		return []int{small, medium, large}
	}
	return []int{small, medium}
}

func reportGrants(b *testing.B, s *scheduler.Scheduler, perOp int) {
	b.Helper()
	st := s.Stats()
	if st.Reservations != uint64(b.N)*uint64(perOp) || st.Ready != 0 || st.Active != 0 ||
		st.ActiveRuns != 0 || st.Used != (scheduler.Resources{}) {
		b.Fatalf("expected %d grants/op and an idle scheduler, got %+v", perOp, st)
	}
	b.ReportMetric(float64(st.Reservations)/b.Elapsed().Seconds(), "grants/s")
	b.ReportMetric(1e9*st.DecisionDuration.SumSeconds/float64(st.DecisionDuration.Count), "ns/decision")
}

// Include both the common FIFO and a large fan-out gated on one or several interleaved permits.
func BenchmarkFanout(b *testing.B) {
	for _, n := range benchmarkSizes(1000, 10000, 100000) {
		for _, permit := range []int{0, 1, 4} {
			b.Run(fmt.Sprintf("%d/permits=%d", n, permit), func(b *testing.B) {
				a := scheduler.Agent{ID: "agent", MaxConcurrent: 16, Handlers: []string{"build"}}
				batch := requests(n)
				width := a.MaxConcurrent
				if permit > 0 {
					width = permit
					for i := range batch {
						batch[i].Options.Concurrency = scheduler.Concurrency{Group: fmt.Sprintf("deploy-%d", i%permit), Limit: 1}
					}
				}
				benchmarkBatch(b, []scheduler.Agent{a}, batch, width, nil)
			})
		}
	}
}

func BenchmarkHeterogeneousPlacement(b *testing.B) {
	for _, n := range benchmarkSizes(4, 16, 100) {
		b.Run(fmt.Sprintf("agents=%d", n), func(b *testing.B) {
			// Each class can host two of its requests. Keep the work fixed
			// as the number of placement candidates grows.
			agents := make([]scheduler.Agent, n)
			for i := range agents {
				a := scheduler.Agent{ID: fmt.Sprintf("worker-%d", i), OS: "linux", Arch: "amd64",
					Handlers: []string{"build"}, Capacity: scheduler.Resources{CPUMillis: 2000, Memory: 4 << 30}}
				if i%2 == 1 {
					a.Arch, a.Labels = "arm64", []string{"ssd"}
					a.Capacity = scheduler.Resources{CPUMillis: 4000, Memory: 16 << 30}
				}
				agents[i] = a
			}
			batch := requests(512)
			for i := range batch {
				a := agents[i%2]
				batch[i].Options = scheduler.Options{
					Requires:  scheduler.Requirements{OS: a.OS, Arch: a.Arch, Labels: a.Labels},
					Resources: scheduler.Resources{CPUMillis: a.Capacity.CPUMillis / 2, Memory: a.Capacity.Memory / 2},
				}
			}
			benchmarkBatch(b, agents, batch, 2*n, nil)
		})
	}
}

func BenchmarkScopedPlacement(b *testing.B) {
	agents := []scheduler.Agent{{ID: "worker", Pool: "ci", MaxConcurrent: 16, Handlers: []string{"build"}}}
	batch := requests(1000)
	b.Run("open", func(b *testing.B) { benchmarkBatch(b, agents, batch, 16, nil) })
	b.Run("scoped", func(b *testing.B) {
		benchmarkBatch(b, agents, batch, 16, &scheduler.Scope{Agents: map[string]string{"worker": "ci"}})
	})
}

func benchmarkBatch(b *testing.B, agents []scheduler.Agent, batch []scheduler.Request, width int, scope *scheduler.Scope) {
	s := scheduler.New(scheduler.Config{})
	byID := make(map[string]scheduler.Agent, len(agents))
	for _, a := range agents {
		if err := s.Register(a); err != nil {
			b.Fatal(err)
		}
		byID[a.ID] = a
	}
	b.ReportAllocs()
	for b.Loop() {
		if err := s.BeginScoped("r", scheduler.Policy{}, scope); err != nil {
			b.Fatal(err)
		}
		c, err := s.Open(b.Context(), "r", 0)
		if err != nil {
			b.Fatal(err)
		}
		if err := c.Submit(batch); err != nil {
			b.Fatal(err)
		}
		for left := len(batch); left > 0; {
			grants, err := c.Take()
			if err != nil || len(grants) != min(width, left) {
				b.Fatalf("got %d grants with %d left, width %d: %v", len(grants), left, width, err)
			}
			left -= len(grants)
			for _, l := range grants {
				if len(agents) > 1 {
					r := batch[l.Invocation-1]
					if !byID[l.Agent].Fits(r.Handler, r.Options) {
						b.Fatalf("incompatible agent %q for request %d", l.Agent, l.Invocation)
					}
				}
				l.Release()
			}
		}
		c.Close()
		s.End("r")
	}
	reportGrants(b, s, len(batch))
}

func benchmarkSession(b *testing.B, s *scheduler.Scheduler, id, queue string, limit int) *scheduler.Session {
	b.Helper()
	if err := s.Begin(id, scheduler.Policy{Queue: queue}); err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { s.End(id) })
	c, err := s.Open(b.Context(), id, limit)
	if err != nil {
		b.Fatal(err)
	}
	return c
}

func BenchmarkCompetingRuns(b *testing.B) {
	for _, n := range benchmarkSizes(10, 100, 1000) {
		b.Run(fmt.Sprintf("sessions=%d", n), func(b *testing.B) {
			s := scheduler.New(scheduler.Config{Queues: map[string]scheduler.Queue{
				"interactive": {Weight: 3}, "bulk": {Weight: 1, MaxConcurrentRuns: 2},
			}})
			if err := s.Register(scheduler.Agent{ID: "agent", MaxConcurrent: 4, Handlers: []string{"build"}}); err != nil {
				b.Fatal(err)
			}
			sessions := make([]*scheduler.Session, n)
			queues := []string{"interactive", "bulk"}
			for i := range sessions {
				sessions[i] = benchmarkSession(b, s, fmt.Sprintf("run-%d", i), queues[i%len(queues)], 1)
			}
			batch := requests(4)
			b.ReportAllocs()
			for b.Loop() {
				ctx, cancel := context.WithTimeout(b.Context(), 30*time.Second)
				err := compete(ctx, sessions, batch)
				cancel()
				if err != nil {
					b.Fatal(err)
				}
			}
			reportGrants(b, s, n*len(batch))
		})
	}
}

func compete(ctx context.Context, sessions []*scheduler.Session, batch []scheduler.Request) error {
	ctx, fail := context.WithCancelCause(ctx)
	defer fail(nil)
	var submitted, done sync.WaitGroup
	submitted.Add(len(sessions))
	for _, c := range sessions {
		done.Go(func() {
			err := c.Submit(batch)
			submitted.Done()
			if err != nil {
				fail(err)
				return
			}
			// Hold all slots until every run has joined the competition.
			submitted.Wait()
			for _, req := range batch {
				select {
				case <-ctx.Done():
					return
				case <-c.Wake():
				}
				if err := releaseOne(c, req.Invocation); err != nil {
					fail(err)
					return
				}
			}
		})
	}
	done.Wait()
	return context.Cause(ctx)
}

func releaseOne(c *scheduler.Session, want int) error {
	grants, err := c.Take()
	if err != nil {
		return err
	}
	if len(grants) != 1 {
		return fmt.Errorf("expected one grant, got %d", len(grants))
	}
	if got := grants[0].Invocation; got != want {
		return fmt.Errorf("expected grant for invocation %d, got %d", want, got)
	}
	grants[0].Release()
	return nil
}

// Keep the ready queue full behind one busy permit. Each iteration
// rejects a submission, completes one lease, then retries the same work.
func BenchmarkBackpressure(b *testing.B) {
	const limit = 64
	s := scheduler.New(scheduler.Config{MaxReady: limit})
	if err := s.Register(scheduler.Agent{ID: "agent", MaxConcurrent: 4, Handlers: []string{"build"}}); err != nil {
		b.Fatal(err)
	}
	c := benchmarkSession(b, s, "r", "default", 0)
	batch := requests(limit + 1)
	for i := range batch {
		batch[i].Options.Concurrency = scheduler.Concurrency{Group: "deploy", Limit: 1}
	}
	// MaxReady applies before placement, so fill the final slot separately.
	next := batch[limit:]
	if err := c.Submit(batch[:limit]); err != nil {
		b.Fatal(err)
	}
	if err := c.Submit(next); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for i := 1; b.Loop(); i++ {
		next[0].Invocation++
		if err := c.Submit(next); !errors.Is(err, scheduler.ErrQueueFull) {
			b.Fatalf("expected queue full, got %v", err)
		}
		if err := releaseOne(c, i); err != nil {
			b.Fatal(err)
		}
		if err := c.Submit(next); err != nil {
			b.Fatal(err)
		}
	}
	if st := s.Stats(); st.Active != 1 || st.Ready != limit || st.Blocked.Concurrency != limit {
		b.Fatalf("expected one active lease and a full backlog, got %+v", st)
	}
	b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "retries/s")
}
