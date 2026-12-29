package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"nebula/internal/access"
	"nebula/internal/cluster"
	"nebula/internal/scheduler"
)

func executionJSON(t *testing.T, status string, args ...string) runResult {
	t.Helper()
	var out, logs bytes.Buffer
	err := run(t.Context(), append(args, "--json"), &out, &logs)
	var result runResult
	if json.Unmarshal(out.Bytes(), &result) != nil || result.Status != status ||
		(err != nil) != (status == "failed") || (result.Error != nil) != (err != nil) ||
		(result.Result != nil) != (status == "passed") || (result.WaitingError != nil) != (status == "waiting") {
		t.Fatalf("%v: want %s, got %s, err %v, stderr %s", args, status, out.String(), err, logs.String())
	}
	if err != nil && (result.Error.Code == "" || result.Error.Message != err.Error()) {
		t.Fatalf("%v: %v, failure %s", args, err, out.String())
	}
	return result
}

func TestExecutionJSONLocal(t *testing.T) {
	t.Chdir(t.TempDir())
	mockFleetCLI(t)
	devWrite(t, "echo.ts", `export default value => value`)
	devWrite(t, "wait.ts", limitedPipeline)
	devWrite(t, "fail.ts", `export default () => { throw Error("boom") }`)

	wait := executionJSON(t, "waiting", "run", "wait.ts", "--id", "w", "--db", "runs.db")
	if wait.ID != "w" || wait.WakeAt <= 0 || wait.Reason != "signal" {
		t.Fatalf("wait: %+v", wait)
	}
	resumed := executionJSON(t, "waiting", "resume", "wait.ts", "--id", "w", "--db", "runs.db")
	if resumed.ID != "w" || resumed.WakeAt != wait.WakeAt || resumed.Reason != wait.Reason {
		t.Fatalf("resume: %+v", resumed)
	}
	var raw bytes.Buffer
	if err := run(t.Context(), []string{"resume", "wait.ts", "--id", "w", "--db", "runs.db"}, &raw, io.Discard); err != nil || strings.Contains(raw.String(), `"id"`) {
		t.Fatalf("legacy wait: %s, %v", raw.String(), err)
	}
	for _, value := range []string{"null", "false", "42", `"hello"`, `[1,{"n":null}]`, strings.TrimSpace(raw.String()), `{"status":"failed","error":{"code":"oops"}}`} {
		got := executionJSON(t, "passed", "run", "echo.ts", "--input", value)
		if got.ID != "" || string(got.Result) != value {
			t.Errorf("echo %s: id %q, got %s", value, got.ID, got.Result)
		}
	}
	for _, args := range [][]string{
		{"run", "fail.ts", "--id", "f", "--db", "runs.db"},
		{"resume", "fail.ts", "--id", "f", "--db", "runs.db"},
		{"rerun", "f", "--id", "again"},
	} {
		failed := executionJSON(t, "failed", args...)
		if failed.ID == "" || failed.Error.Code != "execution_failed" || !strings.Contains(failed.Error.Message, "boom") {
			t.Fatalf("%v failure: %+v", args, failed.Error)
		}
	}
	setup := executionJSON(t, "failed", "resume", "echo.ts", "--id", "r", "--db", "missing.db")
	if setup.Error.Code != "command_failed" {
		t.Fatalf("setup: %+v", setup.Error)
	}
}

func TestExecutionJSONRerun(t *testing.T) {
	t.Chdir(t.TempDir())
	mockFleetCLI(t)
	devWrite(t, "job.ts", `export default () => ({status:"waiting"})`)
	for _, cmd := range []string{"run", "resume"} {
		r := executionJSON(t, "passed", cmd, "job.ts", "--id", "source", "--db", "runs.db")
		if r.ID != "source" || string(r.Result) != `{"status":"waiting"}` {
			t.Fatalf("%s: %+v", cmd, r)
		}
	}
	checkDryRun(t)
	r := executionJSON(t, "passed", "rerun", "source")
	if !strings.HasPrefix(r.ID, "run-") || string(r.Result) != `{"status":"waiting"}` {
		t.Fatalf("rerun: %+v", r)
	}
}

func checkDryRun(t *testing.T, args ...string) {
	t.Helper()
	var plan, withJSON bytes.Buffer
	base := append([]string{"rerun", "source", "--dry-run"}, args...)
	if err := run(t.Context(), base, &plan, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), append(base, "--json"), &withJSON, io.Discard); err != nil ||
		!bytes.Contains(plan.Bytes(), []byte(`"decisions"`)) || plan.String() != withJSON.String() {
		t.Fatalf("plan %s, with --json %s, err %v", plan.String(), withJSON.String(), err)
	}
}

