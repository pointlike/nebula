package history

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"nebula/internal/engine"
	"nebula/internal/insights"
	"nebula/internal/resource"
	"nebula/internal/runs"
)

func statsDB(t testing.TB, path string) *Store {
	t.Helper()
	db, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func record(t testing.TB, db *Store, run string, events ...engine.Event) {
	t.Helper()
	for version, event := range events {
		if err := db.Append(t.Context(), run, version, event); err != nil {
			t.Fatal(err)
		}
	}
}

func catchUp(t testing.TB, db *Store) {
	t.Helper()
	for {
		more, err := db.ProjectStats(t.Context(), 2)
		if err != nil {
			t.Fatal(err)
		}
		if !more {
			return
		}
	}
}

func TestExecutionStatsBackfillAndRestart(t *testing.T) {
	testExecutionStatsBackfillAndRestart(t, filepath.Join(t.TempDir(), "history.db"))
}

func testExecutionStatsBackfillAndRestart(t *testing.T, path string) {
	ctx := t.Context()
	writer := statsDB(t, path)
	if _, err := writer.db.ExecContext(ctx, `
		INSERT INTO pipeline_runs VALUES('build','p','ci','rev',''),('rejected','p','ci','new','');
		INSERT INTO launch_failures VALUES('rejected',200,250,'private')`); err != nil {
		t.Fatal(err)
	}
	record(t, writer, "build",
		engine.Event{Kind: engine.Started, At: 100},
		engine.Event{Kind: engine.Ready, At: 110, Changes: engine.Changes{
			Invocations:  []engine.Invocation{{ID: 1, Kind: "pipeline", Name: "release"}, {ID: 2, Kind: "step", Name: "test", Parent: 1}},
			Observations: []engine.ObservationRecord{{Kind: "counter", Name: "files", Value: 7}},
		}, Attempts: []engine.Attempt{{Number: 1, Invocation: 2, Input: []byte(`"private"`)}}},
		engine.Event{Kind: engine.Authorized, At: 111, Authorizations: []engine.Authorization{{Number: 1, Invocation: 2, Agent: "worker"}}},
		engine.Event{Kind: engine.Completed, At: 134, Results: []engine.Result{{
			Invocation: 2, Attempt: 1, Output: []byte(`"private"`), Timing: &engine.Timing{StartedAt: 112, EndedAt: 132},
			Usage: &resource.Usage{CPUSource: "rusage", CPUUs: 14, PeakMemorySource: "rusage", PeakMemoryBytes: 512},
		}}},
		engine.Event{Kind: engine.Finished, At: 140, Changes: engine.Changes{
			Settled:      []engine.Settlement{{ID: 1, Status: "passed"}},
			Observations: []engine.ObservationRecord{{Kind: "log", Message: "application record"}},
		}},
	)
	record(t, writer, "standalone",
		engine.Event{Kind: engine.Started, At: 150},
		engine.Event{Kind: engine.Dispatched, At: 151, Changes: engine.Changes{
			Invocations: []engine.Invocation{{ID: 1, Kind: "step", Name: "local"}},
		}, Attempts: []engine.Attempt{{Invocation: 1, Number: 1}}},
		engine.Event{Kind: engine.Completed, At: 172, Results: []engine.Result{{
			Invocation: 1, Attempt: 1, Output: []byte("null"), Timing: &engine.Timing{StartedAt: 152, EndedAt: 170},
		}}},
		engine.Event{Kind: engine.Finished, At: 180},
	)
	record(t, writer, "asleep",
		engine.Event{Kind: engine.Started, At: 160},
		engine.Event{Kind: engine.Dispatched, At: 161, Changes: engine.Changes{
			Invocations: []engine.Invocation{{ID: 1, Kind: "timer", Name: "sleep"}},
		}, Timers: []engine.Timer{{Invocation: 1, Deadline: 2000}}},
		engine.Event{Kind: engine.Waiting, At: 162, WakeAt: 2000},
	)
	db := statsDB(t, path)
	service := insights.Service{Store: db}
	q := insights.Query{From: 100, To: 300}
	before, err := service.Overview(ctx, q)
	if err != nil || before.Totals.Count != 0 {
		t.Fatalf("overview before projection: %d %v", before.Totals.Count, err)
	}
	a, err := service.Analyze(ctx, "build")
	if err != nil || a.Pipeline != "ci" || a.Revision != "rev" || a.Steps[0].Agent != "worker" ||
		a.QueueUs != 2 || a.ExecutionUs != 20 || *a.CPUUs != 14 || !slices.Equal(a.CriticalPath, []engine.ID{2}) ||
		len(a.Observations) != 2 || a.Observations[0].At != 110 || a.Observations[0].Value != 7 || a.Observations[1].At != 140 {
		t.Fatalf("analysis: %+v %v", a, err)
	}
	comp, err := service.Compare(ctx, "build", "standalone")
	if err != nil || len(comp.Baseline.Observations) != 0 || comp.Candidate.Pipeline != "local" ||
		!slices.Equal(comp.Candidate.CriticalPath, []engine.ID{1}) || len(comp.Steps) != 2 {
		t.Fatalf("comparison: %+v %v", comp, err)
	}
	if _, err := service.Analyze(ctx, "unknown"); !errors.Is(err, runs.ErrNotFound) {
		t.Fatalf("missing run: %v", err)
	}
	if more, err := db.ProjectStats(ctx, 1); err != nil || !more {
		t.Fatalf("first batch: %t %v", more, err)
	}
	partial, err := service.Overview(ctx, q)
	if err != nil || partial.Totals.Count != 1 {
		t.Fatalf("batch limit: %+v %v", partial.Totals, err)
	}
	db.Close()
	db = statsDB(t, path)
	service.Store = db
	catchUp(t, db)
	// A visitor may retain projections across rows. The earlier period
	// only needs run totals; it must not inherit newer step data.
	var rows []insights.Projection
	err = db.ScanStats(ctx, insights.Query{To: 300, StepsFrom: 150}, func(p insights.Projection) {
		rows = append(rows, p)
	})
	if err != nil || len(rows) != 3 || rows[0].ID != "rejected" || rows[0].Steps != nil ||
		rows[1].ID != "standalone" || rows[1].Steps["local"] == nil || rows[1].Project != "" ||
		rows[2].ID != "build" || rows[2].Steps != nil || rows[2].CPUUs == nil || *rows[2].CPUUs != 14 {
		t.Fatalf("retained projections: %+v %v", rows, err)
	}
	standalone, err := service.Overview(ctx, insights.Query{From: 100, To: 300, ExactProject: true, Limit: 1})
	if err != nil || len(standalone.Recent) != 1 || standalone.Recent[0].ID != "standalone" {
		t.Fatalf("standalone scope before limit: %+v %v", standalone.Recent, err)
	}
	all, err := service.Overview(ctx, q)
	if err != nil || all.Totals.Count != 3 || all.Totals.Passed != 2 || all.Totals.Failed != 1 ||
		all.Totals.ExecutionUs != 38 || all.Totals.QueueUs != 3 || all.Totals.P50Us != 40 ||
		*all.Totals.CPUUs != 14 || *all.Totals.PeakMemoryBytes != 512 || len(all.Steps) != 2 ||
		all.Recent[0].ID != "rejected" || all.Recent[0].DurationUs != 50 || all.Recent[0].Revision != "new" {
		t.Fatalf("all runs: %+v %v", all, err)
	}
	revs, err := service.Revisions(ctx, insights.Query{Project: "p", Pipeline: "ci", From: 100, To: 300}, "", "")
	if err != nil || revs.Baseline == nil || revs.Candidate == nil ||
		revs.Baseline.Revision != "rev" || revs.Candidate.Revision != "new" ||
		revs.Baseline.P95QueueUs == nil || *revs.Baseline.P95QueueUs != 2 || revs.Candidate.P95QueueUs != nil ||
		len(revs.Steps) != 1 || revs.Steps[0].Candidate != nil || *revs.Steps[0].Baseline.P50Us != 20 {
		t.Fatalf("revisions after restart: %+v %v", revs, err)
	}
	cancellations := 0
	writer.OnWaitingCanceled = func(id string, start, end int64, seq int) {
		cancellations++
		if id != "asleep" || start != 160 || end <= start || seq != 4 {
			t.Errorf("unexpected cancellation: %s %d %d %d", id, start, end, seq)
		}
	}
	if ok, err := writer.RequestCancel(ctx, "asleep", 0); err != nil || !ok {
		t.Fatalf("cancel: %t %v", ok, err)
	}
	if ok, err := writer.RequestCancel(ctx, "asleep", 0); err != nil || ok || cancellations != 1 {
		t.Fatalf("duplicate cancellation: %t %v, %d observations", ok, err, cancellations)
	}
	catchUp(t, db)
	catchUp(t, db)
	for filter, want := range map[insights.Query]int{
		q: 4, {From: 100, To: 150}: 1, {From: 150, To: 200}: 2,
		{To: 300, Project: "p"}: 2, {To: 300, Pipeline: "ci"}: 2,
		{To: 300, Project: "p", Pipeline: "local"}: 0, {To: 300, Pipeline: "sleep"}: 1,
	} {
		got, err := service.Overview(ctx, filter)
		if err != nil || got.Totals.Count != want {
			t.Errorf("filter %+v: %d, want %d (%v)", filter, got.Totals.Count, want, err)
		}
	}
	if _, err := service.Overview(ctx, insights.Query{From: 42, To: 42}); !errors.Is(err, insights.ErrInvalidRange) {
		t.Fatalf("invalid time window: %v", err)
	}
	var data []byte
	if err := db.db.QueryRowContext(ctx, "SELECT value FROM execution_stats WHERE run='build'").Scan(&data); err != nil ||
		bytes.Contains(data, []byte("private")) || bytes.Contains(data, []byte("application record")) {
		t.Fatalf("unexpected projection %s: %v", data, err)
	}
	// Historical reads use just the projection, not the event journal.
	if _, err := db.db.ExecContext(ctx, `DROP VIEW event_headers; DROP TABLE events`); err != nil {
		t.Fatal(err)
	}
	got, err := service.Overview(ctx, q)
	if err != nil || got.Totals.Canceled != 1 || got.Totals.Count != 4 {
		t.Fatalf("durable projection: %+v %v", got.Totals, err)
	}
}

func TestConcurrentProjectorsAndBrokenIndex(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "history.db")
	a, b := statsDB(t, path), statsDB(t, path)
	for i := range 12 {
		record(t, a, fmt.Sprint(i), engine.Event{Kind: engine.Started, At: 100}, engine.Event{Kind: engine.Finished, At: 110})
	}
	done := make(chan error, 2)
	for _, db := range []*Store{a, b} {
		go func() {
			for {
				more, err := db.ProjectStats(ctx, 1)
				if err != nil || !more {
					done <- err
					return
				}
			}
		}()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	o, err := (insights.Service{Store: a}).Overview(ctx, insights.Query{To: 200})
	if err != nil || o.Totals.Count != 12 {
		t.Fatalf("concurrent totals: %+v %v", o.Totals, err)
	}
	if _, err := b.db.ExecContext(ctx, "DROP TABLE execution_stats; CREATE TABLE execution_stats(broken TEXT)"); err != nil {
		t.Fatal(err)
	}
	record(t, a, "new", engine.Event{Kind: engine.Started, At: 100}, engine.Event{Kind: engine.Finished, At: 120})
	if _, err := a.ProjectStats(ctx, 10); err == nil {
		t.Fatal("broken statistics table ignored")
	}
	events, err := a.Load(ctx, "new")
	if err != nil || len(events) != 2 {
		t.Fatalf("journal affected by analytics failure: %v %v", events, err)
	}
}

func TestLateCompletionBehindScanCursor(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "history.db")
	writer, reader := statsDB(t, path), statsDB(t, path)
	if _, err := writer.db.ExecContext(ctx, `
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?)
		INSERT INTO events SELECT printf('%06d',i),1,'{"kind":"started","at":100}' FROM n`, statsPage+1); err != nil {
		t.Fatal(err)
	}
	if more, err := reader.ProjectStats(ctx, 10); err != nil || !more {
		t.Fatalf("first page: more %t, %v", more, err)
	}
	if err := writer.Append(ctx, "000001", 1, engine.Event{Kind: engine.Finished, At: 150}); err != nil {
		t.Fatal(err)
	}
	catchUp(t, reader) // end of the initial sweep
	catchUp(t, reader) // next poll observes the writer's earlier key
	got, err := (insights.Service{Store: reader}).Overview(ctx, insights.Query{To: 200})
	if err != nil || got.Totals.Count != 1 || got.Recent[0].ID != "000001" {
		t.Fatalf("late completion: %+v %v", got.Totals, err)
	}
}

