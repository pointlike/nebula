package maintenance

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"nebula/internal/cluster"
	"nebula/internal/engine"
)

func TestPruneHistoryCommitFailure(t *testing.T) {
	ctx := t.Context()
	h, db, path := historyDB(t)
	ledger, err := cluster.OpenLedger(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	output := `{"kind":"tree","digest":"sha256:` + strings.Repeat("a", 64) + `","size":12}`
	appendEvents(t, h, "job", 0,
		engine.Event{Kind: engine.Started, At: 1},
		engine.Event{Kind: engine.Dispatched, At: 2, Private: true,
			Changes:  engine.Changes{Invocations: []engine.Invocation{{ID: 1, Kind: "step", Name: "snapshot"}}},
			Attempts: []engine.Attempt{{Invocation: 1, Number: 1, Input: []byte("null"), InputHash: fmt.Sprintf("%x", sha256.Sum256([]byte("null")))}}},
		engine.Event{Kind: engine.Completed, At: 3, Results: []engine.Result{
			{Invocation: 1, Attempt: 1, Handler: "snapshot", Output: []byte(output)},
		}},
		engine.Event{Kind: engine.Finished, At: 4})

	// Let every deletion and receipt transfer succeed, then fail COMMIT.
	historySQL(t, db, `PRAGMA foreign_keys=ON;
		INSERT INTO leases(token,generation,expires,agent,run,invocation,attempt) VALUES('token','generation',1,'worker','job',1,1);
		INSERT INTO logs(run,body) VALUES('job','[]');
		INSERT INTO run_access VALUES('job','alice','catalog','ci');
		CREATE TABLE hold_receipt(token TEXT REFERENCES leases(token) DEFERRABLE INITIALLY DEFERRED);
		INSERT INTO hold_receipt VALUES('token')`)
	p, now := Policy{Runs: time.Hour}, time.Now()
	got, err := PruneHistory(ctx, db, p, now, true)
	var sqlErr *sqlite.Error
	if !errors.As(err, &sqlErr) || sqlErr.Code() != sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY || got != (Pruned{}) {
		t.Fatalf("failed commit: %+v, %v", got, err)
	}
	checkHistoryRows(t, db, "retired_runs", 0)
	checkHistoryRows(t, db, "retired_receipts", 0)
	tables := []string{"logs", "previews", "checkpoints", "step_inputs", "run_objects", "run_exports", "run_access", "leases"}
	for _, table := range tables {
		checkHistoryRows(t, db, table, 1)
	}
	if err := Check(ctx, path, "", true); err != nil {
		t.Fatal(err)
	}
	events, err := h.Load(ctx, "job")
	if err != nil || len(events) != 4 || len(events[2].Results) != 1 || string(events[2].Results[0].Output) != output {
		t.Fatalf("lost committed result: %v", err)
	}

	historySQL(t, db, `DROP TABLE hold_receipt`)
	got, err = PruneHistory(ctx, db, p, now, true)
	if err != nil || got != (Pruned{Runs: 1, Logs: 1, Previews: 1}) {
		t.Fatalf("retry: %+v, %v", got, err)
	}
	for _, table := range tables {
		checkHistoryRows(t, db, table, 0)
	}
	checkHistoryRows(t, db, "events", 0)
	checkHistoryRows(t, db, `retired_runs WHERE run='job'`, 1)
	checkHistoryRows(t, db, `retired_receipts WHERE token='token' AND agent='worker'`, 1)
}
