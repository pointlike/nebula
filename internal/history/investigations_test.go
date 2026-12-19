package history

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"nebula/internal/engine"
	"nebula/internal/insights"
	"nebula/internal/runs"
)

func TestInvestigations(t *testing.T) {
	testInvestigations(t, filepath.Join(t.TempDir(), "history.db"))
}

func testInvestigations(t *testing.T, path string) {
	ctx := t.Context()
	db := statsDB(t, path)
	// A tied success does not precede the candidate. A failure, a different
	// project, or a different pipeline must not displace the prior success.
	for _, r := range []struct {
		id, project, pipeline string
		at                    int64
	}{
		{"old", "one", "ci", 10}, {"best-a", "one", "ci", 20}, {"best-b", "one", "ci", 20},
		{"other", "two", "ci", 22}, {"other-job", "one", "deploy", 23},
		{"failure", "one", "ci", 25}, {"tied", "one", "ci", 30}, {"active", "one", "ci", 30},
	} {
		if _, err := db.db.ExecContext(ctx, `INSERT INTO pipeline_runs VALUES(?,?,?,'rev','')`, r.id, r.project, r.pipeline); err != nil {
			t.Fatal(err)
		}
		record(t, db, r.id, engine.Event{Kind: engine.Started, At: r.at})
		if r.id != "active" {
			end := engine.Event{Kind: engine.Finished, At: r.at + 1}
			if r.id == "failure" {
				end.Failure = "failed"
			}
			if err := db.Append(ctx, r.id, 1, end); err != nil {
				t.Fatal(err)
			}
		}
	}
	record(t, db, "repeated",
		engine.Event{Kind: engine.Started, At: 5},
		engine.Event{Kind: engine.Dispatched, At: 6, Changes: engine.Changes{
			Invocations: []engine.Invocation{{ID: 1, Kind: "step", Name: "publish"}},
		}, Attempts: []engine.Attempt{{Invocation: 1, Number: 1, Recovery: "repeat"}}},
		engine.Event{Kind: engine.Completed, At: 7, Results: []engine.Result{{
			Invocation: 1, Attempt: 1, Error: "unknown", Failure: &engine.Failure{Kind: "interrupted"}, RetryAt: 7,
		}}},
		engine.Event{Kind: engine.Fired, At: 7, Timers: []engine.Timer{{Invocation: 1, Deadline: 7}},
			Attempts: []engine.Attempt{{Invocation: 1, Number: 2, Recovery: "repeat"}}},
		engine.Event{Kind: engine.Completed, At: 8, Results: []engine.Result{{Invocation: 1, Attempt: 2, Output: []byte("null")}}},
		engine.Event{Kind: engine.Finished, At: 9},
	)
	catchUp(t, db)
	service := insights.Service{Store: db}
	recovered, err := service.Recent(ctx, insights.Query{From: 5, To: 31, RecoveredOnly: true})
	if err != nil || len(recovered) != 1 || recovered[0].ID != "repeated" || recovered[0].Recoveries != 1 || recovered[0].Retries != 0 {
		t.Fatalf("recovered runs: %+v %v", recovered, err)
	}
	for id, want := range map[string]string{"active": "best-b", "best-b": "old", "old": "", "other": ""} {
		got, err := db.PreviousSuccess(ctx, id)
		if got != want || err != nil {
			t.Fatalf("previous %s: %q, %v; want %q", id, got, err, want)
		}
	}
	if _, err := db.PreviousSuccess(ctx, "unknown"); !errors.Is(err, runs.ErrNotFound) {
		t.Fatalf("missing candidate: %v", err)
	}

	// Mixed streams and retries share log batches. Preserve write order,
	// including within a batch, and return a bounded suffix of long output.
	for _, batch := range [][]runs.Log{
		{{ID: 2, Text: "first"}, {ID: 2, Attempt: 2, Text: strings.Repeat("x", 40000)}},
		{{ID: 2, Attempt: 2, Text: "last"}, {ID: 2, Attempt: 1, Text: "old"}, {ID: 3, Attempt: 2, Text: "unrelated"}, {ID: 2, Attempt: 2, Text: "line"}},
	} {
		if err := db.AppendLogs(ctx, "active", batch); err != nil {
			t.Fatal(err)
		}
	}
	out, err := db.AttemptOutput(ctx, "active", 2, 1)
	if err != nil || len(out.Logs) != 2 || out.Truncated || out.Logs[0].Text != "first" || out.Logs[1].Text != "old" {
		t.Fatalf("first attempt: %v %v", out, err)
	}
	out, err = db.AttemptOutput(ctx, "active", 2, 2)
	if err != nil || len(out.Logs) != 3 || !out.Truncated || out.Logs[1].Text != "last" || out.Logs[2].Text != "line" || len(out.Logs[0].Text) != 16384-8 {
		t.Fatalf("second attempt: %d writes, truncated=%t, %v", len(out.Logs), out.Truncated, err)
	}
	if err := db.AppendLogs(ctx, "active", []runs.Log{{ID: 4, Text: strings.Repeat("界", 5500)}}); err != nil {
		t.Fatal(err)
	}
	out, err = db.AttemptOutput(ctx, "active", 4, 1)
	if err != nil || !out.Truncated || len(out.Logs) != 1 || out.Logs[0].Text != strings.Repeat("界", 16384/3) {
		t.Fatalf("output tail split a UTF-8 character: %v", err)
	}
}
