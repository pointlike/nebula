package history

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nebula/internal/engine"
	"nebula/internal/pgtest"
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
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := db.CatalogRecent(canceled, keys); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled query: %v", err)
	}
}

func TestCatalogRecentPlan(t *testing.T) {
	db := statsDB(t, filepath.Join(t.TempDir(), "history.db"))
	query, _ := db.catalogPicks(2)
	rows, err := db.readers.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, "p", "ci", "q", "build")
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
	for _, seek := range []string{"USING COVERING INDEX pipeline_scope", "SEARCH events USING PRIMARY KEY"} {
		if strings.Count(plan, seek) != 2 {
			t.Errorf("expected a %q lookup per requested pipeline:\n%s", seek, plan)
		}
	}
}
