package maintenance

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"nebula/internal/catalog"
	"nebula/internal/cluster"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/orchestration"
	"nebula/internal/project"
	"nebula/internal/runs"
	"nebula/internal/trigger"
)

func historyDB(t testing.TB) (*history.SQLite, *sql.DB, string) {
	t.Helper()
	return historyAt(t, filepath.Join(t.TempDir(), "history.db"))
}

func historyAt(t testing.TB, path string) (*history.SQLite, *sql.DB, string) {
	t.Helper()
	h, err := history.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return h, db, path
}

func historySQL(t testing.TB, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func checkHistoryRows(t testing.TB, db *sql.DB, query string, want int) {
	t.Helper()
	var got int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM `+query).Scan(&got); err != nil || got != want {
		t.Fatalf("%s: got %d, want %d: %v", query, got, want, err)
	}
}

func TestHistoryRetentionAndPins(t *testing.T) {
	testHistoryRetentionAndPins(t, filepath.Join(t.TempDir(), "history.db"))
}

func testHistoryRetentionAndPins(t *testing.T, path string) {
	ctx := t.Context()
	h, db, _ := historyAt(t, path)
	now := time.Now()
	for id, age := range map[string]time.Duration{
		"old": 48 * time.Hour, "pinned": 48 * time.Hour, "middle": 6 * time.Hour, "young": time.Minute,
	} {
		if err := h.Append(ctx, id, 0, engine.Event{Kind: engine.Started, At: 1}); err != nil {
			t.Fatal(err)
		}
		if err := h.Append(ctx, id, 1, engine.Event{Kind: engine.Finished, At: now.Add(-age).UnixMicro(), Failure: "private"}); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := h.AppendLogs(ctx, id, []runs.Log{{Text: "first"}, {Text: "second"}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := Pin(ctx, db, "missing", true); !errors.Is(err, runs.ErrNotFound) {
		t.Fatalf("pin missing ID: %v", err)
	}
	for range 2 {
		if err := Pin(ctx, db, "pinned", true); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.ProjectCompleted(ctx, []string{"old", "middle"}); err != nil {
		t.Fatal(err)
	}
	historySQL(t, db, `INSERT INTO run_objects VALUES('old','hash'),('middle','hash')`)
	historySQL(t, db, `INSERT INTO run_exports VALUES('old','hash',1),('middle','hash',1)`)
	historySQL(t, db, `INSERT INTO run_access VALUES('old','alice','catalog','ci'),('middle','alice','catalog','ci')`)
	p := Policy{Runs: 24 * time.Hour, Logs: time.Hour}
	for _, apply := range []bool{false, true} {
		got, err := PruneHistory(ctx, db, p, now, apply)
		if err != nil || got != (Pruned{Runs: 1, Logs: 4, Previews: 1}) {
			t.Fatalf("apply=%t: %+v %v", apply, got, err)
		}
		if !apply {
			checkHistoryRows(t, db, "events", 8)
			checkHistoryRows(t, db, "logs", 8)
			checkHistoryRows(t, db, "previews", 4)
			checkHistoryRows(t, db, "retired_runs", 0)
		}
	}
	checkHistoryRows(t, db, `logs WHERE run IN ('pinned','young')`, 4)
	checkHistoryRows(t, db, `execution_stats WHERE run='old'`, 0)
	checkHistoryRows(t, db, `run_objects WHERE run='middle'`, 1)
	checkHistoryRows(t, db, `run_objects WHERE run='old'`, 0)
	for _, table := range []string{"run_access", "run_exports"} {
		checkHistoryRows(t, db, table+` WHERE run='old'`, 0)
		checkHistoryRows(t, db, table+` WHERE run='middle'`, 1)
	}
	if got, err := PruneHistory(ctx, db, Policy{Previews: time.Hour}, now, true); err != nil || got != (Pruned{Previews: 1}) {
		t.Fatalf("preview-only: %+v %v", got, err)
	}
	if events, err := h.Load(ctx, "middle"); err != nil || len(events) != 2 || events[1].Failure != "private" {
		t.Fatalf("lost checkpoint: %+v %v", events, err)
	}
	checkHistoryRows(t, db, `previews WHERE run IN ('pinned','young')`, 2)
	if err := Pin(ctx, db, "pinned", false); err != nil {
		t.Fatal(err)
	}
	if got, err := PruneHistory(ctx, db, p, now, true); err != nil || got != (Pruned{Runs: 1, Logs: 2, Previews: 1}) {
		t.Fatalf("unpin: %+v %v", got, err)
	}
	if err := h.ProjectCompleted(ctx, []string{"old"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Heartbeat(ctx, "old", nil); !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("late heartbeat: %v", err)
	}
	if err := h.AppendLogs(ctx, "old", nil); !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("late logs: %v", err)
	}
	for _, table := range []string{"activity", "logs", "checkpoints", "execution_stats", "events"} {
		checkHistoryRows(t, db, table+` WHERE run='old'`, 0)
	}
}

func TestHistoryKeepLastByCompletionAndScope(t *testing.T) {
	_, db, _ := historyDB(t)
	historySQL(t, db, `
		INSERT INTO pipeline_runs VALUES ('a','p','ci','old',X''), ('b','p','ci','new',X''),
			('c','q','ci','r',X''), ('d','p','test','r',X''), ('e','p','ci','r',X'');
		INSERT INTO launch_failures VALUES ('a',8,9,'failed'),('b',2,20,'failed'),
			('c',1,3,'failed'),('d',1,3,'failed');
		INSERT INTO events VALUES ('e',1,'{"kind":"started","at":11}'),('e',2,'{"kind":"finished","at":15}'),
			('x',1,'{"kind":"started","at":3}'),('x',2,'{"kind":"finished","at":15}'),
			('y',1,'{"kind":"started","at":2}'),('y',2,'{"kind":"canceled","at":15}'),
			('z',1,'{"kind":"started","at":30}');
		INSERT INTO logs(run,body) VALUES ('y','[]'),('z','[]');`)
	got, err := PruneHistory(t.Context(), db, Policy{Runs: time.Hour, KeepLast: 1, Logs: time.Hour}, time.Now(), true)
	if err != nil || got != (Pruned{Runs: 3, Logs: 1}) {
		t.Fatalf("retention: %+v %v", got, err)
	}
	checkHistoryRows(t, db, `retired_runs WHERE run IN ('a','e','x')`, 3)
	checkHistoryRows(t, db, `logs WHERE run='z'`, 1)
	checkHistoryRows(t, db, `pipeline_runs`, 3)
}

func TestHistoryLiveAndUnknownOutcomes(t *testing.T) {
	ctx := t.Context()
	_, db, path := historyDB(t)
	ledger, err := cluster.OpenLedger(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	now := time.Now()
	historySQL(t, db, `
		WITH ids(run) AS (VALUES ('beat'),('wake'),('inbox'),('leased'),('renewed'),('invalid'),('missing'),
			('old'),('pending'),('waiting'),('dispatched'),('uncertain'),('bad'))
		INSERT INTO events SELECT run,1,'{"kind":"started","at":1}' FROM ids;
		INSERT INTO events SELECT run,2,CASE run
			WHEN 'bad' THEN '{'
			WHEN 'waiting' THEN '{"kind":"waiting","at":3}'
			WHEN 'dispatched' THEN '{"kind":"dispatched","at":3}'
			WHEN 'uncertain' THEN '{"kind":"completed","at":3,"results":[{"failure":{"kind":"indeterminate"}}]}'
			ELSE '{"kind":"finished","at":3,"results":[{"invocation":1,"attempt":2}]}' END
			FROM events WHERE seq=1;
		INSERT INTO events VALUES ('uncertain',3,'{"kind":"finished","at":4}');
		INSERT INTO logs(run,body) SELECT run,'[]' FROM events WHERE seq=1;
		INSERT INTO activity(run,at,progress) VALUES ('beat',?1,'[]'),('old',1,'[]');
		INSERT INTO submissions VALUES ('inbox','p',X'','normal',1);
		INSERT INTO wakeups VALUES ('wake',1,1,'profile',X'');
		INSERT INTO leases(token,generation,expires,agent,run,invocation,attempt) VALUES ('1','gen',?1,'a','leased',1,2),('2','busy',1,'a','renewed',1,2),
			('3','gen',-1,'a','invalid',1,2),('4','gen',1,'a','missing',1,1),('5','gen',1,'a','old',1,2);
		INSERT INTO renewals VALUES ('busy',?1);
		INSERT INTO trigger_deliveries(id,trigger_id,version,project,config,revision,received,dedupe,status,run)
			VALUES ('d1','t',1,'p','c','r',1,'run:pending','pending',''),
				('d2','t',1,'p','c','r',1,'hook:key','submitted','old');`, now.Add(time.Second).UnixMicro())
	for _, apply := range []bool{false, true} {
		got, err := PruneHistory(ctx, db, Policy{Runs: time.Hour, Logs: time.Hour}, now, apply)
		if err != nil || got != (Pruned{Runs: 1, Logs: 1}) {
			t.Fatalf("apply=%t: %+v %v", apply, got, err)
		}
	}
	checkHistoryRows(t, db, `retired_runs WHERE run='old'`, 1)
	checkHistoryRows(t, db, `retired_receipts WHERE token='5' AND agent='a'`, 1)
	checkHistoryRows(t, db, `leases`, 4)
	checkHistoryRows(t, db, `trigger_deliveries`, 2)
	checkHistoryRows(t, db, `activity WHERE run='old'`, 0)
}

func TestHistoryRetirementSurvivesReopenAndSourceRetries(t *testing.T) {
	ctx := t.Context()
	h, db, path := historyDB(t)
	ledger, err := cluster.OpenLedger(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	c := ledger.Catalog
	_, err = c.Publish(ctx, project.Project{Name: "p", Pipelines: map[string]orchestration.Snapshot{
		"ci": {Entry: "ci.ts", Sources: map[string]string{
			"ci.ts": `import {pipeline} from "@nebula/sdk";export default pipeline("ci",()=>null)`,
		}},
	}}, "published")
	if err != nil {
		t.Fatal(err)
	}
	launch, err := c.Prepare(ctx, "p", "ci", catalog.Parameters{}, true, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	submit := func(id string, l *catalog.Launch) error {
		return ledger.Submit(ctx, id, "p", []byte("body"), "normal", l)
	}
	if err := submit("failure", launch); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Fail(ctx, "failure", context.DeadlineExceeded); err != nil {
		t.Fatal(err)
	}
	if err := submit("job", launch); err != nil {
		t.Fatal(err)
	}
	if err := h.Append(ctx, "job", 0, engine.Event{Kind: engine.Started, At: 1}); err != nil {
		t.Fatal(err)
	}
	historySQL(t, db, `INSERT INTO event_sources(id,project,name,config,version) VALUES('feed','p','feed','c',1)`)
	source := trigger.Source{Project: "p", ID: "feed", Version: 1}
	source.Signals = map[string]orchestration.SignalRoute{"done": {Pipeline: "ci", Signal: "done"}}
	send := func(key string) (trigger.Receipt, error) {
		return c.Triggers.Ingest(ctx, source, key, []byte(`{"type":"done","data":{"runId":"job","key":"k","data":null}}`),
			trigger.Limits{Events: 1, Bytes: 4096})
	}
	first, err := send("one")
	if err != nil || !first.Signaled {
		t.Fatal(first, err)
	}
	if err := h.Append(ctx, "job", 1, engine.Event{Kind: engine.Canceled, At: 2}); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Forget(ctx, "job"); err != nil {
		t.Fatal(err)
	}
	got, err := PruneHistory(ctx, db, Policy{Runs: time.Hour}, time.Now().Add(2*time.Hour), true)
	if err != nil || got.Runs != 2 {
		t.Fatalf("delete: %+v %v", got, err)
	}
	for _, table := range []string{"pipeline_runs", "launch_failures", "run_endings", "signals", "events"} {
		checkHistoryRows(t, db, table, 0)
	}
	reopened, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	for _, id := range []string{"failure", "job"} {
		if err := reopened.Append(ctx, id, 0, engine.Event{Kind: engine.Started}); !errors.Is(err, engine.ErrConflict) {
			t.Fatalf("reused standalone %s: %v", id, err)
		}
		if submit(id, launch) == nil || submit(id, nil) == nil {
			t.Fatalf("reused submitted ID %s", id)
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		err = launch.Record(ctx, tx, id)
		tx.Rollback()
		if !errors.Is(err, catalog.ErrConflict) {
			t.Fatalf("record retired %s: %v", id, err)
		}
	}
	if retry, err := send("one"); err != nil || retry.ReceiptID != first.ReceiptID || retry.Signaled {
		t.Fatalf("retry: %+v %v", retry, err)
	}
	if _, err := send("two"); !errors.Is(err, trigger.ErrEvent) {
		t.Fatalf("new receipt for retired run: %v", err)
	}
	if _, err := reopened.SendSignal(ctx, history.Signal{Run: "job", Name: "done", Key: "k", ID: "new", Data: []byte("null")}); !errors.Is(err, runs.ErrNotFound) {
		t.Fatalf("new signal for retired run: %v", err)
	}
}

func TestHistoryBatchesRevalidateAndResume(t *testing.T) {
	ctx := t.Context()
	_, db, _ := historyDB(t)
	// Mutate later candidates after the plan is complete. Interrupt a later
	// transaction after its tombstones and payload deletes are staged.
	historySQL(t, db, `
		WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<1100)
		INSERT INTO events SELECT printf('%04d',i),1,'{"kind":"started","at":1}' FROM n;
		INSERT INTO events SELECT run,2,'{"kind":"finished","at":2}' FROM events;
		INSERT INTO logs(run,body) SELECT run,'[]' FROM events WHERE seq=1;
		CREATE TRIGGER race AFTER INSERT ON retired_runs WHEN NEW.run='0001' BEGIN
			INSERT INTO run_pins VALUES ('0530');
			INSERT INTO events VALUES ('0531',3,'{"kind":"waiting","at":4}');
		END;
		CREATE TRIGGER stop BEFORE DELETE ON events WHEN OLD.run='1090' BEGIN
			SELECT raise(ABORT,'disk error');
		END;`)
	p, now := Policy{Runs: time.Hour}, time.Now()
	n, err := PruneHistory(ctx, db, p, now, true)
	if err == nil || n.Runs == 0 || n.Runs != n.Logs {
		t.Fatalf("interrupted: %+v %v", n, err)
	}
	checkHistoryRows(t, db, "retired_runs", int(n.Runs))
	checkHistoryRows(t, db, "logs", 1100-int(n.Runs))
	checkHistoryRows(t, db, `events WHERE run='1090'`, 2)
	historySQL(t, db, "DROP TRIGGER stop")
	m, err := PruneHistory(ctx, db, p, now, true)
	if err != nil || n.Runs+m.Runs != 1098 || m.Logs != m.Runs {
		t.Fatalf("restart: %+v %v", m, err)
	}
	checkHistoryRows(t, db, `logs WHERE run IN ('0530','0531')`, 2)
}

func TestHistoryPlanReleasesWriterAndClearsOnCancellation(t *testing.T) {
	ctx := t.Context()
	_, db, path := historyDB(t)
	historySQL(t, db, `INSERT INTO events VALUES ('id',1,'{"kind":"started","at":1}'),('id',2,'{"kind":"finished","at":2}')`)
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
	if _, err := tx.ExecContext(ctx, `INSERT INTO run_pins VALUES ('id')`); err != nil {
		t.Fatal(err)
	}
	p := Policy{Runs: time.Hour}
	if err := planHistory(ctx, db, p, time.Now()); err != nil {
		t.Fatal(err)
	}
	checkHistoryRows(t, db, "temp.prune_plan", 1)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := planHistory(canceled, db, p, time.Now()); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled plan: %v", err)
	}
	checkHistoryRows(t, db, `temp.sqlite_schema WHERE name='prune_plan'`, 0)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got, err := PruneHistory(ctx, db, p, time.Now(), true); err != nil || got != (Pruned{}) {
		t.Fatalf("stale plan: %+v %v", got, err)
	}
}

func BenchmarkHistoryPrune(b *testing.B) {
	const size = 200_000
	for _, mode := range []string{"DryRun", "Apply"} {
		b.Run(mode, func(b *testing.B) {
			ctx := b.Context()
			_, db, path := historyDB(b)
			l, err := cluster.OpenLedger(ctx, path)
			if err != nil {
				b.Fatal(err)
			}
			defer l.Close()
			b.ReportAllocs()
			for b.Loop() {
				b.StopTimer()
				historySQL(b, db, `
					DELETE FROM events; DELETE FROM pipeline_runs; DELETE FROM logs; DELETE FROM retired_runs;
					WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<?1)
					INSERT INTO pipeline_runs SELECT printf('%08d',i),'p',i%100,'r',X'' FROM n;
					INSERT INTO events SELECT run,1,'{"kind":"started","at":1}' FROM pipeline_runs;
					INSERT INTO events SELECT run,2,'{"kind":"finished","at":2}' FROM pipeline_runs;
					INSERT INTO logs(run,body) SELECT run,'[]' FROM pipeline_runs WHERE run%4=0;`, size)
				b.StartTimer()
				n, err := PruneHistory(ctx, db, Policy{Runs: time.Hour, KeepLast: 5}, time.Now(), mode == "Apply")
				if err != nil || n.Runs != size-500 || n.Logs != (size-500)/4 {
					b.Fatal(n, err)
				}
			}
			b.ReportMetric(float64(size)*float64(b.N)/b.Elapsed().Seconds(), "runs/s")
		})
	}
}
