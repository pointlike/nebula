package scheduler_test

import (
	"fmt"
	"testing"
	"time"

	"nebula/internal/scheduler"
)

// Both workers start busy. The small worker frees up first, with a choice
// between a high-priority job and a backfill at the end of a mixed batch.
// Measure release through Take separately from admitting and draining all work.
func BenchmarkPriorityBacklog(b *testing.B) {
	for _, n := range benchmarkSizes(1000, 10000, 100000) {
		b.Run(fmt.Sprintf("ready=%d", n), func(b *testing.B) {
			s := scheduler.New(scheduler.Config{})
			for _, a := range []scheduler.Agent{
				{ID: "big", Handlers: []string{"build"}, MaxConcurrent: 1, Capacity: scheduler.Resources{CPUMillis: 4000}},
				{ID: "small", Handlers: []string{"build"}, MaxConcurrent: 1},
			} {
				if err := s.Register(a); err != nil {
					b.Fatal(err)
				}
			}
			busy := benchmarkSession(b, s, "busy", "default", 0)
			bulk := benchmarkSession(b, s, "bulk", "default", 0)
			short := benchmarkSession(b, s, "short", "default", 0)
			if err := s.SetPriority("short", "high"); err != nil {
				b.Fatal(err)
			}
			initial, batch := requests(2), requests(n)
			for i := range n - 1 {
				batch[i].Options.Resources.CPUMillis = 2000 + 2000*int64(i%2)
			}
			var latency time.Duration
			b.ReportAllocs()
			for b.Loop() {
				if err := busy.Submit(initial); err != nil {
					b.Fatal(err)
				}
				held, err := busy.Take()
				if err != nil || len(held) != 2 || held[0].Agent != "big" || held[1].Agent != "small" {
					b.Fatalf("expected both workers busy: %v, %v", held, err)
				}
				if err := bulk.Submit(batch); err != nil {
					b.Fatal(err)
				}
				if err := short.Submit(initial[:1]); err != nil {
					b.Fatal(err)
				}
				start := time.Now()
				held[1].Release()
				first, err := short.Take()
				latency += time.Since(start)
				if err != nil || len(first) != 1 || first[0].Agent != "small" || first[0].Invocation != 1 {
					b.Fatalf("expected high-priority job first: %v, %v", first, err)
				}
				first[0].Release()
				tail, err := bulk.Take()
				if err != nil || len(tail) != 1 || tail[0].Agent != "small" || tail[0].Invocation != n {
					b.Fatalf("expected bulk backfill %d next: %v, %v", n, tail, err)
				}
				held[0].Release()
				for i := 1; i < n; i++ {
					if err := releaseOne(bulk, i); err != nil {
						b.Fatal(err)
					}
				}
				tail[0].Release()
			}
			b.ReportMetric(float64(latency)/float64(b.N), "ns/short-grant")
			reportGrants(b, s, n+3)
		})
	}
}