func TestBadHistoryDoesNotStarveOtherRuns(t *testing.T) {
	testBadHistoryDoesNotStarveOtherRuns(t, filepath.Join(t.TempDir(), "history.db"))
}

func testBadHistoryDoesNotStarveOtherRuns(t *testing.T, path string) {
	ctx := t.Context()
	db := statsDB(t, path)
	if _, err := db.db.ExecContext(ctx, `INSERT INTO events VALUES('bad',1,'{')`); err != nil {
		t.Fatal(err)
	}
	record(t, db, "valid", engine.Event{Kind: engine.Started, At: 10}, engine.Event{Kind: engine.Finished, At: 20})
	if _, err := db.ProjectStats(ctx, 10); err == nil {
		t.Fatal("expected invalid journal error")
	}
	got, err := (insights.Service{Store: db}).Overview(ctx, insights.Query{To: 100})
	if err != nil || got.Totals.Count != 1 || got.Recent[0].ID != "valid" {
		t.Fatalf("valid run: %+v %v", got.Totals, err)
	}
}

func BenchmarkExecutionOverview(b *testing.B) {
	db := statsDB(b, filepath.Join(b.TempDir(), "history.db"))
	ctx := b.Context()
	// One thousand runs, each with a fan-out of twenty parallel steps.
	// No journal is needed for a historical refresh.
	if _, err := db.db.ExecContext(ctx, statsSchema); err != nil {
		b.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, `
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<1000)
		INSERT INTO execution_stats SELECT 'run-'||i,i,'acme','ci',
			CAST(json_object('id','run-'||i,'startedAt',i,'durationUs',1000+i,
				'project','acme','pipeline','ci','status','passed','cpuUs',1500,
				'steps',json('{"ci/test":{"count":20,"passed":20,"executionUs":210,
					"durations":[1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17,18,19,20]}}')) AS BLOB)
		FROM n`); err != nil {
		b.Fatal(err)
	}
	service := insights.Service{Store: db}
	b.ReportAllocs()
	for b.Loop() {
		o, err := service.Overview(ctx, insights.Query{To: 1001})
		if err != nil || o.Totals.Count != 1000 || o.Steps[0].Count != 20000 || o.Steps[0].P95Us != 19 {
			b.Fatalf("overview: %+v %v", o.Totals, err)
		}
	}
}
