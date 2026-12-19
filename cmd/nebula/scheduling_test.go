package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"nebula/internal/admin"
	"nebula/internal/cluster"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/maintenance"
	"nebula/internal/orchestration"
	"nebula/internal/scheduler"
	"nebula/internal/telemetry"
)

func TestManagedQueueDrainsAndRevives(t *testing.T) {
	dir := t.TempDir()
	path, entry := filepath.Join(dir, "runs.db"), filepath.Join(dir, "job.ts")
	ctx, base := startChildServer(t, path)
	query := coordinatorQuery(t, ctx, base)
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := os.WriteFile(entry, []byte(`
		import { pipeline, step } from "@nebula/sdk"
		export default pipeline("job", text => step("sha256")(text))
	`), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := orchestration.CaptureSubmission(ctx, entry, "", `"value"`)
	if err != nil {
		t.Fatal(err)
	}
	s.Timeout, s.Queue = time.Minute, "ci"
	submit := func(id string, status int) {
		t.Helper()
		data, err := json.Marshal(submission{ID: id, Program: s, Detach: true})
		if err != nil {
			t.Fatal(err)
		}
		query("test-admin", "/api/submit", string(data), status)
	}
	var state admin.State
	if err := json.Unmarshal([]byte(query("test-admin", "/api/admin", "", 200)), &state); err != nil {
		t.Fatal(err)
	}
	edit := func(config string) {
		t.Helper()
		body := fmt.Sprintf(`{"version":%d,"config":%s}`, state.Version, config)
		if err := json.Unmarshal([]byte(query("test-admin", "/api/admin", body, 200)), &state); err != nil {
			t.Fatal(err)
		}
	}
	visible := func(want bool) {
		t.Helper()
		var result struct{ Queues []string }
		if err := json.Unmarshal([]byte(query("test-admin", "/api/pipelines", "", 200)), &result); err != nil {
			t.Fatal(err)
		}
		if slices.Contains(result.Queues, "ci") != want {
			t.Fatalf("catalog queue choices: %v", result.Queues)
		}
	}
	queue := func() scheduler.QueueState {
		t.Helper()
		var snapshot scheduler.Snapshot
		if err := json.Unmarshal([]byte(query("test-admin", "/api/cluster?view=queues", "", 200)), &snapshot); err != nil {
			t.Fatal(err)
		}
		for _, q := range snapshot.Queues {
			if q.Name == "ci" {
				return q
			}
		}
		t.Fatal("lost queue")
		return scheduler.QueueState{}
	}

	edit(`{"queues":{"ci":{"weight":2}},"settings":{"maxRuns":2}}`)
	visible(true)
	query("test-admin", "/api/control", `{"action":"pause","id":"ci"}`, 200)
	submit("first", 202)
	submit("second", 202)
	deadline := time.Now().Add(5 * time.Second)
	for queue().Waiting != 2 {
		if time.Now().After(deadline) {
			t.Fatalf("missing accepted work: %+v", queue())
		}
		time.Sleep(10 * time.Millisecond)
	}
	edit(`{"queues":{"ci":{"weight":5,"maxConcurrentRuns":1,"archived":true}},"settings":{"maxRuns":1,"maxReady":1}}`)
	visible(false)
	if q := queue(); !q.Paused || q.Weight != 5 || q.MaxConcurrentRuns != 1 || q.Waiting != 2 {
		t.Fatalf("edit reset paused queue: %+v", q)
	}
	submit("overload", 429)
	edit(`{"settings":{"maxRuns":3},"retention":{"logs":"12h"}}`)
	submit("closed", 409)
	var report maintenance.Report
	if err := json.Unmarshal([]byte(query("test-admin", "/api/storage", "", 200)), &report); err != nil || report.Retention.Logs != "12h" {
		t.Fatalf("stale dashboard retention: %+v, %v", report.Retention, err)
	}
	query("test-admin", "/api/control", `{"action":"unpause","id":"ci"}`, 200)
	waitForRun(t, store, "first", "passed")
	waitForRun(t, store, "second", "passed")
	edit(`{"queues":{"ci":{"weight":3}}}`)
	visible(true)
	submit("revived", 202)
	waitForRun(t, store, "revived", "passed")
}

// The oldest accepted run needs the same permit as the two interrupted
// owners. Neither ordinary restarts nor new work may take their exemption.
func TestRestartAboveManagedLimitWithRemotePermits(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	dir := t.TempDir()
	path, entry := filepath.Join(dir, "runs.db"), filepath.Join(dir, "job.ts")
	if err := os.WriteFile(entry, []byte(`
		import { pipeline, step } from "@nebula/sdk"
		const digest = step("sha256", {concurrency: {group: "publish", limit: 2}})
		export default pipeline("job", text => digest(text))
	`), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := orchestration.CaptureSubmission(ctx, entry, "", `"value"`)
	if err != nil {
		t.Fatal(err)
	}
	s.Timeout = time.Minute
	program, err := s.Compile()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	db, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ledger, err := cluster.OpenLedger(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	sch := scheduler.New(scheduler.Config{})
	if err := sch.Register(scheduler.Agent{ID: "remote", Handlers: []string{"sha256"}}); err != nil {
		t.Fatal(err)
	}
	const profile = "cluster-v1:"
	for n, id := range []string{"oldest", "one", "two"} {
		if err := ledger.Submit(ctx, id, profile, data, "", nil); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			continue
		}
		if err := sch.Begin(id, scheduler.Policy{}); err != nil {
			t.Fatal(err)
		}
		// Commit actual VM history up to authorization, with an unexpired
		// lease for a remote worker that hasn't yet reconnected.
		run := engine.Run{
			ID: id, Definition: profile + "cli-v1:", ResumeKey: profile, Steps: registry("", io.Discard),
			History: cutHistory{db, engine.Authorized}, Scheduler: sch,
		}
		run.Offer = func(ctx context.Context, a engine.Assignment) (engine.Reservation, error) {
			_, err := ledger.AdminDB().ExecContext(ctx, `INSERT INTO leases(token,generation,expires,agent,run,invocation,attempt)
				VALUES(?,'test',?,?,?,?,?)`, fmt.Sprintf("%040x", n), time.Now().Add(time.Minute).UnixMicro(), a.Agent, id, a.Invocation, a.Attempt)
			return engine.Reservation{Start: run.Steps[a.Handler]}, err
		}
		if _, err := program.Execute(ctx, json.RawMessage(s.Input), run); !errors.Is(err, errCut) {
			t.Fatalf("preparing %s: %v", id, err)
		}
		sch.End(id)
	}
	if err := ledger.Close(); err != nil {
		t.Fatal(err)
	}

	serverCtx, base := startChildServer(t, path) // maxRuns = 1
	query := coordinatorQuery(t, serverCtx, base)
	var snapshot struct{ Runs []struct{ ID string } }
	if err := json.Unmarshal([]byte(query("test-admin", "/api/cluster", "", 200)), &snapshot); err != nil ||
		len(snapshot.Runs) != 2 || snapshot.Runs[0].ID != "one" || snapshot.Runs[1].ID != "two" {
		t.Fatalf("expected just the two permit owners: %+v, %v", snapshot, err)
	}
	fresh, err := json.Marshal(submission{ID: "fresh", Program: s, Detach: true})
	if err != nil {
		t.Fatal(err)
	}
	query("test-admin", "/api/submit", string(fresh), 429)
	query("test-admin", "/api/control", `{"action":"cancel","id":"one"}`, 200)
	waitForRun(t, db, "one", engine.Canceled)
	query("test-admin", "/api/submit", string(fresh), 429)
	if events, err := db.Load(ctx, "oldest"); err != nil || len(events) != 0 {
		t.Fatalf("ordinary work ran at the limit: %v, %v", events, err)
	}
	query("test-admin", "/api/control", `{"action":"cancel","id":"two"}`, 200)
	waitForRun(t, db, "oldest", "passed")
}

func TestRecordedPolicyChangesBetweenSamples(t *testing.T) {
	cfg, err := config("")
	if err != nil {
		t.Fatal(err)
	}
	c := &coordinator{cfg: cfg}
	c.scheduler = scheduler.New(c.schedulerConfig())
	c.obs = &observation{Metrics: telemetry.New(), scheduler: c.scheduler}
	c.obs.simulation = newSimulationRecorder(c.obs, c.schedulerConfig())
	db, err := history.OpenAnalytics(t.Context(), filepath.Join(t.TempDir(), "runs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.InitSimulation(t.Context()); err != nil {
		t.Fatal(err)
	}
	var worker sync.WaitGroup
	worker.Go(func() { c.obs.simulation.flush(db) })
	for _, weight := range []int{2, 4} {
		s := &admin.State{Config: cfg.seedManagement()}
		s.Config.Queues["ci"] = admin.Queue{Weight: weight}
		s.Config.Settings.MaxReady = 100 * weight
		*s.Config.Settings.PreemptForCritical = weight == 4
		c.adminState.Store(s)
		c.applyScheduling(s)
	}
	worker.Wait()
	c.obs.simulation.flush(db)
	changes, err := db.SimulationFleet(t.Context(), 0, time.Now().UnixMicro()+1)
	if err != nil || len(changes) != 3 || changes[0].Config.Queues["ci"].Weight != 0 {
		t.Fatalf("unexpected policy timeline: %+v, %v", changes, err)
	}
	for i, weight := range []int{2, 4} {
		got := changes[i+1].Config
		if got.Queues["ci"].Weight != weight || got.MaxReady != 100*weight || got.PreemptForCritical != (weight == 4) {
			t.Fatalf("incorrect historical snapshot: %+v", got)
		}
	}
}

func TestManagedRetentionCycles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		path := filepath.Join(t.TempDir(), "runs.db")
		db, err := history.Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		addRun := func(id string, at int64) {
			t.Helper()
			for n, kind := range []string{engine.Started, engine.Finished} {
				if err := db.Append(ctx, id, n, engine.Event{Kind: kind, At: at + int64(n)}); err != nil {
					t.Fatal(err)
				}
			}
		}
		addRun("old", 1)
		addRun("new", 3)
		c := new(coordinator)
		service := maintenance.Service{Path: path}
		reports := c.storageReports(service)
		var logs bytes.Buffer
		stop := c.startManagedRetention(ctx, service, &logs)
		defer stop()
		synctest.Wait() // initial pass, disabled
		set := func(settings admin.Retention) {
			c.adminState.Store(&admin.State{Config: admin.Config{Retention: &settings}})
		}
		set(admin.Retention{Runs: "1d", KeepLast: 1})
		plan, err := reports.Plan(ctx, maintenance.Settings{Runs: "1d"})
		if err != nil || plan.Summary.Runs != 2 || plan.Summary.Applied {
			t.Fatalf("preview: %+v %v", plan, err)
		}
		time.Sleep(time.Hour)
		synctest.Wait()
		report, err := reports.Inspect(ctx)
		if err != nil || report.Runs != 1 || report.Retention.KeepLast != 1 {
			t.Fatalf("enabled pass: %+v, %v, %s", report, err, logs.String())
		}
		set(admin.Retention{})
		addRun("next", 5)
		time.Sleep(time.Hour)
		synctest.Wait()
		report, err = reports.Inspect(ctx)
		if err != nil || report.Runs != 2 || report.Retention.Enabled() || logs.Len() != 0 {
			t.Fatalf("disabled pass: %+v, %v, %s", report, err, logs.String())
		}
	})
}
