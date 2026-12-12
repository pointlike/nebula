package simulation

import (
	"os"
	"testing"
)

func BenchmarkSimulate(b *testing.B) {
	n := 100_000
	if os.Getenv("NEBULA_BENCH_SCALE") == "large" {
		n = 1_000_000
	}
	for _, name := range []string{"fanout", "arrivals", "contention"} {
		b.Run(name, func(b *testing.B) {
			w := simWorkload(int64(10*n), 16)
			width := 1
			switch name {
			case "fanout":
				width = n
			case "contention":
				width = 10
			}
			steps := make([]Step, width)
			for i := range steps {
				steps[i] = Step{Name: "build", DurationUs: 10}
			}
			w.Runs = make([]Run, n/width)
			for i := range w.Runs {
				w.Runs[i] = Run{Pipeline: "ci", Steps: steps}
				if name == "arrivals" {
					w.Runs[i].AtUs = int64(i)
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				m, err := Simulate(b.Context(), w, Options{})
				if err != nil || m.Attempts != n || m.Unfinished != 0 || m.Passed != len(w.Runs) {
					b.Fatalf("unexpected simulation: %+v, %v", m.Metrics, err)
				}
			}
			b.ReportMetric(float64(n)*float64(b.N)/b.Elapsed().Seconds(), "attempts/s")
		})
	}
}
