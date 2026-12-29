package cluster

import (
	"os"
	"path/filepath"
	"testing"

	"nebula/internal/history"
	"nebula/internal/scheduler"
)

// Include peer readiness and live ledger state in a fleet read. Unlike
// BenchmarkFleetThousandAgents these agents have real loopback sockets.
func BenchmarkConnectedFleet(b *testing.B) {
	n := 10
	if os.Getenv("NEBULA_BENCH_SCALE") == "large" {
		n = 1000
	}
	path := filepath.Join(b.TempDir(), "history.db")
	db, err := history.Open(b.Context(), path)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { db.Close() })
	ledger, err := OpenLedger(b.Context(), path)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { ledger.Close() })
	h := NewHub(scheduler.New(scheduler.Config{}), ledger, db)
	startBenchmarkAgents(b, h, n)
	b.ReportAllocs()
	for b.Loop() {
		all := inventory(b, h)
		if len(all) != n {
			b.Fatalf("expected %d, got %d workers", n, len(all))
		}
		for _, a := range all {
			if !a.Connected || !a.Healthy {
				b.Fatalf("worker %s not ready", a.ID)
			}
		}
	}
	b.ReportMetric(float64(n), "agents")
}
