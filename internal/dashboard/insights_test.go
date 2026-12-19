package dashboard_test

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"nebula/internal/dashboard"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/insights"
	"nebula/internal/runs"
)

func TestInsightsExploreHTTP(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "runs.db")
	db, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for id, at := range map[string]int64{"before": 150, "now": 200} {
		appendEvents(t, db, id,
			engine.Event{Kind: engine.Started, At: at},
			engine.Event{Kind: engine.Dispatched, At: at + 1, Changes: engine.Changes{
				Invocations: []engine.Invocation{{ID: 1, Kind: "step", Name: "compile"}},
			}, Attempts: []engine.Attempt{{Invocation: 1, Number: 1, Input: []byte(`"private"`)}}},
			engine.Event{Kind: engine.Completed, At: at + 3, Results: []engine.Result{{
				Invocation: 1, Attempt: 1, Output: []byte("null"), Timing: &engine.Timing{StartedAt: at + 2, EndedAt: at + 2},
			}}},
			engine.Event{Kind: engine.Finished, At: at + 4},
		)
	}
	if err := db.ProjectCompleted(ctx, []string{"before", "now"}); err != nil {
		t.Fatal(err)
	}
	api := &dashboard.Insights{Service: insights.Service{Store: db}}
	h := dashboard.WithInsights(runs.Service{Store: db}, path, api)
	const query = "insights?from=200&to=300&pipeline=compile&previous=1"
	legacy := request(t, h, nil, query, 200)
	for _, extra := range []string{"previous", "findings", "samples", "timed", "stepCount", "pipelineCount"} {
		if strings.Contains(legacy, `"`+extra+`"`) {
			t.Fatalf("legacy response includes %s", extra)
		}
	}
	raw := request(t, h, nil, query+"&explore=1", 200)
	var report insights.Exploration
	if err := json.Unmarshal([]byte(raw), &report); err != nil || report.Previous == nil || report.Previous.Count != 1 ||
		report.Totals.Count != 1 || report.Recent[0].ID != "now" || report.Findings == nil || report.PipelineCount != 1 || report.StepCount != 1 ||
		report.Steps[0].Timed != 1 || report.Steps[0].Samples[0].Invocation != 1 || *report.Steps[0].Samples[0].DurationUs != 0 || strings.Contains(raw, "private") {
		t.Fatalf("explore: %s (%v)", raw, err)
	}
	request(t, h, nil, "insights?explore=1&from=20&to=10", 400)
	interval := request(t, h, nil, query+"&recent=1", 200)
	if !strings.Contains(interval, `"id":"now"`) || strings.Contains(interval, `"id":"before"`) || strings.Contains(interval, `"steps"`) {
		t.Fatalf("bucket runs: %s", interval)
	}
	if raw := request(t, h, nil, query+"&recent=recovered", 200); strings.TrimSpace(raw) != `{"recent":[]}` {
		t.Fatalf("unexpected recoveries: %s", raw)
	}
	request(t, h, nil, "insights/previous", 400)
	request(t, h, nil, "insights/previous?id=missing", 404)
	for id, want := range map[string]string{"now": "before", "before": ""} {
		got := request(t, h, nil, "insights/previous?id="+id, 200)
		if strings.TrimSpace(got) != `{"id":"`+want+`"}` {
			t.Fatalf("previous %s: %s", id, got)
		}
	}
	runner := dashboard.CoordinatorHandler(runs.Service{Store: db}, path, func() uint64 { return 1 }, true, api)
	for _, url := range []string{query + "&explore=1", "insights/previous?id=now"} {
		request(t, runner, &dashboard.Access{}, url, 404)
		request(t, h, &dashboard.Access{Valid: func() bool { return false }}, url, 403)
	}
}

// Match the historical overview benchmark's 1,000 runs with 20 calls each,
// including SQLite decoding and HTTP JSON encoding. No event rows exist.
func BenchmarkInsightsHTTP(b *testing.B) {
	ctx := b.Context()
	path := filepath.Join(b.TempDir(), "history.db")
	db, err := history.OpenAnalytics(ctx, path)
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	if err := db.ScanStats(ctx, insights.Query{To: 1}, func(insights.Projection) {}); err != nil {
		b.Fatal(err)
	}
	seed, err := sql.Open("sqlite", path)
	if err != nil {
		b.Fatal(err)
	}
	defer seed.Close()
	if _, err := seed.ExecContext(ctx, `
		WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<2000)
		INSERT INTO execution_stats SELECT 'run-'||i,i,'acme','ci',
			CAST(json_object('id','run-'||i,'startedAt',i,'durationUs',1000+i,
				'project','acme','pipeline','ci','status','passed','cpuUs',1500,
				'steps',json('{"ci/test":{"count":20,"passed":20,"executionUs":210,"invocation":2,
					"durations":[1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17,18,19,20]}}')) AS BLOB)
		FROM n`); err != nil {
		b.Fatal(err)
	}
	h := dashboard.WithInsights(runs.Service{Store: db}, path, &dashboard.Insights{Service: insights.Service{Store: db}})
	for _, tc := range []struct{ name, extra string }{
		{"Overview", ""}, {"Explore", "&explore=1"}, {"ExplorePrevious", "&explore=1&previous=1"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			body := dashboardResponse(b, h, "/api/insights?from=1001&to=2001"+tc.extra)
			var r insights.Exploration
			if err := json.Unmarshal(body, &r); err != nil || r.Totals.Count != 1000 || r.Steps[0].Count != 20000 ||
				r.Steps[0].P95Us != 19 || tc.name == "ExplorePrevious" && (r.Previous == nil || r.Previous.Count != 1000) {
				b.Fatalf("report: %+v %v", r.Totals, err)
			}
		})
	}
}
