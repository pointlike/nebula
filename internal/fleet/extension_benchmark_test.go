package fleet

import (
	"fmt"
	"testing"

	"nebula/internal/extension"
	"nebula/internal/simulation"
)

func BenchmarkExtensions1000(b *testing.B) {
	// Sparse catalog: each agent installs one of 64 two-handler bundles.
	grants := make([]extension.Descriptor, 64)
	for i := range grants {
		d := releaseBundle()
		d.Name = fmt.Sprintf("bundle%02d", i)
		d.Handlers = []string{d.Name + ".deploy", d.Name + ".sign"}
		grants[i] = d
	}
	agents := make([]Agent, 1000)
	for i := range agents {
		agents[i] = provider(fmt.Sprintf("agent-%04d", len(agents)-i), grants[i%len(grants)])
	}
	b.Run("discovery", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if list := Extensions(grants, agents); len(list) != 2*len(grants) {
				b.Fatalf("handlers: %d", len(list))
			}
		}
	})
	b.Run("bundleReplay", func(b *testing.B) {
		req := ExtensionRequest{Handler: grants[0].Handlers[0]}
		history := &simulation.Workload{
			Version: simulation.Version, DurationUs: 100,
			Runs: []simulation.Run{
				{Pipeline: "release", Steps: []simulation.Step{{Name: grants[0].Handlers[1], DurationUs: 10}}},
				{Pipeline: "ci", Steps: []simulation.Step{{Name: "build", DurationUs: 10}}},
			},
		}
		b.ReportAllocs()
		for b.Loop() {
			v, err := InspectExtension(b.Context(), grants, agents, req, history)
			if err != nil || v.Projected == nil || v.Projected.Passed != 1 || v.Projected.Blocked != 1 {
				b.Fatalf("replay: %+v, %v", v, err)
			}
		}
	})
}