func TestExecutionJSONRemote(t *testing.T) {
	t.Chdir(t.TempDir())
	devWrite(t, "echo.ts", `export default value => value`)
	devWrite(t, "wait.ts", limitedPipeline)
	devWrite(t, "fail.ts", `export default () => { throw Error("boom") }`)

	// Exercise the real submission and rerun handlers without a service,
	// agents or background wakeups. These pipelines need no step handlers.
	c := sourceCoordinator(t)
	c.logs, c.live = io.Discard, make(map[string]*running)
	c.scheduler = scheduler.New(c.schedulerConfig())
	c.hub = cluster.NewHub(c.scheduler, c.ledger, c.store)
	defer c.wg.Wait()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/submit", c.submission)
	mux.HandleFunc("POST /api/rerun", newCatalogAPI(c, nil).rerun)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := c.ledger.Access.System(access.Admin)
		mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, u)))
	}))
	defer server.Close()
	t.Setenv("NEBULA_SERVER", server.URL)
	t.Setenv("NEBULA_TOKEN", "test-token")

	const value = `{"id":"source","status":"waiting","wakeAt":42,"reason":"signal"}`
	passed := executionJSON(t, "passed", "run", "--remote", "--id", "source", "echo.ts", "--input", value)
	if passed.ID != "source" || string(passed.Result) != value {
		t.Fatalf("passed: %+v", passed)
	}
	if r := executionJSON(t, "passed", "run", "--remote", "echo.ts", "--input", "null"); string(r.Result) != "null" {
		t.Fatalf("expected explicit null, got %s", r.Result)
	}
	wait := executionJSON(t, "waiting", "run", "wait.ts", "--remote")
	if wait.ID == "" || wait.Reason != "signal" || wait.WakeAt <= 0 {
		t.Fatalf("waiting: %+v", wait)
	}
	failed := executionJSON(t, "failed", "run", "fail.ts", "--remote", "--id", "oops")
	if failed.ID != "oops" || failed.Error.Code != "execution_failed" || !strings.Contains(failed.Error.Message, "boom") {
		t.Fatalf("failure: %+v", failed.Error)
	}
	var raw bytes.Buffer
	if err := run(t.Context(), []string{"run", "--remote", "echo.ts", "--input", value}, &raw, io.Discard); err != nil || strings.TrimSpace(raw.String()) != value {
		t.Fatalf("raw response: %q, %v", raw.String(), err)
	}
	checkDryRun(t, "--remote")
	accepted := executionJSON(t, "accepted", "rerun", "source", "--remote")
	if !strings.HasPrefix(accepted.ID, "run-") {
		t.Fatalf("rerun: %+v", accepted)
	}
	detached := executionJSON(t, "accepted", "run", "--remote", "--detach", "echo.ts", "--id", "detach")
	if detached.ID != "detach" {
		t.Fatalf("detached: %+v", detached)
	}
}

func TestExecutionJSONRequiresCoordinatorSupport(t *testing.T) {
	t.Chdir(t.TempDir())
	devWrite(t, "echo.ts", `export default value => value`)
	t.Setenv("NEBULA_TOKEN", "test-token")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req submission
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !req.Envelope {
			t.Errorf("expected explicit request for a structured result: %v", err)
		}
		switch req.ID {
		case "legacy":
			http.Error(w, `json: unknown field "envelope"`, 400)
		case "silent":
			io.WriteString(w, `{"id":"silent","status":"passed","result":"raw user data"}`)
		case "missing":
			w.Header().Set(resultHeader, "v1")
			io.WriteString(w, `{"id":"missing","status":"passed"}`)
		case "redact":
			w.Header().Set(resultHeader, "v1")
			w.WriteHeader(http.StatusUnprocessableEntity)
			io.WriteString(w, `{"id":"redact","status":"failed","error":{"code":"execution_failed","message":"test-token"}}`)
		}
	}))
	defer server.Close()
	t.Setenv("NEBULA_SERVER", server.URL)
	for _, id := range []string{"legacy", "silent", "missing"} {
		r := executionJSON(t, "failed", "run", "--remote", "--id", id, "echo.ts")
		if r.ID != id || r.Error.Code != "coordinator_failed" || strings.Contains(r.Error.Message, "raw user data") {
			t.Fatalf("unexpected %s response: %+v", id, r.Error)
		}
	}
	r := executionJSON(t, "failed", "run", "--remote", "--id", "redact", "echo.ts")
	if r.Error.Code != "execution_failed" || strings.Contains(r.Error.Message, "test-token") {
		t.Fatalf("expected redacted coordinator error, got %+v", r.Error)
	}
}
