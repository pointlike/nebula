package history

import (
	"bytes"
	"errors"
	"path/filepath"
	"testing"

	"nebula/internal/engine"
	"nebula/internal/runs"
)

func TestAttemptFamily(t *testing.T) {
	testAttemptFamily(t, filepath.Join(t.TempDir(), "runs.db"))
}

func testAttemptFamily(t *testing.T, path string) {
	ctx := t.Context()
	db := statsDB(t, path)
	if _, err := db.db.ExecContext(ctx, `INSERT INTO pipeline_runs VALUES
		('original','p','ci','rev',''), ('retry','p','ci','rev',''), ('diagnostic','p','ci','rev','')`); err != nil {
		t.Fatal(err)
	}
	first, second := []byte(`"secret"`), bytes.Repeat([]byte(" "), engine.PreviewLimit+1)
	second = append(second, "true"...)
	record(t, db, "original", engine.Event{Kind: engine.Started, At: 10},
		engine.Event{Kind: engine.Ready, Private: true, At: 11, Attempts: []engine.Attempt{
			{Invocation: 1, Number: 1, Input: first, InputHash: hash(first)},
			{Invocation: 2, Number: 1, Input: second, InputHash: hash(second)},
		}}, engine.Event{Kind: engine.Finished, At: 12, Failure: "failed"})
	retry := &engine.Rerun{Root: "original", Source: "original", Mode: "failed"}
	diagnostic := &engine.Rerun{Root: "original", Source: "retry", Mode: "selected", Steps: []engine.ID{2}, Only: true}
	record(t, db, "retry", engine.Event{Kind: engine.Started, At: 13, Rerun: retry}, engine.Event{Kind: engine.Finished, At: 14})
	record(t, db, "diagnostic", engine.Event{Kind: engine.Started, At: 15, Rerun: diagnostic}, engine.Event{Kind: engine.Finished, At: 16})
	scope := &runs.Scope{Pipelines: []string{"p/ci"}}
	for _, id := range []string{"original", "diagnostic", "retry"} {
		family, err := db.Attempts(ctx, id, scope)
		if err != nil || len(family) != 3 || family[0].ID != "original" || family[0].Status != "failed" ||
			family[1].Status != "passed" || !family[1].Rerun.Equal(retry) || !family[2].Rerun.Equal(diagnostic) {
			t.Fatalf("family from %s: %+v %v", id, family, err)
		}
	}
	if _, err := db.Attempts(ctx, "original", &runs.Scope{Projects: []string{"other"}}); !errors.Is(err, runs.ErrNotFound) {
		t.Fatalf("wrong scope: %v", err)
	}
	var n int
	if err := db.db.QueryRowContext(ctx, `SELECT count(*) FROM run_endings`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("isolated diagnostic generated a completion: %d %v", n, err)
	}
	stats, err := db.CatalogStats(ctx, "p", "ci")
	if err != nil || stats.Total != 2 || stats.Passed != 1 || stats.Pending != 0 {
		t.Fatalf("diagnostic contributed to pipeline totals: %+v %v", stats, err)
	}
	events, err := db.LoadRerun(ctx, "original")
	if err != nil || !bytes.Equal(events[1].Attempts[0].Input, first) || !bytes.Equal(events[1].Attempts[1].Input, second) {
		t.Fatalf("missing private command inputs: %v", err)
	}
	public, err := db.InspectEvents(ctx, "original", true)
	if err != nil || public[1].Attempts[0].Input != nil || public[1].Attempts[1].Input != nil {
		t.Fatalf("private inputs visible: %v", err)
	}
	if _, err := db.db.ExecContext(ctx, `UPDATE step_inputs SET value=? WHERE run='original'`, []byte{0xff}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.LoadRerun(ctx, "original"); err == nil {
		t.Fatal("damaged diagnostic input accepted")
	}
	if _, err := db.Load(ctx, "original"); err != nil {
		t.Fatalf("ordinary replay read diagnostic input: %v", err)
	}
}
