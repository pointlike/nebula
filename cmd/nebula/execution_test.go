package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"nebula/internal/forecast"
	"nebula/internal/history"
	"nebula/internal/runs"
)

// Hold the same queue on either side of a durable wait. The coordinator
// releases the first VM, so progress on the second turn must survive replay.
func TestExecutionPhasesAcrossSignal(t *testing.T) {
	base := managedCoordinator(t, filepath.Join(t.TempDir(), "history.db"))
	query := coordinatorQuery(t, t.Context(), base)
	const entry = `
		import { pipeline, step } from "@nebula/sdk"
		import { signal } from "@nebula/sdk/events"
		const go = signal("go", value => value)
		export default pipeline("release", async () => {
			await step("sha256")("before")
			await go({key:"v1",timeout:"1h"})
			return step("sha256")("after")
		}, {concurrency: {group: "one"}})`
	query("root", "/api/publish", fmt.Sprintf(`{"name":"demo","pipelines":{"job":{"entry":"job.ts","sources":{"job.ts":%q}}}}`, entry), 200)
	hold := func(action string) {
		query("root", "/api/control", `{"action":"`+action+`","id":"default"}`, 200)
	}
	check := func(id, status, phase, reason string) {
		t.Helper()
		deadline := time.Now().Add(6 * time.Second)
		for {
			data := query("root", "/api/runs?phase="+phase+"&id="+id, "", 200)
			var page runs.Page
			if err := json.Unmarshal([]byte(data), &page); err != nil {
				t.Fatal(err)
			}
			if len(page.Runs) == 1 && page.Runs[0].Reason == reason {
				row := page.Runs[0]
				if row.Status != status {
					t.Fatalf("changed lifecycle: %+v", row)
				}
				body := query("root", "/api/pipelines/recent?key=demo%2Fjob", "", 200)
				recent := decodeCatalogRecent(t, body)
				want := history.CatalogRun{
					ID: id, StartedAt: row.StartedAt, EndedAt: row.EndedAt, Status: row.Status,
					WakeAt: row.WakeAt, Execution: row.Execution,
				}
				if !slices.Contains(recent["demo/job"], want) {
					t.Fatalf("catalog disagrees with %s: %s", data, body)
				}
				var detail struct {
					runs.Detail
					runs.WallTime
					Forecast *forecast.Prediction
				}
				// Neither the active step nor its timing is in this window.
				body = query("root", "/api/run?id="+id+"&limit=1", "", 200)
				if err := json.Unmarshal([]byte(body), &detail); err != nil || detail.Execution != row.Execution ||
					detail.Status != status || detail.QueueUs <= 0 || len(detail.Nodes) != 1 {
					t.Fatalf("window disagrees with %s: %s (%v)", data, body, err)
				}
				if reason == "queue_paused" && (row.Queued != 1 || row.Executing != 0 || row.PhaseSince == 0 || detail.TimingAt == 0) {
					t.Fatalf("missing queued activity: %s", body)
				}
				if f := detail.Forecast; f != nil && (f.RemainingUs > 0 || f.QueueUs > 0 || status == "passed" || len(f.Steps) != 0) {
					t.Fatalf("unexpected prediction during %s / %s: %s", status, reason, body)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("want %s (%s): %s", phase, reason, data)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	hold("pause")
	query("root", "/api/pipelines/demo/job/run", `{"id":"release"}`, 202)
	check("release", "running", "queued", "queue_paused")
	hold("unpause")
	check("release", "waiting", "waiting", "signal")
	hold("pause")
	// A second release owns the group when the signal arrives. Admission
	// must take precedence over the journal's now-satisfied signal wait.
	query("root", "/api/pipelines/demo/job/run", `{"id":"other"}`, 202)
	check("other", "running", "queued", "queue_paused")
	// The phase filter and recent page must not hide an older suspension.
	var home struct {
		runs.Page
		Queued, Waiting, Signals int
		Signal, Blocker          runs.Summary
		Labels                   map[string]struct{ Source, Signal string }
	}
	data := query("root", "/api/overview?project=demo&phase=queued&limit=1", "", 200)
	if err := json.Unmarshal([]byte(data), &home); err != nil || home.Queued != 1 || home.Waiting != 1 ||
		home.Signals != 1 || home.Signal.ID != "release" || home.Blocker.ID != "other" ||
		home.Blocker.Reason != "queue_paused" || len(home.Runs) != 1 || home.Labels["other"].Source != "manual" || home.Labels["release"].Signal != "go" {
		t.Fatalf("overview: %s (%v)", data, err)
	}
	query("root", "/api/signal", `{"id":"ok","run":"release","name":"go","key":"v1","data":1}`, 202)
	check("release", "waiting", "waiting", "run_group")
	query("root", "/api/control", `{"action":"cancel","id":"other"}`, 200)
	check("release", "running", "waiting", "queue_paused")
	hold("unpause")
	check("release", "passed", "passed", "")
}
