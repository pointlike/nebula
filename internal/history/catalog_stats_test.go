package history

import (
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"nebula/internal/engine"
)

func TestCatalogStatsAcrossPages(t *testing.T) {
	testCatalogStatsAcrossPages(t, filepath.Join(t.TempDir(), "history.db"))
}

func testCatalogStatsAcrossPages(t *testing.T, path string) {
	ctx := t.Context()
	db := statsDB(t, path)
	if _, err := db.db.ExecContext(ctx, `
		INSERT INTO pipeline_runs VALUES
			('pass','p','ci','old',''), ('fail','p','ci','new',''), ('cancel','p','ci','new',''),
			('queued','p','ci','new',''), ('other','else','ci','new','')`); err != nil {
		t.Fatal(err)
	}
	start := engine.Event{Kind: engine.Started, At: 10}
	record(t, db, "pass", start, engine.Event{Kind: engine.Finished, At: 20})
	record(t, db, "fail", start, engine.Event{Kind: engine.Finished, At: 35, Failure: "failed"})
	record(t, db, "cancel", start, engine.Event{Kind: engine.Canceled, At: 11})
	record(t, db, "other", start, engine.Event{Kind: engine.Finished, At: 12})
	for i := range 50 {
		id := fmt.Sprintf("recent-%d", i)
		if _, err := db.db.ExecContext(ctx, `INSERT INTO pipeline_runs VALUES(?,'p','ci','new','')`, id); err != nil {
			t.Fatal(err)
		}
		record(t, db, id, engine.Event{Kind: engine.Started, At: 40})
	}
	got, err := db.CatalogStats(ctx, "p", "ci")
	if err != nil || got.Total != 53 || got.Pending != 50 || got.Passed != 1 || got.Decided != 2 || got.MedianUs == nil || *got.MedianUs != 18 {
		t.Fatalf("overview: %+v %v", got, err)
	}
	want := []CatalogRun{
		{ID: "pass", StartedAt: 10, EndedAt: 20, Status: "passed"},
		{ID: "fail", StartedAt: 10, EndedAt: 35, Status: "failed"},
		{ID: "cancel", StartedAt: 10, EndedAt: 11, Status: "canceled"},
	}
	if !slices.Equal(got.Recent, want) {
		t.Fatalf("completed runs behind 50 open runs: %+v", got.Recent)
	}
	if empty, err := db.CatalogStats(ctx, "p", "empty"); err != nil || !reflect.DeepEqual(empty, CatalogStats{Recent: []CatalogRun{}}) {
		t.Fatalf("empty pipeline: %+v %v", empty, err)
	}
}
