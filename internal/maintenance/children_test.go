package maintenance

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
)

func appendEvents(t *testing.T, h *history.Store, id string, version int, events ...engine.Event) {
	t.Helper()
	for i, e := range events {
		if err := h.Append(t.Context(), id, version+i, e); err != nil {
			t.Fatal(err)
		}
	}
}

func dispatchChildren(parent string, inputs ...string) engine.Event {
	e := engine.Event{Kind: engine.Dispatched, At: 2}
	for i, input := range inputs {
		id := engine.ID(i + 1)
		// A child with a built-in name still returns arbitrary user JSON.
		e.Invocations = append(e.Invocations, engine.Invocation{ID: id, Kind: "child", Name: "snapshot"})
		e.Children = append(e.Children, engine.ChildRequest{
			Invocation: id, ID: engine.ChildID(parent, id), Name: "snapshot",
			Input: []byte(input), InputHash: fmt.Sprintf("%x", sha256.Sum256([]byte(input))),
		})
	}
	return e
}

func childFinish(at int64, output string) engine.Event {
	return engine.Event{Kind: engine.Finished, At: at, ChildOutput: []byte(output),
		OutputHash: fmt.Sprintf("%x", sha256.Sum256([]byte(output)))}
}

func deliverChildren(t *testing.T, h *history.Store, parent string, version int) {
	t.Helper()
	results, err := h.ChildResults(t.Context(), parent)
	if err != nil {
		t.Fatal(err)
	}
	appendEvents(t, h, parent, version, engine.Event{Kind: engine.ChildCompleted, At: 10, Results: results})
}

func TestRetainWholeChildTree(t *testing.T) {
	ctx := t.Context()
	h, db, path := historyDB(t)
	start := engine.Event{Kind: engine.Started, At: 1, Input: []byte("null")}
	child := engine.ChildID("root", 1)
	leaf := engine.ChildID(child, 1)
	appendEvents(t, h, "root", 0, start, dispatchChildren("root", "null"),
		engine.Event{Kind: engine.Waiting, At: 3, WakeAt: engine.ChildWake})
	appendEvents(t, h, child, 0, start, dispatchChildren(child, "null"))
	appendEvents(t, h, leaf, 0, start, childFinish(8, `1`))
	deliverChildren(t, h, child, 2)
	appendEvents(t, h, child, 3, childFinish(11, `2`))
	historySQL(t, db, `INSERT INTO logs(run,body) SELECT run,'[]' FROM events WHERE seq=1;
		INSERT INTO run_objects SELECT run,'digest' FROM events WHERE seq=1`)
	policy := Policy{Runs: time.Hour, Logs: time.Hour, Previews: time.Hour}
	prune := func(want Pruned) {
		t.Helper()
		if err := Check(ctx, path, "", true); err != nil {
			t.Fatal(err)
		}
		for _, apply := range []bool{false, true} {
			if got, err := PruneHistory(ctx, db, policy, time.Now(), apply); err != nil || got != want {
				t.Fatalf("apply=%v: got %+v, %v; want %+v", apply, got, err, want)
			}
		}
	}
	prune(Pruned{}) // Waiting root, both descendants terminal.
	deliverChildren(t, h, "root", 3)
	prune(Pruned{}) // The root consumed its checkpoint but is still running.
	appendEvents(t, h, "root", 4, engine.Event{Kind: engine.Finished, At: 13})
	for _, id := range []string{"root", child, leaf} {
		if err := Pin(ctx, db, id, true); err != nil {
			t.Fatal(err)
		}
		prune(Pruned{})
		if err := Pin(ctx, db, id, false); err != nil {
			t.Fatal(err)
		}
	}
	checkHistoryRows(t, db, "run_objects", 3)
	historySQL(t, db, `UPDATE events SET body=json_set(CAST(body AS TEXT),'$.issue.kind','indeterminate')
		WHERE run=? AND seq=2`, leaf)
	prune(Pruned{})
	historySQL(t, db, `UPDATE events SET body=json_remove(CAST(body AS TEXT),'$.issue') WHERE run=? AND seq=2`, leaf)
	policy.KeepLast = 1
	prune(Pruned{Logs: 3})
	checkHistoryRows(t, db, "checkpoints", 2)
	checkHistoryRows(t, db, "child_runs", 2)
	policy.KeepLast = 0
	prune(Pruned{Runs: 3})
	for _, table := range []string{"child_runs", "events", "run_objects", "checkpoints"} {
		checkHistoryRows(t, db, table, 0)
	}
	checkHistoryRows(t, db, "retired_runs", 3)
}

