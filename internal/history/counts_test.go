package history

import (
	"path/filepath"
	"strings"
	"testing"

	"nebula/internal/engine"
	"nebula/internal/pgtest"
	"nebula/internal/runs"
)

func TestHistoryCounts(t *testing.T) {
	t.Run("SQLite", func(t *testing.T) { testHistoryCounts(t, filepath.Join(t.TempDir(), "history.db")) })
	t.Run("Postgres", func(t *testing.T) { testHistoryCounts(t, pgtest.Path(t)) })
}

func TestHistoryCountPlan(t *testing.T) {
	db := statsDB(t, filepath.Join(t.TempDir(), "runs.db"))
	for _, q := range []runs.PageQuery{{}, {Since: 5}, {Scope: &runs.Scope{Pipelines: []string{"p/ci"}}}, {Project: "p"}} {
		q.History = true
		query, args := db.countSQL(q)
		plan := historyPlan(t, db, query, args)
		if strings.Contains(plan, "SCAN events\n") || strings.Contains(plan, "SCAN pipeline_runs") ||
			strings.Contains(plan, "MATERIALIZE outcomes") || strings.Contains(plan, "TEMP B-TREE") {
			t.Errorf("expensive history count for %+v:\n%s", q, plan)
		}
	}
}

func testHistoryCounts(t *testing.T, path string) {
	ctx := t.Context()
	db := statsDB(t, path)
	if _, err := db.db.ExecContext(ctx, `
		INSERT INTO pipeline_runs VALUES
			('root','p','ci','A%_',''), ('queued','p','ci','A%_',''), ('stale','p','ci','abc',''),
			('between','p','ci','abc',''), ('failed','p','ci','abc',''), ('rejected','p','ci','abc',''),
			('diagnostic','p','ci','abc',''), ('unstarted','p','ci','abc',''), ('hidden','p','other','abc','');
		INSERT INTO run_attempts VALUES ('diagnostic','root','root',1);
		INSERT INTO launch_failures VALUES ('rejected',21,22,'private'), ('orphan',21,22,'private');
		INSERT INTO run_endings VALUES ('rejected','failed',22);
		INSERT INTO run_access VALUES ('root','','catalog',''), ('queued','','catalog','');`); err != nil {
		t.Fatal(err)
	}
	start := engine.Event{Kind: engine.Started, At: 20}
	end := engine.Event{Kind: engine.Finished, At: 21, Failure: "private"}
	child := childRequest("root", 1)
	record(t, db, "root", start, engine.Event{Kind: engine.Ready, Children: []engine.ChildRequest{child}}, childWait())
	if _, err := db.db.ExecContext(ctx, `INSERT INTO pipeline_runs SELECT child,'p','ci','A%_','' FROM child_runs`); err != nil {
		t.Fatal(err)
	}
	record(t, db, child.ID, childStart(child), end)
	for _, id := range []string{"failed", "diagnostic", "raw"} {
		record(t, db, id, start, end)
	}
	record(t, db, "stale", start)
	for _, id := range []string{"queued", "between", "hidden"} {
		record(t, db, id, start)
		if _, err := db.Heartbeat(ctx, id, nil); err != nil {
			t.Fatal(err)
		}
	}
	scope := &runs.Scope{Pipelines: []string{"p/ci"}}
	for q, want := range map[runs.PageQuery]RunCounts{
		{}:                              {All: 10, Failed: 5, Active: 4, Waiting: 2},
		{Scope: scope}:                  {All: 8, Failed: 4, Active: 3, Waiting: 2},
		{Scope: scope, Since: 20}:       {All: 7, Failed: 3, Active: 3, Waiting: 2},
		{Scope: scope, Since: 21}:       {All: 1, Failed: 1},
		{Scope: scope, Revision: "a%_"}: {All: 3, Failed: 1, Active: 2, Waiting: 1},
		{Scope: scope, Source: "manual", Search: "P/ci"}:                                                  {All: 2, Active: 2, Waiting: 1},
		{Scope: scope, Project: "p", Pipeline: "ci", Phase: "failed", Before: &runs.Cursor{StartedAt: 1}}: {All: 8, Failed: 4, Active: 3, Waiting: 2},
		{Scope: scope, Status: "active", Search: "failed"}:                                                {All: 1, Failed: 1},
		{Scope: scope, ID: "hidden"}:                                                                      {},
		{Scope: scope, Pipeline: "other"}:                                                                 {},
		{Scope: &runs.Scope{}}:                                                                            {},
	} {
		q.History, q.Limit = true, 1
		s := runs.Service{Live: func(ids []string) map[string]runs.Execution {
			for _, id := range ids {
				if id == "stale" || id == "hidden" && q.Scope != nil {
					t.Fatalf("sampled unauthorized or stale run %q", id)
				}
			}
			return map[string]runs.Execution{"between": {Phase: "waiting"}, "queued": {Phase: "queued"}}
		}}
		got, err := db.HistoryCounts(ctx, q, s.ProjectLive)
		if err != nil || got == nil || *got != want {
			t.Errorf("%+v: got %+v, %v; want %+v", q, got, err, want)
		}
	}
}

func TestHistoryCountBounds(t *testing.T) {
	db := statsDB(t, filepath.Join(t.TempDir(), "runs.db"))
	ctx := t.Context()
	if _, err := db.db.ExecContext(ctx, `
		WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<?)
		INSERT INTO events SELECT 'job-'||i,1,'{"kind":"started","at":1}' FROM seq`, countBatch+1); err != nil {
		t.Fatal(err)
	}
	for _, search := range []string{"", "absent"} {
		got, err := db.HistoryCounts(ctx, runs.PageQuery{History: true, Search: search}, func([]runs.Summary) {
			t.Fatal("sampled an incomplete batch")
		})
		if err != nil || got != nil {
			t.Fatalf("partial totals: %+v, %v", got, err)
		}
	}
	// All outcomes are now projected. No last-event reads are needed.
	if _, err := db.db.ExecContext(ctx, `INSERT INTO run_endings SELECT run,'failed',2 FROM events;
		INSERT INTO events SELECT run,2,'broken' FROM run_endings`); err != nil {
		t.Fatal(err)
	}
	got, err := db.HistoryCounts(ctx, runs.PageQuery{History: true}, runs.Service{}.ProjectLive)
	if err != nil || got == nil || *got != (RunCounts{All: countBatch + 1, Failed: countBatch + 1}) {
		t.Fatalf("projected totals: %+v, %v", got, err)
	}
}
