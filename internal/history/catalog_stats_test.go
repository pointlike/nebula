package history

import (
	"fmt"
	"path/filepath"
	"testing"

	"nebula/internal/engine"
)

func TestCatalogStatsAcrossPages(t *testing.T) {
	ctx := t.Context()
	db := statsDB(t, filepath.Join(t.TempDir(), "history.db"))
	if _, err := db.db.ExecContext(ctx, `
		INSERT INTO pipeline_runs VALUES
			('pass','p','ci','old',X''), ('fail','p','ci','new',X''), ('cancel','p','ci','new',X''),
			('queued','p','ci','new',X''), ('other','else','ci','new',X'')`); err != nil {
		t.Fatal(err)
	}
	start := engine.Event{Kind: engine.Started, At: 10}
	record(t, db, "pass", start, engine.Event{Kind: engine.Finished, At: 20})
	record(t, db, "fail", start, engine.Event{Kind: engine.Finished, At: 35, Failure: "failed"})
	record(t, db, "cancel", start, engine.Event{Kind: engine.Canceled, At: 11})
	record(t, db, "other", start, engine.Event{Kind: engine.Finished, At: 12})
	for i := range 50 {
		id := fmt.Sprintf("recent-%d", i)
		if _, err := db.db.ExecContext(ctx, `INSERT INTO pipeline_runs VALUES(?,'p','ci','new',X'')`, id); err != nil {
			t.Fatal(err)
		}
		record(t, db, id, engine.Event{Kind: engine.Started, At: 40})
	}
	got, err := db.CatalogStats(ctx, "p", "ci")
	if err != nil || got.Total != 53 || got.Pending != 50 || got.Passed != 1 || got.Decided != 2 || got.MedianUs == nil || *got.MedianUs != 18 {
		t.Fatalf("overview: %+v %v", got, err)
	}
	if empty, err := db.CatalogStats(ctx, "p", "empty"); err != nil || empty != (CatalogStats{}) {
		t.Fatalf("empty pipeline: %+v %v", empty, err)
	}
}