func TestCanceledTreeRetiresClosedReservationsOnlyAfterDrain(t *testing.T) {
	ctx := t.Context()
	h, db, path := historyDB(t)
	start := engine.Event{Kind: engine.Started, At: 1, Input: []byte("null")}
	dispatch := dispatchChildren("root", "null", "null")
	live, pending := dispatch.Children[0].ID, dispatch.Children[1].ID
	appendEvents(t, h, "root", 0, start, dispatch)
	if err := Pin(ctx, db, pending, true); err != nil {
		t.Fatal(err)
	}
	appendEvents(t, h, live, 0, start)
	appendEvents(t, h, "root", 2, engine.Event{Kind: engine.Canceled, At: 3})
	prune := func(want int64) {
		t.Helper()
		if err := Check(ctx, path, "", true); err != nil {
			t.Fatal(err)
		}
		n, err := PruneHistory(ctx, db, Policy{Runs: time.Hour}, time.Now(), true)
		if err != nil || n.Runs != want {
			t.Fatalf("got %+v, %v; want %d retirements", n, err, want)
		}
	}
	prune(0)
	if err := Pin(ctx, db, pending, false); err != nil {
		t.Fatal(err)
	}
	prune(0)
	appendEvents(t, h, live, 1, engine.Event{Kind: engine.Canceled, At: 4})
	prune(3)
	checkHistoryRows(t, db, "child_runs", 0)
	checkHistoryRows(t, db, "retired_runs", 3)
	if err := h.Append(ctx, pending, 0, start); !errors.Is(err, engine.ErrConflict) {
		t.Fatal("late child launch:", err)
	}
}

func TestTreeWriterRechecksEntireOversizedTree(t *testing.T) {
	ctx := t.Context()
	_, db, _ := historyDB(t)
	historySQL(t, db, `
		WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<130)
		INSERT INTO child_runs(parent,invocation,child,name,input_hash,ended,delivered)
			SELECT 'root',i,'child-'||i,'job','hash',2,1 FROM n;
		INSERT INTO events SELECT child,1,'{"kind":"started","at":1}' FROM child_runs;
		INSERT INTO events VALUES ('aaa',1,'{"kind":"started","at":1}'),('root',1,'{"kind":"started","at":1}');
		INSERT INTO events SELECT run,2,'{"kind":"finished","at":2}' FROM events;
		CREATE TRIGGER race AFTER INSERT ON retired_runs WHEN NEW.run='aaa' BEGIN
			INSERT INTO run_pins VALUES ('child-130');
		END;`)
	p := Policy{Runs: time.Hour}
	if got, err := PruneHistory(ctx, db, p, time.Now(), true); err != nil || got.Runs != 1 {
		t.Fatal(got, err)
	}
	checkHistoryRows(t, db, "child_runs", 130)
	historySQL(t, db, `DELETE FROM run_pins;
		CREATE TRIGGER abort_tree BEFORE DELETE ON events WHEN OLD.run='root' BEGIN
			SELECT raise(ABORT,'disk error');
		END;`)
	if got, err := PruneHistory(ctx, db, p, time.Now(), true); err == nil || got.Runs != 0 {
		t.Fatal(got, err)
	}
	checkHistoryRows(t, db, "child_runs", 130)
	checkHistoryRows(t, db, "events", 262)
	historySQL(t, db, `DROP TRIGGER abort_tree`)
	if got, err := PruneHistory(ctx, db, p, time.Now(), true); err != nil || got.Runs != 131 {
		t.Fatal(got, err)
	}
}

