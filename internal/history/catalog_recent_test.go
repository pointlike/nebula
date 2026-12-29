package history

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nebula/internal/engine"
	"nebula/internal/pgtest"
	"nebula/internal/runs"
)

func TestCatalogRecent(t *testing.T) {
	t.Run("SQLite", func(t *testing.T) { testCatalogRecent(t, filepath.Join(t.TempDir(), "history.db")) })
	t.Run("Postgres", func(t *testing.T) { testCatalogRecent(t, pgtest.Path(t)) })
}

func testCatalogRecent(t *testing.T, path string) {
	ctx := t.Context()
	db := statsDB(t, path)
	if _, err := db.db.ExecContext(ctx, `
		INSERT INTO pipeline_runs VALUES
			('waiting','p','ci','old',''), ('live','p','ci','new',''), ('stale','p','ci','new',''),
			('unstarted','p','ci','new',''), ('canceled','p','ci','new',''),
			('a','p','ci','old',''), ('Z','p','ci','old',''), ('hidden','other','ci','new','');
		INSERT INTO launch_failures VALUES ('a',20,42,'private'), ('Z',20,23,'private'),
			('hidden',200,201,'private'), ('orphan',200,202,'private');
		INSERT INTO run_endings VALUES ('a','failed',42)`); err != nil {
		t.Fatal(err)
	}
	start := func(at int64) engine.Event { return engine.Event{Kind: engine.Started, At: at} }
	child := childRequest("waiting", 1)
	record(t, db, "waiting", start(10), engine.Event{Kind: engine.Ready, Children: []engine.ChildRequest{child}}, childWait())
	if _, err := db.db.ExecContext(ctx, `INSERT INTO pipeline_runs SELECT child,'p','ci','old','' FROM child_runs`); err != nil {
		t.Fatal(err)
	}
	record(t, db, child.ID, childStart(child))
	record(t, db, "stale", start(11))
	record(t, db, "live", start(12))
	record(t, db, "canceled", start(15), engine.Event{Kind: engine.Canceled, At: 60})

	// A passing diagnostic must not turn a failed pipeline green. It is
	// still present in global history and addressable by its exact ID.
	if _, err := db.db.ExecContext(ctx, `
		INSERT INTO pipeline_runs VALUES ('diag','p','ci','old','');
		INSERT INTO run_attempts VALUES ('diag','a','a',1)`); err != nil {
		t.Fatal(err)
	}
	record(t, db, "diag", start(210), engine.Event{Kind: engine.Finished, At: 211})
	q := runs.PageQuery{Project: "p", Pipeline: "ci", Limit: 1}
	page, err := db.Page(ctx, q)
	if err != nil || len(page.Runs) != 1 || page.Runs[0].ID != "a" || page.Next == nil || page.Next.ID != "a" {
		t.Fatalf("latest launch: %+v %v", page, err)
	}
	q.Before = page.Next
	page, err = db.Page(ctx, q)
	if err != nil || len(page.Runs) != 1 || page.Runs[0].ID != "Z" {
		t.Fatalf("previous launch: %+v %v", page, err)
	}
	for _, query := range []runs.PageQuery{
		{Limit: 1},
		{Project: "p", Pipeline: "ci", ID: "diag", Limit: 1},
		{Project: "p", Pipeline: "ci", History: true, Limit: 1},
	} {
		page, err := db.Page(ctx, query)
		if err != nil || len(page.Runs) != 1 || page.Runs[0].ID != "diag" || !page.Runs[0].Diagnostic {
			t.Fatalf("missing diagnostic for %+v: %+v %v", query, page, err)
		}
	}

	// This pipeline alone fills the global page. Its run IDs sort in the
	// opposite direction from start times, and completion order differs too.
	for i := range 60 {
		id := fmt.Sprintf("job-%02d", 59-i)
		if _, err := db.db.ExecContext(ctx, `INSERT INTO pipeline_runs VALUES (?,'other','build','rev','')`, id); err != nil {
			t.Fatal(err)
		}
		record(t, db, id, start(100+int64(i)), engine.Event{Kind: engine.Finished, At: 300 - int64(i)})
	}
	if _, err := db.Heartbeat(ctx, "live", nil); err != nil {
		t.Fatal(err)
	}
	keys := []string{"p/ci", "other/build", "p/empty"}
	got, err := db.CatalogRecent(ctx, keys)
	if err != nil || len(got) != 18 {
		t.Fatalf("recent: %+v %v", got, err)
	}
	for i, r := range got[:12] {
		if r.Project != "other" || r.Pipeline != "build" || r.ID != fmt.Sprintf("job-%02d", i) || r.Status != "passed" ||
			r.StartedAt != 159-int64(i) || r.EndedAt != 241+int64(i) {
			t.Fatalf("busy run %d: %+v", i, r)
		}
	}
	want := []CatalogRun{
		{ID: "a", StartedAt: 20, EndedAt: 42, Status: "failed"},
		{ID: "Z", StartedAt: 20, EndedAt: 23, Status: "failed"},
		{ID: "canceled", StartedAt: 15, EndedAt: 60, Status: "canceled"},
		{ID: "live", StartedAt: 12, Status: "running"},
		{ID: "stale", StartedAt: 11, Status: "interrupted"},
		{ID: "waiting", StartedAt: 10, Status: "waiting"},
	}
	for i, r := range got[12:] {
		if r.Project != "p" || r.Pipeline != "ci" || r.ID != want[i].ID || r.Status != want[i].Status ||
			r.StartedAt != want[i].StartedAt || r.EndedAt != want[i].EndedAt {
			t.Fatalf("quiet run %d: %+v", i, r)
		}
	}
	stats, err := db.CatalogStats(ctx, "p", "ci")
	if err != nil || stats.Total != 6 || stats.Pending != 3 || stats.Decided != 2 || stats.Passed != 0 ||
		stats.MedianUs == nil || *stats.MedianUs != 13 || !slices.Equal(stats.Recent, want[:3]) {
		t.Fatalf("quiet stats: %+v %v", stats, err)
	}
	stats, err = db.CatalogStats(ctx, "other", "build")
	if err != nil || stats.Total != 60 || stats.Passed != 60 || stats.MedianUs == nil || *stats.MedianUs != 141 || len(stats.Recent) != 32 {
		t.Fatalf("busy stats: %+v %v", stats, err)
	}
	for i, r := range stats.Recent {
		if r.ID != fmt.Sprintf("job-%02d", i) {
			t.Fatalf("completed run %d: %+v", i, r)
		}
	}
	// A live start ties the newest completed run. The merge must apply
	// the ID tiebreaker and the per-key limit across both populations.
	if _, err := db.db.ExecContext(ctx, `INSERT INTO pipeline_runs VALUES ('new','other','build','rev','')`); err != nil {
		t.Fatal(err)
	}
	record(t, db, "new", start(159))
	got, err = db.CatalogRecent(ctx, []string{"other/build"})
	if err != nil || len(got) != 12 || got[0].ID != "new" || got[1].ID != "job-00" || got[11].ID != "job-10" {
		t.Fatalf("merged page: %+v %v", got, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := db.CatalogRecent(canceled, keys); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled query: %v", err)
	}
}

func TestCatalogRecentPlan(t *testing.T) {
	db := statsDB(t, filepath.Join(t.TempDir(), "history.db"))
	query, _ := db.catalogPicks(2)
	rows, err := db.readers.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, "p", "ci", "p", "ci", "q", "build", "q", "build")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan string
	for rows.Next() {
		var n int
		var detail string
		if err := rows.Scan(&n, &n, &n, &detail); err != nil {
			t.Fatal(err)
		}
		plan += detail + "\n"
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, seek := range []string{"SEARCH p USING INDEX catalog_time", "MERGE (UNION ALL)", "SEARCH events USING PRIMARY KEY"} {
		if strings.Count(plan, seek) != 2 {
			t.Errorf("expected a %q lookup per requested pipeline:\n%s", seek, plan)
		}
	}
}

func TestCatalogStartIndexLifecycle(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "runs.db")
	// Simulate a pre-index store, including a rejected launch and a run
	// with no run_endings record. Reopening must preserve both.
	legacy, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	if _, err := legacy.ExecContext(ctx, journalSchema+runSchema+`
		INSERT INTO pipeline_runs VALUES ('old','p','ci','r',''),('failed','p','ci','r','');
		INSERT INTO events VALUES ('old',1,'{"kind":"started","at":4}');
		INSERT INTO launch_failures VALUES ('failed',5,9,'message')`); err != nil {
		t.Fatal(err)
	}
	db := statsDB(t, path)
	check := func(want string) {
		t.Helper()
		rows, err := db.CatalogRecent(ctx, []string{"p/ci"})
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, r := range rows {
			ids = append(ids, fmt.Sprintf("%s:%d", r.ID, r.StartedAt))
		}
		if got := strings.Join(ids, ","); got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	}
	check("failed:5,old:4")
	if _, err := db.db.ExecContext(ctx, `INSERT INTO pipeline_runs VALUES ('live','p','ci','r',''),('diag','p','ci','r','');
		INSERT INTO run_attempts VALUES ('diag','old','old',1)`); err != nil {
		t.Fatal(err)
	}
	event := engine.Event{Kind: engine.Started, At: 7}
	record(t, db, "diag", event)
	check("failed:5,old:4") // unstarted and diagnostic runs aren't launches
	record(t, db, "live", event)
	check("live:7,failed:5,old:4")
	if err := db.Append(ctx, "live", 1, engine.Event{Kind: engine.Finished, At: 8}); err != nil {
		t.Fatal(err)
	}
	var at int64
	if err := db.db.QueryRowContext(ctx, `SELECT started FROM catalog_starts WHERE run='live'`).Scan(&at); err != nil || at != 7 {
		t.Fatalf("indexed start %d, %v", at, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = statsDB(t, path)
	check("live:7,failed:5,old:4")
	// A maintenance transaction that rolls back must also restore its
	// index rows. The committed delete below must remove them.
	tx, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM pipeline_runs WHERE run='live'`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	check("live:7,failed:5,old:4")
	// History retention removes membership and the journal atomically.
	if _, err := db.db.ExecContext(ctx, `DELETE FROM pipeline_runs WHERE run IN ('failed','live')`); err != nil {
		t.Fatal(err)
	}
	check("old:4")
	if _, err := db.db.ExecContext(ctx, `INSERT INTO pipeline_runs VALUES ('live','p','ci','r','')`); err != nil {
		t.Fatal(err)
	}
	check("live:7,old:4") // linking after journal creation
}
