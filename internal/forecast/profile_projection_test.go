package forecast_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"

	"nebula/internal/engine"
	"nebula/internal/forecast"
	"nebula/internal/history"
	"nebula/internal/insights"
	"nebula/internal/pgtest"
)

func TestProfileProjection(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testProfileProjection(t, filepath.Join(t.TempDir(), "history.db")) })
	t.Run("postgres", func(t *testing.T) { testProfileProjection(t, pgtest.Path(t)) })
}

func testProfileProjection(t *testing.T, path string) {
	ctx := t.Context()
	db, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	record := func(id string, events ...engine.Event) {
		t.Helper()
		for i, event := range events {
			if err := db.Append(ctx, id, i, event); err != nil {
				t.Fatal(err)
			}
		}
	}
	// The catalog root key can also be the name of a standalone child.
	data := []byte(`"private"`)
	hash := fmt.Sprintf("%x", sha256.Sum256(data))
	child := engine.ChildRequest{ID: engine.ChildID("parent", 1), Invocation: 1, Name: "release", Input: data, InputHash: hash}
	record("parent", engine.Event{Kind: engine.Started, At: 1},
		engine.Event{Kind: engine.Ready, At: 2, Children: []engine.ChildRequest{child}, Changes: engine.Changes{
			Invocations: []engine.Invocation{{ID: 1, Kind: "child", Name: child.Name}},
		}})
	record(child.ID, engine.Event{Kind: engine.Started, At: 10, Input: data},
		engine.Event{Kind: engine.Finished, At: 80, ChildOutput: data, OutputHash: hash,
			Changes: engine.Changes{Invocations: []engine.Invocation{{ID: 1, Kind: "pipeline", Name: child.Name}},
				Settled: []engine.Settlement{{ID: 1, Status: "passed"}}}})
	for i := range 4 {
		id := fmt.Sprint(i)
		at := int64(i+1) * 1000
		result := func(id engine.ID, delay int64) engine.Result {
			return engine.Result{Invocation: id, Attempt: 1, Output: data,
				Timing: &engine.Timing{StartedAt: at + delay, EndedAt: at + delay + 30}}
		}
		// Demand order differs from start order. "lint" fans out, and
		// parallel queue time is larger than time to first execution.
		results := []engine.Result{result(2, 60), result(3, 10), result(4, 20)}
		if i == 3 {
			results[0].Cache = &engine.CacheInfo{Status: "hit", Key: "private"}
		}
		record(id, engine.Event{Kind: engine.Started, At: at},
			engine.Event{Kind: engine.Dispatched, At: at + 1, Changes: engine.Changes{
				Invocations: []engine.Invocation{
					{ID: 1, Kind: "pipeline", Name: "release"},
					{ID: 2, Kind: "step", Name: "publish", Parent: 1},
					{ID: 3, Kind: "step", Name: "lint", Parent: 1},
					{ID: 4, Kind: "step", Name: "lint", Parent: 1},
				},
			}, Attempts: []engine.Attempt{{Invocation: 2, Number: 1}, {Invocation: 3, Number: 1}, {Invocation: 4, Number: 1}}},
			engine.Event{Kind: engine.Completed, At: at + 95, Results: results},
			engine.Event{Kind: engine.Finished, At: at + 100, Changes: engine.Changes{
				Settled: []engine.Settlement{{ID: 1, Status: "passed"}},
			}},
		)
	}
	if err := db.ProjectRecent(ctx, "release"); err != nil {
		t.Fatal(err)
	}
	if err := db.ScanStats(ctx, insights.Query{To: 10000}, func(row insights.Projection) {
		raw, err := json.Marshal(row)
		if err != nil || bytes.Contains(raw, data) || (row.Root != "") != engine.IsChildID(row.ID) {
			t.Errorf("projection %s: %v", raw, err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	s := forecast.New(db)
	p, err := s.Profile(ctx, insights.Identity{Pipeline: "release"})
	if err != nil {
		t.Fatal(err)
	}
	if e := p.Run(0); e.Samples != 3 || e.TypicalUs != 100 || p.StartDelayUs() != 10 {
		t.Fatalf("run %+v, delay %d", e, p.StartDelayUs())
	}
	if e, tail := p.Stage("release/publish", 10, insights.Placement{}); e.RemainingUs != 20 || e.Samples != 3 || tail.RemainingUs != 30 {
		t.Fatalf("step %+v, tail %+v", e, tail)
	}
	if e, tail := p.Stage("release/lint", 0, insights.Placement{}); e.Samples != 8 || tail.Samples != 0 {
		t.Fatalf("fan-out %+v, tail %+v", e, tail)
	}
	c, err := s.Child(ctx, insights.Identity{Pipeline: "parent"}, "release")
	if err != nil || c.Run(0).TypicalUs != 70 || c.StartDelayUs() != 0 {
		t.Fatalf("child %+v: %v", c.Run(0), err)
	}
}
