package scheduler_test

import (
	"fmt"
	"testing"

	"nebula/internal/scheduler"
)

// Include both the common FIFO and a large fan-out gated on one or several interleaved permits.
func BenchmarkFanout(b *testing.B) {
	for _, n := range []int{1000, 10000} {
		for _, permit := range []int{0, 1, 4} {
			b.Run(fmt.Sprintf("%d/permits=%d", n, permit), func(b *testing.B) {
				s := scheduler.New(scheduler.Config{})
				if err := s.Register(scheduler.Agent{ID: "agent", MaxConcurrent: 16, Handlers: []string{"build"}}); err != nil {
					b.Fatal(err)
				}
				batch := requests(n)
				if permit > 0 {
					for i := range batch {
						batch[i].Options.Concurrency = scheduler.Concurrency{Group: fmt.Sprintf("deploy-%d", i%permit), Limit: 1}
					}
				}
				b.ReportAllocs()
				for b.Loop() {
					if err := s.Begin("r", scheduler.Policy{}); err != nil {
						b.Fatal(err)
					}
					c, err := s.Open(b.Context(), "r", 0)
					if err != nil {
						b.Fatal(err)
					}
					if err := c.Submit(batch); err != nil {
						b.Fatal(err)
					}
					for left := n; left > 0; {
						grants, err := c.Take()
						if err != nil || len(grants) == 0 {
							b.Fatal("scheduler stalled", err)
						}
						left -= len(grants)
						for _, l := range grants {
							l.Release()
						}
					}
					c.Close()
					s.End("r")
				}
			})
		}
	}
}
