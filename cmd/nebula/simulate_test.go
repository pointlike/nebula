package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nebula/internal/dashboard"
	"nebula/internal/history"
	"nebula/internal/insights"
	"nebula/internal/runs"
	"nebula/internal/scheduler"
	"nebula/internal/simulation"
)

func TestSimulationSummaryTargetsRecordedWork(t *testing.T) {
	w := &simulation.Workload{
		Agents: []scheduler.Agent{{ID: "departed"}},
		Changes: []simulation.FleetChange{
			{AtUs: 5, Agents: []scheduler.Agent{{ID: "offline"}, {ID: "ready"}}, Drained: []string{"offline"}},
			{AtUs: 9, Agents: []scheduler.Agent{{ID: "later"}}},
		},
		Runs: []simulation.Run{{AtUs: 5, Steps: []simulation.Step{
			{Name: "signal", Wait: true, DurationUs: 100},
			{Name: "compile", DurationUs: 4},
			{Name: "test", DurationUs: 10},
		}}},
	}
	got := simulationSummary(insights.Query{}, w)
	if got["firstArrivalUs"] != int64(5) || got["firstAgent"] != "ready" || got["changes"] != 2 ||
		got["longestStep"] != "test" || len(got["agents"].([]scheduler.Agent)) != 4 ||
		strings.Join(got["names"].([]string), ",") != "compile,test" {
		t.Fatalf("unexpected experiment targets: %+v", got)
	}
}

func TestSimulateCaptureOfflineAndDashboard(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "runs.db")
	entry := filepath.Join(dir, "pipeline.ts")
	data := filepath.Join(dir, "model.nebula")
	if err := os.WriteFile(entry, []byte(catalogEntry), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, []string{"run", "--db", path, "--id", "secret-id", "--previews", "--input", `{"text":"private-text"}`, entry}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	args := []string{"simulate", "capture", "--since", "7d", "--db", path, "--out", data}
	if err := run(ctx, args, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, args, io.Discard, io.Discard); err == nil {
		t.Fatal("overwrote a previous capture")
	}
	captured, err := os.ReadFile(data)
	if err != nil || bytes.Contains(captured, []byte("private-text")) || bytes.Contains(captured, []byte("secret-id")) {
		t.Fatalf("private history in capture: %v %s", err, captured)
	}
	db, err := history.OpenAnalytics(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	api := &dashboard.Insights{Simulation: simulationHandler(db, nil)}
	view := dashboard.WithInsights(runs.Service{Store: db}, path, api)
	server := httptest.NewServer(view)
	t.Cleanup(server.Close)
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/simulations", strings.NewReader(`{}`))
	res := httptest.NewRecorder()
	view.ServeHTTP(res, req)
	if res.Code != 403 {
		t.Fatalf("missing action header returned %d", res.Code)
	}
	query := coordinatorQuery(t, ctx, server.URL)
	query("", "/api/simulations", `{"flow":"pipeline.ts"}`, 400)
	query("", "/api/simulations?from=3&to=2", "", 400)
	var summary struct{ Runs, Steps int }
	if err := json.Unmarshal([]byte(query("", "/api/simulations", "", 200)), &summary); err != nil || summary.Runs != 1 || summary.Steps != 1 {
		t.Fatalf("unexpected summary: %+v %v", summary, err)
	}
	var report simulation.Report
	if err := json.Unmarshal([]byte(query("", "/api/simulations", `{"frequency":2}`, 200)), &report); err != nil || report.Baseline.Passed != 1 || report.Candidate.Passed != 2 {
		t.Fatalf("unexpected capacity result: %+v %v", report, err)
	}
	t.Setenv("NEBULA_TOKEN", "test")
	if err := run(ctx, []string{"simulate", "capture", "--server", server.URL}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	server.Close()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{entry, path} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	scenario := filepath.Join(dir, "scenario.ts")
	const ts = `import { scenario } from "@nebula/sdk/simulation"
export default scenario({name:"no capacity",seed:15,frequency:2,expectations:{minThroughput:1000}})`
	if err := os.WriteFile(scenario, []byte(ts), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = run(ctx, []string{"simulate", scenario, "--workload", data, "--seed", "42", "--json"}, &out, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "expectations failed") {
		t.Fatalf("missing expectation failure: %v %s", err, &out)
	}
	var offline simulation.Report
	if err := json.Unmarshal(out.Bytes(), &offline); err != nil || offline.Seed != 42 || len(offline.Violations) == 0 || offline.Candidate.Completed != 2 || offline.Observed == nil {
		t.Fatalf("invalid offline report: %v %s", err, &out)
	}
}
