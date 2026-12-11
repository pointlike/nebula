package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/orchestration"
	"nebula/internal/telemetry"
)

func TestExecutionMetricsOnlyAfterCommit(t *testing.T) {
	ctx := t.Context()
	db, err := history.Open(ctx, filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	o := &observation{Metrics: telemetry.New()}
	cmd := engine.Step(func(ctx context.Context, input string) (string, error) {
		return input, nil
	})
	entry := filepath.Join(t.TempDir(), "test.ts")
	if err := os.WriteFile(entry, []byte(catalogEntry), 0600); err != nil {
		t.Fatal(err)
	}
	for _, resume := range []bool{false, true} {
		r := engine.Run{
			History: &observedHistory{History: db, o: o}, ID: "sensitive-id", Resume: resume,
			Steps: engine.Registry{"sha256": cmd},
		}
		if _, err := orchestration.ExecuteFile(ctx, entry, "", json.RawMessage(`{"text":"private"}`), r); err != nil {
			t.Fatal(err)
		}
	}
	h := &observedHistory{History: db, o: o}
	if err := h.Append(ctx, "sensitive-id", 0, engine.Event{Kind: engine.Started}); err == nil {
		t.Fatal("duplicate append succeeded")
	}
	s := o.snapshot()
	if s.Runs.Started != 1 || s.Runs.Passed != 1 || s.Steps.Attempts != 1 || s.Steps.PassedLogical != 1 ||
		s.Steps.Duration.Count != 1 || s.Steps.QueueTime.Count != 1 || s.Storage.AppendErrors != 1 || s.ReplayedEvents == 0 {
		t.Fatalf("run=%+v steps=%+v replay=%d", s.Runs, s.Steps, s.ReplayedEvents)
	}
}

func TestInsightsAndMetricsAccess(t *testing.T) {
	t.Setenv("NEBULA_TOKEN", "admin")
	t.Setenv("NEBULA_RUN_TOKEN", "runner")
	dir := t.TempDir()
	path := filepath.Join(dir, "runs.db")
	const pipeline = `import {pipeline,step} from "@nebula/sdk"
	import {counter,log} from "@nebula/sdk/telemetry"
	const hash=step("sha256"), count=counter("files")
	export default pipeline("example",async()=>{
	  await count.add(3)
	  const value=await hash("private-input")
	  await log.info("measured",{files:3})
	  return value
	})`
	for file, src := range map[string]string{"job.ts": pipeline, "nebula.json": `{"name":"test","pipelines":{"job":"job.ts"}}`} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	log := notices{make(chan string, 64)}
	wg.Go(func() {
		if err := serve(ctx, []string{"--listen", "127.0.0.1:0", "--project", dir, "--db", path, "--metrics"}, log); err != nil && ctx.Err() == nil {
			t.Error(err)
		}
	})
	base := log.expect(t, "Nebula coordinator: ")
	query := func(key, url, data string, want int) string {
		t.Helper()
		method := "GET"
		if data != "" {
			method = "POST"
		}
		req, err := http.NewRequestWithContext(ctx, method, base+url, strings.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("X-Nebula-Action", "schedule")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want || bytes.Contains(raw, []byte("private-input")) {
			t.Fatalf("%s: status=%d body=%s err=%v", url, res.StatusCode, raw, err)
		}
		return string(raw)
	}
	for _, url := range []string{"/metrics", "/api/insights", "/api/insights/system", "/api/telemetry"} {
		query("runner", url, "", 404)
		query("other", url, "", 401)
	}
	query("admin", "/readyz", "", 204)
	query("admin", "/healthz", "", 204)
	query("admin", "/api/insights?from=10&to=2", "", 400)
	query("admin", "/api/insights/run?id=missing", "", 404)
	query("admin", "/api/pipelines/test/job/run", `{"id":"test-run"}`, 202)
	log.expect(t, `run "test-run" finished`)
	if metrics := query("admin", "/metrics", "", 200); strings.Contains(metrics, "test-run") ||
		strings.Contains(metrics, "nebula_app_") || !strings.Contains(metrics, "nebula_runs_passed_total 1") {
		t.Fatal("invalid metric labels")
	}
	report := query("admin", "/api/insights/run?id=test-run", "", 200)
	if !strings.Contains(report, `"message":"measured"`) || !strings.Contains(report, `"value":3`) {
		t.Fatal(report)
	}
	if system := query("admin", "/api/insights/system", "", 200); !strings.Contains(system, `"agents":1`) {
		t.Fatal(system)
	}
	var result bytes.Buffer
	if err := run(ctx, []string{"insights", "--db", path, "--project", "test"}, &result, io.Discard); err != nil {
		t.Fatal(err)
	}
	var overview struct{ Totals struct{ Count, Passed int } }
	if json.Unmarshal(result.Bytes(), &overview) != nil || overview.Totals.Count != 1 || overview.Totals.Passed != 1 {
		t.Fatal(result.String())
	}
}
