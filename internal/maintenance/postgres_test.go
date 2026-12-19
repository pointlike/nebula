package maintenance

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"nebula/internal/cluster"
	"nebula/internal/engine"
	"nebula/internal/pgtest"
)

func TestPostgres(t *testing.T) {
	for _, tc := range []struct {
		name string
		test func(*testing.T, string)
	}{
		{"History", testHistoryRetentionAndPins},
		{"Reruns", testRerunRetention},
		{"Receipts", testPostgresReceipts},
		{"Tree", testPostgresTree},
		{"Revisions", testPostgresRevisions},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.test(t, pgtest.Path(t))
		})
	}
}

func testPostgresReceipts(t *testing.T, path string) {
	ctx := t.Context()
	_, db, _ := historyAt(t, path)
	ledger, err := cluster.OpenLedger(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	historySQL(t, db, `
		WITH ids(run) AS (VALUES ('beat'),('wake'),('inbox'),('leased'),('renewed'),('missing'),
			('old'),('pending'),('interrupted'),('uncertain'),('bad'),('pinned'))
		INSERT INTO events SELECT run,1,'{"kind":"started","at":1}' FROM ids;
		INSERT INTO events SELECT run,2,(CASE run
			WHEN 'bad' THEN '{'
			WHEN 'uncertain' THEN '{"kind":"completed","at":2,"results":[{"failure":{"kind":"indeterminate"}}]}'
			WHEN 'interrupted' THEN '{"kind":"completed","at":2,"results":[{"invocation":1,"attempt":2,"failure":{"kind":"interrupted"}}]}'
			ELSE '{"kind":"completed","at":2,"results":[{"invocation":1,"attempt":2}]}' END)::bytea
			FROM events WHERE seq=1;
		INSERT INTO events SELECT run,3,'{"kind":"finished","at":3}' FROM events WHERE seq=1 AND run<>'bad';
		INSERT INTO logs(run,body) SELECT run,'[]' FROM events WHERE seq=1;
		INSERT INTO activity(run,at,progress) VALUES ('beat',9223372036854775807,'[]');
		INSERT INTO submissions VALUES ('inbox','p','','normal',1);
		INSERT INTO wakeups VALUES ('wake',1,1,'profile','');
		INSERT INTO leases(token,generation,expires,agent,run,invocation,attempt) VALUES ('1','gen',9223372036854775807,'a','leased',1,2),('2','busy',1,'a','renewed',1,2),
			('3','gen',1,'a','interrupted',1,2),('4','gen',1,'a','missing',1,1),('5','gen',1,'a','old',1,2);
		INSERT INTO renewals VALUES ('busy',9223372036854775807);
		INSERT INTO trigger_deliveries(id,trigger_id,version,project,config,revision,received,dedupe,status,run)
			VALUES ('d1','t',1,'p','c','r',1,'run:pending','pending','');
		INSERT INTO pipeline_runs VALUES ('old','p','ci','r','{}');
		INSERT INTO run_pins VALUES ('pinned');
		CREATE TABLE hold_receipt(token TEXT REFERENCES leases(token) DEFERRABLE INITIALLY DEFERRED);
		INSERT INTO hold_receipt VALUES('5')`)

	s := Service{Path: path, Artifacts: filepath.Join(t.TempDir(), "absent"), Retention: Settings{Runs: "1d"}}
	want := Pruned{Runs: 1, Logs: 1}
	plan, err := s.Plan(ctx, s.Retention)
	r := plan.Report
	if err != nil || r.Engine != "postgres" || r.DatabaseBytes <= 0 || r.Pins != 1 || r.Runs != 12 ||
		len(r.Pipelines) != 2 || len(r.Notes) == 0 || plan.Summary.Pruned != want {
		t.Fatal(plan, err)
	}
	checkCategory(t, r, "Logs", 24, 2)
	if got, err := s.Prune(ctx, false); err != nil || got.Pruned != want {
		t.Fatal(got, err)
	}
	if got, err := s.Prune(ctx, true); err == nil || got.Pruned != (Pruned{}) {
		t.Fatalf("expected commit failure: %+v, %v", got, err)
	}
	checkHistoryRows(t, db, "leases", 5)
	checkHistoryRows(t, db, "retired_receipts", 0)
	checkHistoryRows(t, db, "logs", 12)
	historySQL(t, db, "DROP TABLE hold_receipt")
	if got, err := s.Prune(ctx, true); err != nil || got.Pruned != want {
		t.Fatal(got, err)
	}
	checkHistoryRows(t, db, "retired_runs WHERE run='old'", 1)
	checkHistoryRows(t, db, "retired_receipts WHERE token='5' AND agent='a'", 1)
	checkHistoryRows(t, db, "leases", 4)
	checkHistoryRows(t, db, "logs", 11)
}

func testPostgresTree(t *testing.T, path string) {
	ctx := t.Context()
	h, db, _ := historyAt(t, path)
	start := engine.Event{Kind: engine.Started, At: 1, Input: []byte("null")}
	child := engine.ChildID("root", 1)
	appendEvents(t, h, "root", 0, start, dispatchChildren("root", "null"))
	appendEvents(t, h, child, 0, start, childFinish(8, `1`))
	deliverChildren(t, h, "root", 2)
	appendEvents(t, h, "root", 3, engine.Event{Kind: engine.Finished, At: 13})
	appendEvents(t, h, "zzz", 0, start)
	historySQL(t, db, `INSERT INTO logs(run,body) SELECT run,'[]' FROM events WHERE seq=1`)
	s := Service{Path: path, Retention: Settings{Runs: "1d", Logs: "1d"}}
	for _, deep := range []bool{false, true} {
		if err := Check(ctx, path, "", deep); err != nil {
			t.Fatal(err)
		}
	}
	if err := Pin(ctx, db, child, true); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Prune(ctx, true); err != nil || got.Pruned != (Pruned{}) {
		t.Fatal(got, err)
	}
	if err := Pin(ctx, db, child, false); err != nil {
		t.Fatal(err)
	}
	s.Retention.KeepLast = 1
	if got, err := s.Prune(ctx, true); err != nil || got.Pruned != (Pruned{Logs: 2}) {
		t.Fatal(got, err)
	}
	s.Retention.KeepLast = 0
	s.Retention.UnusedArtifacts = "1d"
	s.Artifacts = t.TempDir()
	if err := RegisterStore(ctx, path, s.Artifacts, false); err != nil {
		t.Fatal(err)
	}
	if owner, err := marker(filepath.Join(s.Artifacts, "sha256")); err != nil || owner != "shared" {
		t.Fatal("PostgreSQL cache must never be eligible for SQLite collection:", owner, err)
	}
	if _, err := s.Prune(ctx, true); err == nil || !strings.Contains(err.Error(), "unusedArtifacts") {
		t.Fatal("expected explicit rejection of file GC:", err)
	}
	if _, err := s.Plan(ctx, s.Retention); !errors.Is(err, ErrInvalidRetention) {
		t.Fatal("expected explicit rejection of online PostgreSQL file preview:", err)
	}
	checkHistoryRows(t, db, "child_runs", 1)
	for _, err := range []error{
		Compact(ctx, path), Backup(ctx, path, "", s.Artifacts), Restore(ctx, s.Artifacts, path, ""),
	} {
		if err == nil || !strings.Contains(err.Error(), "PostgreSQL") {
			t.Fatal("expected native tooling advice:", err)
		}
	}
	historySQL(t, db, `UPDATE checkpoints SET value='private damage'`)
	if err := Check(ctx, path, "", true); !errors.Is(err, errCheckpoint) || strings.Contains(err.Error(), "private damage") {
		t.Fatal("invalid checkpoint not detected or leaked:", err)
	}
	historySQL(t, db, `UPDATE checkpoints SET value='1'`)
	s.Retention.UnusedArtifacts = ""
	if got, err := s.Prune(ctx, true); err != nil || got.Pruned != (Pruned{Runs: 2}) {
		t.Fatal(got, err)
	}
	checkHistoryRows(t, db, "child_runs", 0)
	checkHistoryRows(t, db, "retired_runs", 2)
	if err := Check(ctx, path, "", true); err != nil {
		t.Fatal(err)
	}
}

func testPostgresRevisions(t *testing.T, path string) {
	ctx := t.Context()
	_, db, _ := historyAt(t, path)
	ledger, err := cluster.OpenLedger(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	historySQL(t, db, `
		INSERT INTO pipelines(project,pipeline,current) VALUES ('p','job','current');
		INSERT INTO pipeline_revisions VALUES ('p','job','current',1,''),('p','job','replay',1,''),
			('p','job','old',1,''),('p','other','replay',1,'');
		INSERT INTO bundles SELECT DISTINCT digest,decode('00ff','hex'),'{}'::bytea,'job.ts' FROM pipeline_revisions;
		INSERT INTO trigger_configs VALUES ('c','{"pipeline":"job"}','');
		INSERT INTO trigger_deliveries(id,trigger_id,version,project,config,revision,received,dedupe,status)
			VALUES ('d','t',1,'p','c','replay',1,'source:1','submitted');
		INSERT INTO source_routes VALUES ('d','receipt','t',1)`)
	s := Service{Path: path, Retention: Settings{Revisions: "1d"}}
	r, err := s.Inspect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	checkCategory(t, r, "Revisions", 12, 4)
	for _, apply := range []bool{false, true} {
		if got, err := s.Prune(ctx, apply); err != nil || got.Pruned != (Pruned{Revisions: 2, Bundles: 1}) {
			t.Fatal(got, err)
		}
	}
	checkHistoryRows(t, db, "pipeline_revisions WHERE pipeline='job' AND digest IN ('current','replay')", 2)
}
