//go:build unix

package maintenance

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nebula/internal/artifact"
	"nebula/internal/catalog"
	"nebula/internal/engine"
	"nebula/internal/history"
)

func TestSweepRespectsJournalOwnershipAndReaders(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	s := Service{Path: filepath.Join(dir, "run.db"), Artifacts: filepath.Join(dir, "build"),
		Retention: Settings{UnusedArtifacts: "1d"}}
	open := func(path string) *history.SQLite {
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
