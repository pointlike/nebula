package history

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"nebula/internal/engine"
	"nebula/internal/pgtest"
	"nebula/internal/runs"
)

func TestPostgres(t *testing.T) {
	for _, tc := range []struct {
		name string
		test func(*testing.T, string)
	}{
		{"Recovery", testPostgresRecovery},
		{"Attempts", testAttemptFamily},
		{"CompetingAppends", testPostgresCompetingAppends},
		{"Children", testPostgresChildren},
		{"Pages", testRunPages},
		{"PipelinePages", testPipelineRunPages},
		{"Overview", testOverview},
		{"Search", testPostgresSearch},
		{"CatalogStats", testCatalogStatsAcrossPages},
		{"Checkpoints", testMixedDeliveryKeepsErrorsOutOfTheJournal},
		{"PreviewWindow", testPreviewWindowAcrossBatches},
		{"Signals", testSignalResolutionOrderingAndFences},
		{"SignalRace", testSignalWakeAndConcurrentRetry},
		{"TimerRace", testSignalCommitsBetweenPollAndSuspension},
		{"Waits", testWaitsActiveSignalWindow},
		{"Lineage", testLineageWindow},
		{"Artifacts", testLineageArtifactReferences},
		{"Projection", testExecutionStatsBackfillAndRestart},
		{"Investigations", testInvestigations},
		{"BrokenHistory", testBadHistoryDoesNotStarveOtherRuns},
		{"Revision", testAnalyticsWritesDoNotInvalidateRunList},
		{"Samples", testSystemSampleRollup},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.test(t, pgtest.Path(t))
		})
	}
}