func TestVerifyChildRecoveryAndBackup(t *testing.T) {
	ctx := t.Context()
	h, db, path := historyDB(t)
	store := t.TempDir()
	if err := os.Mkdir(filepath.Join(store, "sha256"), 0700); err != nil {
		t.Fatal(err)
	}
	historySQL(t, db, `INSERT INTO pipeline_runs VALUES ('root','p','ci','rev','{}')`)
	const input, output = `"private input"`, `"private output"`
	dispatch := dispatchChildren("root", input, input)
	a, b := dispatch.Children[0], dispatch.Children[1]
	appendEvents(t, h, "root", 0, engine.Event{Kind: engine.Started, At: 1}, dispatch,
		engine.Event{Kind: engine.Waiting, At: 3, WakeAt: engine.ChildWake})
	damage := func(sqls ...string) {
		t.Helper()
		if err := Check(ctx, path, store, true); err != nil {
			t.Fatal(err)
		}
		for _, query := range sqls {
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.ExecContext(ctx, query); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
			err = checkJournal(ctx, tx, store, false)
			tx.Rollback()
			if err == nil || strings.Contains(err.Error(), "private") {
				t.Fatalf("accepted damage or leaked payload: %s: %v", query, err)
			}
		}
	}
	damage(`UPDATE child_runs SET input='"private damage"'`, `UPDATE child_runs SET input_hash='bad'`,
		`UPDATE child_runs SET child='other' WHERE invocation=1`, `DELETE FROM child_runs`,
		`UPDATE child_runs SET delivered=1`, `UPDATE child_runs SET name='other'`)
	plan, err := databasePlan(ctx, db, path, Policy{Runs: time.Hour}, time.Now())
	r := plan.Report
	if err != nil {
		t.Fatal(err)
	}
	checkCategory(t, r, "Checkpoints", 2*int64(len(input)), 0)
	historySQL(t, db, `INSERT INTO pipeline_runs VALUES (?,'p','ci','rev','{}')`, a.ID)
	appendEvents(t, h, a.ID, 0, engine.Event{Kind: engine.Started, At: 4, Input: a.Input}, childFinish(5, output))
	if err := h.FailChild(ctx, b.ID, errors.New("private rejection")); err != nil {
		t.Fatal(err)
	}
	damage(`UPDATE child_runs SET output='"private damage"' WHERE invocation=1`,
		`UPDATE child_runs SET ended=ended+1`, `UPDATE child_runs SET result_hash='bad'`,
		`UPDATE child_runs SET status='failed' WHERE invocation=1`,
		`UPDATE child_runs SET failure='private damage' WHERE invocation=2`,
		`DELETE FROM pipeline_runs WHERE run<>'root'`, `UPDATE pipeline_runs SET revision='other' WHERE run<>'root'`,
		`INSERT INTO run_endings SELECT child,'passed',5 FROM child_runs`)
	file := path + ".backup"
	if err := Backup(ctx, path, store, file); err != nil {
		t.Fatal(err)
	}
	if err := Restore(ctx, file, path+".copy", store+".copy"); err != nil {
		t.Fatal(err)
	}
	copyDB, err := history.Open(ctx, path+".copy")
	if err != nil {
		t.Fatal(err)
	}
	defer copyDB.Close()
	if got, err := copyDB.ChildResults(ctx, "root"); err != nil || len(got) != 2 || string(got[0].Output) != output || got[1].Error != "private rejection" {
		t.Fatal("lost child outcomes in backup:", err)
	}
	deliverChildren(t, h, "root", 3)
	appendEvents(t, h, "root", 4, engine.Event{Kind: engine.Finished, At: 12})
	damage(`UPDATE child_runs SET result_hash=input_hash`, `UPDATE child_runs SET delivered=0`,
		`UPDATE child_runs SET input='"private damage"'`, `DELETE FROM checkpoints`,
		`UPDATE checkpoints SET value='private damage'`, `DELETE FROM events WHERE run<>'root'`)
	if got, err := PruneHistory(ctx, db, Policy{Runs: time.Hour}, time.Now().Add(2*time.Hour), true); err != nil || got.Runs != 3 {
		t.Fatal(got, err)
	}
	for _, table := range []string{"child_runs", "pipeline_runs", "checkpoints", "run_endings"} {
		checkHistoryRows(t, db, table, 0)
	}
}

func TestMaintenanceWithoutChildSchema(t *testing.T) {
	ctx := t.Context()
	h, db, path := historyDB(t)
	appendEvents(t, h, "legacy", 0, engine.Event{Kind: engine.Started, At: 1}, engine.Event{Kind: engine.Finished, At: 2})
	historySQL(t, db, `DROP TABLE child_runs`)
	if err := Check(ctx, path, "", true); err != nil {
		t.Fatal(err)
	}
	if got, err := PruneHistory(ctx, db, Policy{Runs: time.Hour}, time.Now(), true); err != nil || got.Runs != 1 {
		t.Fatal(got, err)
	}
}
