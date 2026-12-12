package fleet

import (
	"fmt"
	"testing"

	"nebula/internal/release"
	"nebula/internal/simulation"
)

func BenchmarkBuildPlan1000(b *testing.B) {
	agents := make([]Agent, 1000)
	for i := range agents {
		agents[i] = worker(fmt.Sprintf("agent-%04d", len(agents)-i))
	}
	target := release.Current()
	target.Version = "next"
	b.Run("upgrade", func(b *testing.B) {
		req := Request{Kind: "upgrade", Target: &target}
		b.ReportAllocs()
		for b.Loop() {
			p, err := BuildPlan(b.Context(), agents, req, nil)
			if err != nil || len(p.Batches) != len(agents) || len(p.Blockers) != 0 {
				b.Fatalf("plan: %v, %v", err, p.Blockers)
			}
		}
	})
	b.Run("maintenanceReplay", func(b *testing.B) {
		req := Request{Kind: "maintenance", BatchSize: 100}
		history := &simulation.Workload{Version: simulation.Version, DurationUs: 100}
		for range 20 {
			history.Runs = append(history.Runs, simulation.Run{Pipeline: "ci", Steps: []simulation.Step{{Name: "build", DurationUs: 10}}})
		}
		b.ReportAllocs()
		for b.Loop() {
			p, err := BuildPlan(b.Context(), agents, req, history)
			if err != nil || len(p.Batches) != 10 || p.Batches[9].Projected == nil || p.Batches[9].Projected.Passed != 20 {
				b.Fatalf("projection: %v, %v", err, p.Warnings)
			}
		}
	})
}