func testPostgresRecovery(t *testing.T, path string) {
	ctx := t.Context()
	db := statsDB(t, path)
	release, err := db.Claim("")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := db.Claim("standalone"); err == nil {
		t.Fatal("accepted a standalone owner")
	}

	run := buildRun(db)
	run.ID = "release"
	run.ResumeKey = "host"
	run.StartData = []byte{0, '\\', 0xff}
	run.ResumeData = func() ([]byte, error) { return []byte(run.Definition), nil }
	var waiting *engine.WaitingError
	if _, err := run.Execute(ctx, buildWorkflow(true)); !errors.As(err, &waiting) {
		t.Fatalf("suspend: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = statsDB(t, path)
	m := Signal{Run: run.ID, Name: "published", Key: "release", ID: "ok", Data: []byte("true")}
	if dup, err := db.SendSignal(ctx, m); err != nil || dup {
		t.Fatalf("send: %v %v", dup, err)
	}
	w, err := db.NextWake(ctx, "host")
	if err != nil || w.ID != run.ID || w.Version != waitVersion || string(w.Metadata) != run.Definition {
		t.Fatalf("wake: %+v %v", w, err)
	}
	// Break the checkpoint write after the signal slot has been consumed.
	// Retrying must still find the original journal, receipt and wakeup.
	r := nextSignal(t, db, run.ID, w.Ready, 3)
	if _, err := db.db.ExecContext(ctx, `ALTER TABLE checkpoints ADD CONSTRAINT block_delivery CHECK (false) NOT VALID`); err != nil {
		t.Fatal(err)
	}
	version, err := db.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Append(ctx, w.ID, w.Version, engine.Event{Kind: engine.Signaled, At: w.Ready, Signal: &r}); err == nil {
		t.Fatal("expected checkpoint failure")
	}
	if got, err := db.Revision(ctx); err != nil || got != version {
		t.Fatalf("rolled-back append changed revision: %d to %d, %v", version, got, err)
	}
	if _, err := db.db.ExecContext(ctx, `ALTER TABLE checkpoints DROP CONSTRAINT block_delivery`); err != nil {
		t.Fatal(err)
	}
	if due, err := db.NextWake(ctx, "host"); err != nil || due.ID != w.ID || due.Version != w.Version || due.Ready != w.Ready {
		t.Fatalf("lost wakeup: %+v %v", due, err)
	}
	// The step registry is absent on recovery: the exact checkpoint must suffice.
	resume := engine.Run{History: db, ID: w.ID, Definition: string(w.Metadata), Resume: true, ExpectedVersion: w.Version}
	if out, err := resume.Execute(ctx, buildWorkflow(true)); err != nil || string(out) != buildOutput {
		t.Fatalf("replay: %s %v", out, err)
	}
	events, err := db.Load(ctx, w.ID)
	if err != nil || len(events) <= waitVersion || !bytes.Equal(events[0].ResumeData, run.StartData) ||
		events[waitVersion].Signal == nil || string(events[waitVersion].Signal.Data) != "true" {
		t.Fatalf("lost private checkpoint: %v", err)
	}
}

func testPostgresChildren(t *testing.T, path string) {
	ctx := t.Context()
	db := statsDB(t, path)
	if _, err := db.db.ExecContext(ctx, `CREATE TABLE submissions(run TEXT PRIMARY KEY);
		INSERT INTO pipeline_runs VALUES('root','p','ci','rev','')`); err != nil {
		t.Fatal(err)
	}
	c := childRequest("root", 1)
	record(t, db, "root", engine.Event{Kind: engine.Started, At: 1},
		engine.Event{Kind: engine.Ready, Children: []engine.ChildRequest{c}}, childWait())
	if pending, err := db.PendingChildren(ctx, "root"); err != nil || len(pending) != 1 || !bytes.Equal(pending[0].Input, c.Input) {
		t.Fatalf("pending: %+v %v", pending, err)
	}
	q := LineageQuery{ID: "root", Scope: &runs.Scope{Projects: []string{"p"}}, Limit: 10}
	if root, err := db.Lineage(ctx, q); err != nil || root.Total != 1 || len(root.Children) != 1 || root.Children[0].ID != c.ID {
		t.Fatalf("pending lineage: %+v %v", root, err)
	}
	record(t, db, c.ID, childStart(c), engine.Event{Kind: engine.Waiting, WakeAt: 50})
	if root, err := db.Lineage(ctx, q); err != nil || root.Total != 0 {
		t.Fatalf("unscoped child visible: %+v %v", root, err)
	}
	if ids, err := db.Ancestors(ctx, c.ID); err != nil || len(ids) != 1 || ids[0] != "root" {
		t.Fatalf("ancestors: %v %v", ids, err)
	}
	if ids, err := db.DueBranches(ctx, "root", 50); err != nil || len(ids) != 1 || ids[0] != 1 {
		t.Fatalf("due: %v %v", ids, err)
	}
	if ok, err := db.RequestCancel(ctx, "root", 0); err != nil || !ok {
		t.Fatalf("cancel: %t %v", ok, err)
	}
	if events, err := db.Load(ctx, c.ID); err != nil || len(events) != 3 || events[2].Kind != engine.Canceled {
		t.Fatalf("missed child cancellation: %+v %v", events, err)
	}
}

// A match beyond the first batch must still honor bytewise tie breaking and ACLs.
func testPostgresSearch(t *testing.T, path string) {
	db := statsDB(t, path)
	if _, err := db.db.ExecContext(t.Context(), `
		INSERT INTO events SELECT 'job-'||i,1,'{"kind":"started","at":1}' FROM generate_series(1,300) i;
		INSERT INTO events VALUES ('Z_%',1,'{"kind":"started","at":1}'), ('a_%',1,'{"kind":"started","at":1}'),
			('b_%',1,'{"kind":"started","at":1}');
		INSERT INTO pipeline_runs SELECT run,'p','ci',
			CASE WHEN run IN ('a_%','Z_%') THEN 'ABcd-%_' ELSE 'rev' END,'' FROM events WHERE run<>'b_%';
		INSERT INTO run_access SELECT run,'','catalog','' FROM events WHERE run IN ('a_%','Z_%')`); err != nil {
		t.Fatal(err)
	}
	scope := &runs.Scope{Pipelines: []string{"p/ci"}}
	for _, q := range []runs.PageQuery{
		{Limit: 1, Search: "_%", Scope: scope},
		{Limit: 1, Search: "MANUAL", Scope: scope, Project: "p", Pipeline: "ci"},
		{Limit: 1, History: true, Revision: "abC", Scope: scope},
		{Limit: 1, History: true, Revision: "abcd-%_", Scope: scope},
	} {
		for i, id := range []string{"a_%", "Z_%"} {
			page, err := db.Page(t.Context(), q)
			if err != nil || len(page.Runs) != 1 || page.Runs[0].ID != id || (page.Next != nil) != (i == 0) {
				t.Fatalf("%+v: want %s, got %+v %v", q, id, page, err)
			}
			q.Before = page.Next
		}
	}
}

// A database error puts the PostgreSQL transaction in a failed state.
// A grouped append must roll it back to a savepoint before the next write.
func testPostgresCompetingAppends(t *testing.T, path string) {
	ctx := t.Context()
	a, b := statsDB(t, path), statsDB(t, path)
	record(t, a, "run", engine.Event{Kind: engine.Started, At: 1})
	if _, err := a.db.ExecContext(ctx, `ALTER TABLE checkpoints ADD CONSTRAINT valid_id CHECK (run<>'broken')`); err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	results := make(chan error, 16)
	for i := range cap(results) {
		db := []*Store{a, b}[i%2]
		go func() {
			<-gate
			if i%4 == 0 {
				err := db.Append(ctx, "broken", 0, engine.Event{Kind: engine.Started, ResumeData: []byte("checkpoint")})
				if err == nil || !strings.Contains(err.Error(), "valid_id") {
					t.Errorf("missing checkpoint failure: %v", err)
				}
			}
			results <- db.Append(ctx, "run", 1, engine.Event{Kind: engine.Dispatched, At: 2})
		}()
	}
	close(gate)
	winners := 0
	for range cap(results) {
		if err := <-results; err == nil {
			winners++
		} else if !errors.Is(err, engine.ErrConflict) {
			t.Error(err)
		}
	}
	if events, err := b.Load(ctx, "broken"); err != nil || len(events) != 0 || winners != 1 {
		t.Fatalf("winners=%d, partial events=%d, error=%v", winners, len(events), err)
	}
}
