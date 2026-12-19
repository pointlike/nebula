package maintenance

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"nebula/internal/engine"
)

func TestRerunRetention(t *testing.T) {
	testRerunRetention(t, filepath.Join(t.TempDir(), "history.db"))
}

func testRerunRetention(t *testing.T, path string) {
	ctx := t.Context()
	store, db, _ := historyAt(t, path)
	add := func(id string, seq int, e engine.Event) {
		t.Helper()
		if err := store.Append(ctx, id, seq, e); err != nil {
			t.Fatal(err)
		}
	}
	add("source", 0, engine.Event{Kind: engine.Started, At: 1})
	add("source", 1, engine.Event{Kind: engine.Finished, At: 2})
	add("new", 0, engine.Event{Kind: engine.Started, At: 3, Rerun: &engine.Rerun{Source: "source", Root: "source", Mode: "selected", Steps: []engine.ID{1}}})
	historySQL(t, db, `INSERT INTO step_inputs VALUES('source',1,'[]')`)
	now := time.Now()
	prune := func(want int64) {
		t.Helper()
		n, err := PruneHistory(ctx, db, Policy{Runs: time.Hour}, now, true)
		if err != nil || n.Runs != want {
			t.Fatalf("pruned %+v, want %d: %v", n, want, err)
		}
	}
	prune(0)
	checkHistoryRows(t, db, "step_inputs", 1)
	add("new", 1, engine.Event{Kind: engine.Finished, At: now.UnixMicro()})
	prune(1)
	checkHistoryRows(t, db, "step_inputs", 0)
	if err := store.Append(ctx, "late", 0, engine.Event{Kind: engine.Started, At: now.UnixMicro(),
		Rerun: &engine.Rerun{Root: "source", Source: "source", Mode: "all"}}); !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("started from a source retired since planning: %v", err)
	}
	family, err := store.Attempts(ctx, "new", nil)
	if err != nil || len(family) != 1 || family[0].ID != "new" || family[0].Rerun.Source != "source" {
		t.Fatalf("attempt after retention: %+v %v", family, err)
	}
	now = now.Add(2 * time.Hour)
	prune(1)
	checkHistoryRows(t, db, "run_attempts", 0)
}
