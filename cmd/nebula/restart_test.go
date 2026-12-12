package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"nebula/internal/cluster"
	"nebula/internal/history"
	"nebula/internal/orchestration"
)

// A smaller maxRuns after restart must not strand the coordinator or let
// new submissions jump ahead of previously accepted work.
func TestRestartWithSmallerCapacity(t *testing.T) {
	dir := t.TempDir()
	path, entry := filepath.Join(dir, "runs.db"), filepath.Join(dir, "job.ts")
	if err := os.WriteFile(entry, []byte(`
		import { pipeline, step } from "@nebula/sdk"
		const digest = step("sha256", {requires:{labels:["offline"]}})
		export default pipeline("digest", (value: string) => value === "hold" ? digest(value) : step("sha256")(value))
	`), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := orchestration.CaptureSubmission(t.Context(), entry, "", `"hold"`)
	if err != nil {
		t.Fatal(err)
	}
	s.Timeout = 15 * time.Second
	store, err := history.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ledger, err := cluster.OpenLedger(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b", "c"} {
		data, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		if err := ledger.Submit(t.Context(), id, "cluster-v1:", data, "", nil); err != nil {
			t.Fatal(err)
		}
		s.Input = `"next"`
	}
	if err := ledger.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, base := startChildServer(t, path)
	waitForRun(t, store, "a", "running")
	for _, id := range []string{"b", "c"} {
		if events, err := store.Load(ctx, id); err != nil || len(events) != 0 {
			t.Fatalf("premature admission of %s: %v %v", id, events, err)
		}
	}
	request := submission{ID: "fresh", Program: s, Detach: true}
	resp, err := coordinatorRequest(ctx, base, "/api/submit", "test-admin", request)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("expected retryable overload, got %s: %v", resp.Status, resp.Header)
	}
	// The catalog launch path must expose the same backpressure.
	if err := os.WriteFile(filepath.Join(dir, "nebula.json"), []byte(`{"name":"demo","pipelines":{"job":"job.ts"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, []string{"publish", "--server", base, dir}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	coordinatorQuery(t, ctx, base)("test-admin", "/api/pipelines/demo/job/run", `{"input":"next"}`, http.StatusTooManyRequests)
	if err := run(ctx, []string{"cancel", "--server", base, "a"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"b", "c"} {
		detail := waitForRun(t, store, id, "passed")
		if len(detail.Nodes) != 2 || detail.Nodes[1].CompletedAttempts != 1 {
			t.Fatalf("unexpected effects: %+v", detail.Nodes)
		}
	}
}
