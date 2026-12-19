//go:build unix

package maintenance

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"nebula/internal/artifact"
	"nebula/internal/catalog"
	"nebula/internal/engine"
	"nebula/internal/history"
)

func TestStoragePlanMatchesPrunePreview(t *testing.T) {
	ctx := t.Context()
	_, db, path := historyDB(t)
	if _, err := catalog.Open(ctx, db); err != nil {
		t.Fatal(err)
	}
	s := Service{Path: path, Artifacts: t.TempDir()}
	if err := RegisterStore(ctx, path, s.Artifacts, false); err != nil {
		t.Fatal(err)
	}
	// The old run's revision and archive only become eligible on a later
	// pass. The independent log rule also affects the newest retained run.
	live, orphan := strings.Repeat("a", 64), strings.Repeat("b", 64)
	for _, sum := range []string{live, orphan} {
		putObject(t, s.Artifacts, "sha256/"+sum+".tar", "test", time.Now().Add(-48*time.Hour))
	}
	historySQL(t, db, `
		INSERT INTO pipeline_runs VALUES ('old','p','ci','used','{}'),('new','p','ci','used','{}');
		INSERT INTO launch_failures VALUES ('old',1,2,'failed'),('new',2,3,'failed');
		INSERT INTO logs(run,body) VALUES ('old','[]'),('old','[]'),('new','[]');
		INSERT INTO previews VALUES ('old',2,X'00'),('new',2,X'01');
		INSERT INTO pipeline_revisions VALUES ('p','ci','used',1,''),('p','ci','unused',1,'');
		INSERT INTO bundles SELECT digest,X'00',X'7B7D','job.ts' FROM pipeline_revisions;
		INSERT INTO run_objects VALUES ('old',?)`, "sha256:"+live)
	version := func() int {
		var v int
		if err := db.QueryRowContext(ctx, `PRAGMA data_version`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	before := version()
	settings := Settings{Runs: "1d", KeepLast: 1, Logs: "24h", Revisions: "2d", UnusedArtifacts: "1d"}
	plan, err := s.Plan(ctx, settings)
	if err != nil {
		t.Fatal(err)
	}
	if version() != before || s.Retention.Enabled() || plan.Report.Retention != settings || plan.Report.Runs != 2 {
		t.Fatalf("unexpected state after preview: %+v", plan)
	}
	checkObjects(t, s.Artifacts, true, "sha256/"+live+".tar", "sha256/"+orphan+".tar")
	checkCategory(t, plan.Report, "Artifacts", 8, 4)
	checkCategory(t, plan.Report, "Revisions", 6, 3)
	checkCategory(t, plan.Report, "Logs", 6, 6)
	checkCategory(t, plan.Report, "Previews", 2, 1)
	s.Retention = settings
	want, err := s.Prune(ctx, false)
	if err != nil || want.Pruned != (Pruned{Runs: 1, Logs: 3, Previews: 1, Revisions: 1, Bundles: 1}) ||
		!reflect.DeepEqual(plan.Summary, want) {
		t.Fatalf("plan %+v, prune preview %+v, %v", plan.Summary, want, err)
	}
}

func TestStoragePlanDefersBusyStore(t *testing.T) {
	_, _, path := historyDB(t)
	s := Service{Path: path, Artifacts: t.TempDir()}
	if err := WithStoreLock(s.Artifacts, true, func() error {
		plan, err := s.Plan(t.Context(), Settings{UnusedArtifacts: "1d"})
		if err != nil || len(plan.Summary.Files) != 0 || len(plan.Summary.Notes) == 0 || len(plan.Report.Notes) == 0 {
			t.Fatalf("expected file estimate to be deferred: %+v, %v", plan, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSweepRespectsJournalOwnershipAndReaders(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	s := Service{Path: filepath.Join(dir, "run.db"), Artifacts: filepath.Join(dir, "build"),
		Retention: Settings{UnusedArtifacts: "1d"}}
	open := func(path string) *history.Store {
		t.Helper()
		h, err := history.Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { h.Close() })
		if err := RegisterStore(ctx, path, s.Artifacts, false); err != nil {
			t.Fatal(err)
		}
		return h
	}
	h := open(s.Path)
	objects, err := artifact.Open(s.Artifacts)
	if err != nil {
		t.Fatal(err)
	}
	create := func(value string) artifact.Ref {
		t.Helper()
		src := t.TempDir()
		if err := os.WriteFile(filepath.Join(src, "content"), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		ref, err := objects.Snapshot(ctx, src, []string{"."})
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(s.Artifacts, "sha256", strings.TrimPrefix(ref.Digest, "sha256:")+".tar")
		if err := os.Chtimes(file, time.Now(), time.Now().Add(-48*time.Hour)); err != nil {
			t.Fatal(err)
		}
		return ref
	}
	source, input, result, orphan := create("source"), create("input"), create("result"), create("orphan")
	data, _ := json.Marshal(input)
	r := engine.Run{ID: "test", History: h, Definition: "build", Private: true,
		Input: json.RawMessage(`{"nested":["` + strings.Replace(source.Digest, "sha", `\u0073ha`, 1) + `"]}`),
		Steps: engine.Registry{"build": engine.Step(func(context.Context, artifact.Ref) (artifact.Ref, error) {
			return result, nil
		})}}
	next := func(res []engine.Result) (engine.Turn, error) {
		if res == nil {
			return engine.Turn{Changes: engine.Changes{Invocations: []engine.Invocation{{ID: 1, Kind: "step", Name: "build"}}},
				Commands: []engine.Command{{ID: 1, Input: data}}}, nil
		}
		return engine.Turn{Output: res[0].Output}, nil
	}
	if _, err := r.Execute(ctx, next); err != nil {
		t.Fatal(err)
	}
	prune := func(apply bool, deferred bool) {
		t.Helper()
		summary, err := s.Prune(ctx, apply)
		if err != nil || (len(summary.Notes) > 0) != deferred {
			t.Fatalf("prune %v: %+v %v", apply, summary, err)
		}
		if !deferred {
			var freed int64
			for _, row := range summary.Files {
				freed += row.Reclaimable
			}
			if freed != orphan.Size {
				t.Fatalf("unexpected reclaimed bytes: %+v", summary)
			}
		}
	}
	prune(false, false)
	if err := WithStoreLock(s.Artifacts, false, func() error {
		prune(true, true)
		return objects.Verify(ctx, orphan)
	}); err != nil {
		t.Fatal(err)
	}
	prune(true, false)
	if err := objects.Verify(ctx, orphan); err == nil {
		t.Fatal("orphan survived sweep")
	}
	for _, ref := range []artifact.Ref{source, input, result} {
		if err := objects.Verify(ctx, ref); err != nil {
			t.Fatal(err)
		}
	}
	r.Resume, r.Steps = true, nil
	r.Verify = func(ctx context.Context, handler string, output json.RawMessage) error {
		var ref artifact.Ref
		if err := json.Unmarshal(output, &ref); err != nil {
			return err
		}
		return objects.Verify(ctx, ref)
	}
	if _, err := r.Execute(ctx, next); err != nil {
		t.Fatal(err)
	}
	open(filepath.Join(dir, "another.db"))
	other := create("other")
	prune(true, true)
	if err := objects.Verify(ctx, other); err != nil {
		t.Fatal(err)
	}
}

func TestSweepAbortsAfterNewReference(t *testing.T) {
	ctx := t.Context()
	s := Service{Path: filepath.Join(t.TempDir(), "jobs.db")}
	h, err := history.Open(ctx, s.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	db, err := Open(ctx, s.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if safe, err := s.mark(ctx, db, true); err != nil || !safe {
		t.Fatal(safe, err)
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	if _, err := h.Heartbeat(ctx, "another", nil); err != nil {
		t.Fatal(err)
	}
	if removed, err := removeObject(ctx, db, digest, func() error { return nil }); !removed || err != nil {
		t.Fatalf("unrelated heartbeat stopped sweep: %v", err)
	}
	if err := h.Append(ctx, "later", 0, engine.Event{Kind: engine.Started, Input: json.RawMessage(`"` + digest + `"`)}); err != nil {
		t.Fatal(err)
	}
	_, err = removeObject(ctx, db, digest, func() error { t.Fatal("deleted live object"); return nil })
	if !errors.Is(err, errRootsChanged) {
		t.Fatal(err)
	}
}

func TestSweepMarksCatalogAndSignals(t *testing.T) {
	ctx := t.Context()
	h, db, path := historyDB(t)
	if _, err := catalog.Open(ctx, db); err != nil {
		t.Fatal(err)
	}
	digest := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	historySQL(t, db, `INSERT INTO bundles VALUES ('revision',?1,?2,'job.ts');
		INSERT INTO source_events VALUES('receipt','src','event','hash','config',1,1,'event',0,1,1,71,?3);
		INSERT INTO pipeline_runs VALUES('failed','project','job','revision',?4);
		INSERT INTO launch_failures VALUES('failed',1,2,'failed')`, digest("a"), digest("b"), digest("c"), digest("d"))
	if err := h.Append(ctx, "run", 0, engine.Event{Kind: engine.Started, At: 1}); err != nil {
		t.Fatal(err)
	}
	msg := history.Signal{Run: "run", Name: "in", Key: "k", ID: "first",
		Data: json.RawMessage(`["` + digest("e") + `","` + digest("f") + `"]`)}
	if _, err := h.SendSignal(ctx, msg); err != nil {
		t.Fatal(err)
	}
	s := Service{Path: path}
	if safe, err := s.mark(ctx, db, true); !safe || err != nil {
		t.Fatal(safe, err)
	}
	checkHistoryRows(t, db, "temp.live_objects", 6)
	historySQL(t, db, `INSERT INTO bundles VALUES ('late',?1,'{}','late.ts')`, digest("0"))
	_, err := removeObject(ctx, db, digest("0"), func() error { t.Fatal("deleted new catalog reference"); return nil })
	if !errors.Is(err, errRootsChanged) {
		t.Fatal(err)
	}
}

func TestSweepRespectsPrivateChildReferences(t *testing.T) {
	ctx := t.Context()
	h, db, path := historyDB(t)
	s := Service{Path: path, Artifacts: t.TempDir(), Retention: Settings{Runs: "1d", UnusedArtifacts: "1d"}}
	if err := RegisterStore(ctx, path, s.Artifacts, false); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	input, output := strings.Repeat("a", 64), strings.Repeat("b", 64)
	archive := func(hash string) string { return "sha256/" + hash + ".tar" }
	sweep := func(runs, bytes int64) {
		t.Helper()
		n, err := s.Prune(ctx, true)
		if err != nil || n.Runs != runs || len(n.Files) == 0 || n.Files[0].Reclaimable != bytes {
			t.Fatalf("prune: %+v %v", n, err)
		}
	}
	putObject(t, s.Artifacts, archive(input), "in", old)
	dispatch := dispatchChildren("parent", `{"ref":"sha256:`+input+`"}`)
	appendEvents(t, h, "parent", 0, engine.Event{Kind: engine.Started, At: 1}, dispatch)
	sweep(0, 0) // The child has no journal yet.
	c := dispatch.Children[0]
	putObject(t, s.Artifacts, archive(output), "out", old)
	appendEvents(t, h, c.ID, 0, engine.Event{Kind: engine.Started, At: 3, Input: c.Input},
		childFinish(4, `["sha256:`+output+`"]`))
	sweep(0, 0) // The output has no parent checkpoint yet.
	deliverChildren(t, h, "parent", 2)
	appendEvents(t, h, "parent", 3, engine.Event{Kind: engine.Finished, At: 11})
	if err := Pin(ctx, db, "parent", true); err != nil {
		t.Fatal(err)
	}
	sweep(0, 0)
	if err := Pin(ctx, db, "parent", false); err != nil {
		t.Fatal(err)
	}
	sweep(2, 0)
	checkObjects(t, s.Artifacts, true, archive(input), archive(output))
	sweep(0, 5)
	checkObjects(t, s.Artifacts, false, archive(input), archive(output))
}
