package history

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"nebula/internal/pgtest"
)

// Measure an isolated lookup, a full batch of quiet or busy pipelines, and
// a single pipeline with as much history as all the busy pipelines combined.
func BenchmarkCatalogRecent(b *testing.B) {
	b.Run("SQLite", func(b *testing.B) { benchmarkCatalogRecent(b, filepath.Join(b.TempDir(), "runs.db")) })
	b.Run("Postgres", func(b *testing.B) { benchmarkCatalogRecent(b, pgtest.Path(b)) })
}

func benchmarkCatalogRecent(b *testing.B, path string) {
	db := statsDB(b, path)
	start := time.Now()
	if _, err := db.db.ExecContext(b.Context(), `
		WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i+1 FROM n WHERE i<149999)
		INSERT INTO pipeline_runs
			SELECT 'run-'||i,'p',CASE WHEN i<50000 THEN 'busy' WHEN i<100000 THEN 'build-'||(i%50)
				ELSE 'ci-'||(i%1000) END,'rev','' FROM n;
		INSERT INTO events SELECT run,1,'{"kind":"started","at":1}' FROM pipeline_runs;
		INSERT INTO events SELECT run,2,'{"kind":"finished","at":2}' FROM pipeline_runs;
		INSERT INTO run_endings SELECT run,'passed',2 FROM pipeline_runs;
		ANALYZE pipeline_runs; ANALYZE events; ANALYZE run_endings`); err != nil {
		b.Fatal(err)
	}
	seed := time.Since(start)
	keys, busy := make([]string, 50), make([]string, 50)
	for i := range keys {
		keys[i] = fmt.Sprintf("p/ci-%d", i)
		busy[i] = fmt.Sprintf("p/build-%d", i)
	}
	for _, batch := range [][]string{keys[:1], keys, busy, {"p/busy"}} {
		b.Run(fmt.Sprintf("%s/keys=%d", batch[0], len(batch)), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				rows, err := db.CatalogRecent(b.Context(), batch)
				if err != nil || len(rows) != len(batch)*12 {
					b.Fatalf("recent: %d rows: %v", len(rows), err)
				}
			}
			if !db.pg {
				b.ReportMetric(float64(databaseBytes(b, db)), "db-B")
				b.ReportMetric(seed.Seconds(), "seed-s")
			}
		})
	}
	b.Run("stats/busy", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			stats, err := db.CatalogStats(b.Context(), "p", "busy")
			if err != nil || stats.Passed != 50_000 || len(stats.Recent) != 32 {
				b.Fatalf("stats: %+v %v", stats, err)
			}
		}
	})
}
