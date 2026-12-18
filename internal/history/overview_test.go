package history

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/runs"
)

func TestOverview(t *testing.T) {
	testOverview(t, filepath.Join(t.TempDir(), "overview.db"))
}

func testOverview(t *testing.T, path string) {
	ctx := t.Context()
	db := statsDB(t, path)
	// Model only the keys read from the coordinator tables.
	if _, err := db.db.ExecContext(ctx, `
		CREATE TABLE submissions(run TEXT PRIMARY KEY);
		CREATE TABLE trigger_deliveries(id TEXT PRIMARY KEY,run TEXT,dedupe TEXT);
		INSERT INTO submissions VALUES('queued'),('sleep'),('private'),('finished'),('unstarted');
		INSERT INTO pipeline_runs VALUES
			('queued','a','test','r',''),('sleep','b','deploy','r',''),('private','b','ci','r',''),
			('hidden','b','ci','r',''),('finished','b','deploy','r',''),('failed','a','test','r',''),
			('canceled','a','test','r',''),('unstarted','a','test','r','');
		INSERT INTO run_access VALUES ('queued','actor','catalog','worker'),('sleep','actor','trigger:evt','worker'),
			('finished','actor','trigger:gced','worker'),('canceled','actor','trigger:done','worker');
		INSERT INTO trigger_deliveries VALUES ('evt','sleep','time:123'),('done','canceled','run:secret');`); err != nil {
		t.Fatal(err)
	}
	scope := &runs.Scope{Projects: []string{"a"}, Pipelines: []string{"b/deploy"}}
	now := time.Now().UnixMicro()
	start := engine.Event{Kind: engine.Started, At: now - 100}
	record(t, db, "queued", start)
	record(t, db, "private", start)
	record(t, db, "sleep", start, engine.Event{Kind: engine.Waiting, At: now - 90, WakeAt: now + 300, WaitReason: "signal"})
	record(t, db, "finished", start,
		engine.Event{Kind: engine.Dispatched, At: now - 40, Changes: engine.Changes{
			Invocations: []engine.Invocation{{ID: 1, Kind: "step", Name: "local"}},
		}, Attempts: []engine.Attempt{{Invocation: 1, Number: 1}}},
		engine.Event{Kind: engine.Completed, At: now - 30, Results: []engine.Result{{
			Invocation: 1, Attempt: 1, Output: []byte("null"), Timing: &engine.Timing{StartedAt: now - 39, EndedAt: now - 30},
		}}},
		engine.Event{Kind: engine.Finished, At: now - 20})
	record(t, db, "failed", start, engine.Event{Kind: engine.Finished, At: now - 10, Failure: "private"})
	record(t, db, "hidden", start, engine.Event{Kind: engine.Finished, At: now - 1, Failure: "hidden"})
	record(t, db, "canceled", start, engine.Event{Kind: engine.Canceled, At: now})

	var pending []runs.Summary
	err := db.OpenRuns(ctx, scope, "", func(batch []runs.Summary) { pending = append(pending, batch...) })
	if err != nil || len(pending) != 2 || pending[0].ID != "queued" || pending[1].ID != "sleep" ||
		pending[1].Reason != "signal" || pending[1].WakeAt != now+300 {
		t.Fatalf("pending: %+v, %v", pending, err)
	}
	if err := db.ProjectCompleted(ctx, []string{"finished"}); err != nil {
		t.Fatal(err)
	}
	labels, err := db.RunLabels(ctx, append(pending, runs.Summary{ID: "finished", EndedAt: now - 20}, runs.Summary{ID: "canceled"}))
	if err != nil || labels["queued"].Source != "manual" || labels["sleep"].Source != "schedule" ||
		labels["finished"].Source != "trigger" || labels["finished"].Passed != 1 || labels["canceled"].Source != "pipeline" {
		t.Fatalf("labels: %v, %v", labels, err)
	}
	failures, err := db.RecentFailures(ctx, scope, "", time.UnixMicro(now))
	if err != nil || len(failures) != 1 || failures[0].ID != "failed" {
		t.Fatalf("failures: %v, %v", failures, err)
	}
	for _, tc := range []struct {
		project string
		from    int64
		want    []OutcomeBucket
	}{
		{"", now - 30, []OutcomeBucket{{}, {Passed: 1}, {Failed: 1}}},
		{"a", now - 20, []OutcomeBucket{{}, {Failed: 1}, {Canceled: 1}}},
		{"b", now - 20, []OutcomeBucket{{Passed: 1}, {}, {}}},
		{"other", now - 30, []OutcomeBucket{{}, {}, {}}},
	} {
		got, err := db.Outcomes(ctx, scope, tc.project, tc.from, tc.from+30, 3)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %+v, %v; want %+v", tc.project, got, err, tc.want)
		}
	}
}
