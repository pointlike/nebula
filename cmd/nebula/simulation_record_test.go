package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"nebula/internal/history"
	"nebula/internal/scheduler"
	"nebula/internal/telemetry"
)

func TestCoordinatorRecordsSimulation(t *testing.T) {
	t.Setenv("NEBULA_TOKEN", "admin")
	t.Setenv("NEBULA_RUN_TOKEN", "")
	dir := t.TempDir()
	path := filepath.Join(dir, "runs.db")
	const config = `{"maxRuns":1,"maxReady":43,"preemptForCritical":true,"queues":{"build":{"weight":3,"maxConcurrentRuns":2}}}`
	for file, data := range map[string]string{
		"config.json": config, "nebula.json": `{"name":"demo","pipelines":{"job":"job.ts"}}`,
		"job.ts": strings.Replace(catalogEntry, `priority: "low"`, `queue: "build", priority: "low"`, 1),
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	var wg sync.WaitGroup
	defer func() { stop(); wg.Wait() }()
	log := notices{make(chan string, 64)}
	wg.Go(func() {
		if err := serve(ctx, []string{"--listen", "127.0.0.1:0", "--project", dir, "--db", path,
			"--config", filepath.Join(dir, "config.json"), "--record-simulation"}, log); err != nil {
			t.Error(err)
		}
	})
	base := log.expect(t, "Nebula coordinator: ")
	query := coordinatorQuery(t, ctx, base)
	query("admin", "/api/access", `{"op":"boundary","scope":"demo","agents":["local"]}`, 200)
	query("admin", "/api/control", `{"action":"pause","id":"build"}`, 200)
	const launch = "/api/pipelines/demo/job/run"
	query("admin", launch, `{"id":"job","jobs":7,"input":{"text":"private"}}`, 202)
	query("admin", launch, `{"id":"denied"}`, 429)
	query("admin", "/api/control", `{"action":"unpause","id":"build"}`, 200)
	log.expect(t, `run "job" finished`)
	// Raw submissions discover the root policy in the VM after admission.
	if err := run(ctx, []string{"run", "--remote", "--server", base, "--id", "raw", "--priority", "high",
		filepath.Join(dir, "job.ts")}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	query("admin", "/api/control", `{"action":"pause","id":"build"}`, 200)
	query("admin", "/api/control", `{"action":"drain","id":"local"}`, 200)
	stop()
	wg.Wait()

	db, err := history.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	end := time.Now().UnixMicro() + 1
	p, rejected, err := db.SimulationPolicies(t.Context(), 0, end)
	job, raw := p["job"], p["raw"]
	if err != nil || rejected != 1 || len(p) != 2 || job.SubmittedUs <= 0 ||
		job.Policy.Queue != "build" || job.Policy.Priority != "low" || job.Parallelism != 7 ||
		job.Scope == nil || job.Scope.Agents["local"] != "general" ||
		raw.Policy.Queue != "build" || raw.Policy.Priority != "high" || raw.Scope != nil {
		t.Fatalf("admissions: %+v rejected=%d err=%v", p, rejected, err)
	}
	fleet, err := db.SimulationFleet(t.Context(), 0, end)
	if err != nil || len(fleet) < 2 || fleet[0].AtUs > job.SubmittedUs {
		t.Fatalf("fleet: %+v %v", fleet, err)
	}
	last := fleet[len(fleet)-1]
	if !slices.Equal(last.Paused, []string{"build"}) || !slices.Equal(last.Drained, []string{"local"}) ||
		len(last.Agents) != 1 || last.Agents[0].Capacity.CPUMillis <= 0 ||
		last.Config.MaxReady != 43 || !last.Config.PreemptForCritical ||
		last.Config.Queues["build"] != (scheduler.Queue{Weight: 3, MaxConcurrentRuns: 2}) {
		t.Fatalf("fleet changes: %+v", fleet)
	}
}

func TestSimulationRecordingDrops(t *testing.T) {
	o := &observation{Metrics: telemetry.New(), scheduler: scheduler.New(scheduler.Config{})}
	r := newSimulationRecorder(o, scheduler.Config{})
	for range cap(r.admissions) + 1 {
		r.reject()
	}
	if o.Dropped.Load() != 1 {
		t.Fatal("saturated recorder did not account for dropped telemetry")
	}
	db, err := history.OpenAnalytics(t.Context(), filepath.Join(t.TempDir(), "runs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r.flush(db) // absent tables: lose this batch without blocking later samples
	if o.Dropped.Load() < uint64(cap(r.admissions))+1 {
		t.Fatal("write failures were not counted")
	}
	if err := db.InitSimulation(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.reject()
	r.flush(db)
	if _, n, err := db.SimulationPolicies(t.Context(), 0, time.Now().UnixMicro()+1); err != nil || n != 1 {
		t.Fatalf("later observations lost: %d %v", n, err)
	}
}
