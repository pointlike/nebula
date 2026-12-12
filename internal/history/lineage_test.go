package history

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/runs"
)

func TestLineageWindow(t *testing.T) {
	testLineageWindow(t, filepath.Join(t.TempDir(), "runs.db"))
}

func testLineageWindow(t *testing.T, path string) {
	ctx := t.Context()
	db := statsDB(t, path)
	input, output := []byte(`"private input"`), []byte(`"private output"`)
	start := engine.Event{Kind: engine.Started, At: 10, Input: input}
	var children []engine.ChildRequest
	child := func(i engine.ID) string { return engine.ChildID("matrix", i) }
	for _, invocation := range []engine.ID{2, 5, 9, 15, 19, 21} {
		children = append(children, engine.ChildRequest{ID: child(invocation), Name: "build", Invocation: invocation,
			Input: input, InputHash: hash(input)})
	}
	record(t, db, "matrix", start, engine.Event{Kind: engine.Dispatched, At: 11, Children: children,
		Changes: engine.Changes{Invocations: []engine.Invocation{{ID: 1, Name: "release"}}}})
	record(t, db, child(2), start, engine.Event{Kind: engine.Finished, At: 15, ChildOutput: output, OutputHash: hash(output)})
	if err := db.FailChild(ctx, child(5), errors.New("private rejection")); err != nil {
		t.Fatal(err)
	}
	record(t, db, child(9), start, engine.Event{Kind: engine.Waiting, At: 16, WakeAt: engine.ChildWake})
	record(t, db, child(15), start)
	record(t, db, child(19), start, engine.Event{Kind: engine.Canceled, At: 17})

	// Sparse invocation IDs, mixed terminal states, live data and undelivered
	// results. Totals describe the whole generation on every page.
	read := func(id string, after int) RunLink {
		t.Helper()
		r, err := db.Lineage(ctx, LineageQuery{ID: id, After: after, Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(r)
		if err != nil || strings.Contains(string(data), "private") || strings.Contains(string(data), hash(input)) {
			t.Fatalf("unexpected lineage: %s, %v", data, err)
		}
		return r
	}
	first := read("matrix", 0)
	if first.Name != "release" || first.Parent != nil || first.Total != 6 || first.Completed != 3 || first.Next != 5 ||
		len(first.Children) != 2 || first.Children[0].ID != child(2) || first.Children[0].Status != "passed" ||
		first.Children[1].Status != "failed" {
		t.Fatalf("first: %+v", first.Lineage)
	}
	second := read("matrix", first.Next)
	if second.Total != 6 || second.Completed != 3 || second.Next != 15 || len(second.Children) != 2 ||
		second.Children[0].Status != "waiting" || second.Children[1].Status != "interrupted" {
		t.Fatalf("second: %+v", second.Lineage)
	}
	last := read("matrix", second.Next)
	if last.Next != 0 || len(last.Children) != 2 || last.Children[0].Status != "canceled" || last.Children[1].Status != "pending" {
		t.Fatalf("last: %+v", last.Lineage)
	}
	if _, err := db.Heartbeat(ctx, child(15), nil); err != nil {
		t.Fatal(err)
	}
	leaf := read(child(15), 0)
	if leaf.Status != "running" || leaf.Children == nil || len(leaf.Children) != 0 || leaf.Parent == nil ||
		leaf.Parent.ID != "matrix" || leaf.Parent.Name != "release" || leaf.Parent.Invocation != 15 {
		t.Fatalf("leaf: %+v, parent: %+v", leaf, leaf.Parent)
	}
	results, err := db.ChildResults(ctx, "matrix")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Append(ctx, "matrix", 2, engine.Event{Kind: engine.ChildCompleted, At: time.Now().UnixMicro(), Results: results}); err != nil {
		t.Fatal(err)
	}
	if got := read("matrix", 0); !slices.Equal(got.Children, first.Children) || got.Completed != 3 {
		t.Fatalf("lost outcomes after delivery: %+v", got.Lineage)
	}
	if _, err := db.Lineage(ctx, LineageQuery{ID: "missing", Limit: 1}); !errors.Is(err, runs.ErrNotFound) {
		t.Fatalf("missing run: %v", err)
	}
}

func TestLineageArtifactReferences(t *testing.T) {
	testLineageArtifactReferences(t, filepath.Join(t.TempDir(), "runs.db"))
}

func testLineageArtifactReferences(t *testing.T, path string) {
	db := statsDB(t, path)
	digest := "sha256:" + strings.Repeat("a", 64)
	ref := json.RawMessage(`{"kind":"tree","size":42,"digest":"` + digest + `"}`)
	for _, id := range []string{"build", "rebuild"} {
		record(t, db, id, engine.Event{Kind: engine.Started, At: 1},
			engine.Event{Kind: engine.Completed, At: 2, Results: []engine.Result{{Handler: "snapshot", Output: ref}}})
	}
	if refs, err := db.ChildArtifacts(t.Context(), "build", ref); err != nil || len(refs) != 1 || refs[0].Digest != digest {
		t.Fatalf("subtree exports: %+v %v", refs, err)
	}
	record(t, db, "deploy", engine.Event{Kind: engine.Started, At: 3, Input: ref, Private: true})
	for _, test := range []struct {
		id        string
		artifacts bool
		want      []RelatedRun
	}{
		{"build", false, nil},
		{"build", true, []RelatedRun{{"deploy", "artifact-reference"}}},
		{"deploy", true, []RelatedRun{{"build", "artifact-producer"}, {"rebuild", "artifact-producer"}}},
	} {
		root, err := db.Lineage(t.Context(), LineageQuery{ID: test.id, Limit: 1, Artifacts: test.artifacts})
		if err != nil {
			t.Fatal(err)
		}
		slices.SortFunc(root.Related, func(a, b RelatedRun) int { return strings.Compare(a.ID, b.ID) })
		data, err := json.Marshal(root)
		if err != nil || strings.Contains(string(data), digest) || root.Total != 0 || !slices.Equal(root.Related, test.want) {
			t.Fatalf("%s: %s, %v", test.id, data, err)
		}
	}

	// Only committed completion edges in the visible scope may be followed.
	ctx := t.Context()
	if _, err := db.db.ExecContext(ctx, `
		CREATE TABLE trigger_deliveries(run TEXT, dedupe TEXT, status TEXT);
		INSERT INTO trigger_deliveries VALUES ('deploy','run:build','submitted'), ('deploy','run:rebuild','submitted');
		INSERT INTO pipeline_runs VALUES ('build','p','ci','old',''), ('rebuild','other','ci','rev',''), ('deploy','p','cd','new','');
		INSERT INTO run_access VALUES ('build','alice','manual','alice')`); err != nil {
		t.Fatal(err)
	}
	q := LineageQuery{ID: "deploy", Limit: 1, Scope: &runs.Scope{Projects: []string{"p"}}}
	if root, err := db.Lineage(ctx, q); err != nil || !slices.Equal(root.Related, []RelatedRun{{"build", "triggered-by"}}) {
		t.Fatalf("scoped trigger: %+v %v", root, err)
	}
	if _, err := db.db.ExecContext(ctx, `INSERT INTO retired_runs VALUES ('build')`); err != nil {
		t.Fatal(err)
	}
	var grants int
	if err := db.db.QueryRowContext(ctx, `SELECT count(*) FROM run_access WHERE run='build'`).Scan(&grants); err != nil || grants != 0 || db.HasExport(ctx, "build", digest) {
		t.Fatalf("retirement left access or exports: %d %v", grants, err)
	}
	if root, err := db.Lineage(ctx, q); err != nil || len(root.Related) != 0 {
		t.Fatalf("retired trigger: %+v %v", root, err)
	}
	if err := db.AppendLogs(ctx, "build", []runs.Log{{Text: "late"}}); !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("late logs: %v", err)
	}
}
