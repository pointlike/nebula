package maintenance

import (
	"os"
	"slices"
	"testing"
	"time"

	"nebula/internal/cluster"
)

func checkCategory(t *testing.T, r Report, name string, bytes, reclaimable int64) {
	t.Helper()
	want := Category{Name: name, Bytes: bytes, Reclaimable: reclaimable}
	if !slices.Contains(r.Categories, want) {
		t.Errorf("want %+v in %+v", want, r.Categories)
	}
}

func TestDatabaseReportPayloads(t *testing.T) {
	h, db, path := historyDB(t)
	ctx := t.Context()
	ledger, err := cluster.OpenLedger(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	if err := h.InitSamples(ctx); err != nil {
		t.Fatal(err)
	}
	if err := h.ProjectCompleted(ctx, nil); err != nil {
		t.Fatal(err)
	}
	historySQL(t, db, `
		INSERT INTO pipeline_runs VALUES ('a','p','ci','r',X'00'), ('b','p','ci','s',X'0000');
		INSERT INTO launch_failures VALUES ('b',1,2,'é');
		INSERT INTO events VALUES ('a',1,X'0102'),('a',2,X'03'),('local',1,X'04');
		INSERT INTO run_pins VALUES ('a');
		INSERT INTO logs(run,body) VALUES ('a',X'0102'),('a',X'03'),('local',zeroblob(40));
		INSERT INTO checkpoints VALUES ('a',2,zeroblob(65536));
		INSERT INTO previews VALUES ('a',2,X'00');
		INSERT INTO signals(run,name,key,data) VALUES ('local','n','k',X'000000'),('a','n','k',NULL);
		INSERT INTO execution_stats VALUES ('a',1,'p','ci',zeroblob(10)),('b',1,'p','ci',zeroblob(6));
		INSERT INTO system_samples(width,at,n) VALUES (1,1,1);
		INSERT INTO bundles VALUES ('r',zeroblob(256),zeroblob(9),'entry');
		INSERT INTO trigger_programs VALUES ('h',zeroblob(7));
		INSERT INTO checkpoints VALUES ('local',2,zeroblob(262144));
		DELETE FROM checkpoints WHERE run='local';`)
	var free, page int64
	if err := db.QueryRowContext(ctx, `PRAGMA freelist_count`).Scan(&free); err != nil || free == 0 {
		t.Fatalf("free pages: %d, %v", free, err)
	}
	if err := db.QueryRowContext(ctx, `PRAGMA page_size`).Scan(&page); err != nil {
		t.Fatal(err)
	}

	// Reporting must work through a concurrent writer and see committed data.
	writer, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	tx, err := writer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM logs`); err != nil {
		t.Fatal(err)
	}
	plan, err := databasePlan(ctx, db, path, Policy{Runs: time.Hour}, time.Now())
	r := plan.Report
	if err != nil {
		t.Fatal(err)
	}
	for file, got := range map[string]int64{path: r.DatabaseBytes, path + "-wal": r.WALBytes} {
		if info, err := os.Stat(file); err != nil || info.Size() != got || got == 0 {
			t.Errorf("%s: reported %d, stat %v, %v", file, got, info, err)
		}
	}
	if r.FreeBytes != free*page || r.Pins != 1 || !slices.Equal(r.PinnedRuns, []string{"a"}) || r.Runs != 3 || plan.Summary.Runs != 1 {
		t.Errorf("unexpected totals: %+v", plan)
	}
	// Only the rejected launch is eligible: its parameters, UTF-8 message
	// and projection. Shared bundles and system samples stay out of rankings.
	checkCategory(t, r, "Run history", 4+3+2+3, 2+2)
	checkCategory(t, r, "Logs", 43, 0)
	checkCategory(t, r, "Checkpoints", 65536, 0)
	checkCategory(t, r, "Previews", 1, 0)
	checkCategory(t, r, "Telemetry", 16+14*8, 6)
	checkCategory(t, r, "Revisions", 265, 0)
	checkCategory(t, r, "Automation", 7, 0)
	want := []Pipeline{
		{Project: "p", Pipeline: "ci", Runs: 2, Bytes: 8 + 3 + 65536 + 1 + 16},
		{Runs: 1, Bytes: 4 + 40},
	}
	if !slices.Equal(r.Pipelines, want) {
		t.Fatalf("pipelines: %+v, want %+v", r.Pipelines, want)
	}
}

func TestDatabaseReportEligibility(t *testing.T) {
	_, db, path := historyDB(t)
	ctx := t.Context()
	const start = `{"kind":"started","at":1}`
	const finish = `{"kind":"finished","at":2}`
	historySQL(t, db, `
		INSERT INTO events VALUES ('old',1,?1), ('old',2,?2), ('pin',1,?1), ('pin',2,?2), ('live',1,?1);
		INSERT INTO run_pins VALUES ('pin');
		INSERT INTO logs(run,body) VALUES ('old',zeroblob(11)),('pin',zeroblob(12)),('live',zeroblob(13));
		INSERT INTO checkpoints VALUES ('old',2,zeroblob(7)),('pin',2,zeroblob(4));
		INSERT INTO previews VALUES ('old',2,zeroblob(5)),('pin',2,zeroblob(3));`, []byte(start), []byte(finish))
	for _, tt := range []struct {
		policy                               Policy
		history, checkpoints, logs, previews int64
	}{
		{Policy{Runs: time.Hour}, int64(len(start) + len(finish)), 7, 11, 5},
		{Policy{Logs: time.Hour}, 0, 0, 11, 0},
		{Policy{Previews: time.Hour}, 0, 0, 0, 5},
		{Policy{}, 0, 0, 0, 0}, // No stale plan on the same connection.
		{Policy{Runs: time.Hour, KeepLast: 2}, 0, 0, 0, 0},
	} {
		plan, err := databasePlan(ctx, db, path, tt.policy, time.Unix(86400, 0))
		r := plan.Report
		if err != nil {
			t.Fatal(err)
		}
		checkCategory(t, r, "Run history", int64(3*len(start)+2*len(finish)), tt.history)
		checkCategory(t, r, "Checkpoints", 11, tt.checkpoints)
		checkCategory(t, r, "Logs", 36, tt.logs)
		checkCategory(t, r, "Previews", 8, tt.previews)
		if len(r.Pipelines) != 1 || r.Pipelines[0].Runs != 3 {
			t.Fatalf("standalone: %+v", r.Pipelines)
		}
	}
}

func TestDatabaseReportTopPipelines(t *testing.T) {
	_, db, path := historyDB(t)
	historySQL(t, db, `
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<103)
		INSERT INTO pipeline_runs SELECT i,printf('p%03d',i),'ci','r',X'' FROM n;
		INSERT INTO events SELECT run,1,X'00' FROM pipeline_runs;
		INSERT INTO logs(run,body) VALUES ('103',zeroblob(8));`)
	plan, err := databasePlan(t.Context(), db, path, Policy{}, time.Now())
	r := plan.Report
	if err != nil {
		t.Fatal(err)
	}
	checkCategory(t, r, "Run history", 103, 0)
	if r.Runs != 103 || len(r.Pipelines) != 100 || r.Pipelines[0].Project != "p103" || r.Pipelines[0].Bytes != 9 ||
		r.Pipelines[1].Project != "p001" || r.Pipelines[99].Project != "p099" {
		t.Fatalf("runs: %d, ranking: %+v", r.Runs, r.Pipelines)
	}
}

// Keep the expensive population opt-in, like the history scale benchmarks.
func BenchmarkDatabaseReportSparse(b *testing.B) {
	n := 10000
	if os.Getenv("NEBULA_BENCH_SCALE") == "large" {
		n = 1000000
	}
	_, db, path := historyDB(b)
	ctx := b.Context()
	historySQL(b, db, `
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?1)
		INSERT INTO events SELECT printf('run-%08d',i),1,CAST('{"kind":"started","at":1}' AS BLOB) FROM n;
		INSERT INTO pipeline_runs SELECT run,'p','ci','r',X'00' FROM events WHERE run LIKE '%00';
		INSERT INTO logs(run,body) VALUES ('run-00000001',zeroblob(1048576));`, n)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		plan, err := databasePlan(ctx, db, path, Policy{}, time.Now())
		r := plan.Report
		if err != nil || len(r.Pipelines) != 2 || r.Pipelines[0].Runs != int64(n-n/100) {
			b.Fatalf("pipelines: %+v, %v", r.Pipelines, err)
		}
	}
}
