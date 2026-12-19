package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"nebula/internal/admin"
	"nebula/internal/scheduler"
	"nebula/internal/simulation"
)

func runAdminCLI(t *testing.T, wantOK bool, args ...string) string {
	t.Helper()
	var out, logs bytes.Buffer
	err := run(t.Context(), args, &out, &logs)
	if (err == nil) != wantOK {
		t.Fatalf("%v: err=%v, out=%s, logs=%s", args, err, &out, &logs)
	}
	return out.String()
}

func TestAdminCLIReviewedPlanAndExport(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("NEBULA_AGENT_TOKEN", "")
	t.Setenv("NEBULA_SERVER", managedCoordinator(t, filepath.Join(dir, "runs.db")))
	cli := func(args ...string) string {
		t.Helper()
		return runAdminCLI(t, true, args...)
	}

	cli("queue", "create", "ci", "--weight", "3", "--max-concurrent-runs=4")
	cli("queue", "update", "ci", "--description", "old")
	var queue admin.Queue
	if err := json.Unmarshal([]byte(cli("queue", "get", "ci", "--json")), &queue); err != nil ||
		queue.Description != "old" || queue.Weight != 3 || queue.MaxConcurrentRuns != 4 {
		t.Fatalf("partial edit lost queue fields: %+v (%v)", queue, err)
	}
	cli("pool", "create", "build", "--max-agents", "2")
	cli("pool", "update", "build", "--max-agents", "0")
	cli("pool", "archive", "build")
	if got := cli("pool", "list", "--json"); !strings.Contains(got, `"archived":true`) || strings.Contains(got, `"maxAgents":2`) {
		t.Fatalf("pool not archived or limit retained: %s", got)
	}
	cli("pool", "unarchive", "build")
	cli("team", "create", "dev")

	file := filepath.Join(dir, "infra.ts")
	const source = `
	import { defineAdmin, queue, pool } from "@nebula/sdk/admin"
	const ci = queue("ci", { weight: 5, description: "<build> \n \"test\" & 🚀" })
	const build = pool("build", { maxAgents: 6 })
	export default defineAdmin({
		queues: [ci], pools: [build],
		projects: { shop: { defaultQueue: ci, allowedQueues: [ci], allowedPools: [build] } },
		grants: [{ subject: "team:dev", role: "runner", scope: "shop" }],
		settings: { preemptForCritical: false, maxReady: 32 }, retention: { logs: "7d" }
	})`
	if err := os.WriteFile(file, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	cli("admin", "check", file)
	runAdminCLI(t, false, "admin", "plan", file) // existing manual resources
	planFile := filepath.Join(dir, "review.json")
	preview := cli("admin", "plan", "--adopt", file, "--out", planFile, "--simulate", "--since", "7d")
	if !strings.Contains(preview, "adopt queues/ci") || !strings.Contains(preview, "No runs") || strings.Contains(preview, "Baseline") {
		t.Fatalf("unexpected empty-history preview: %s", preview)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	runAdminCLI(t, false, "admin", "apply", planFile, "--owner", "different")
	var applied admin.State
	if err := json.Unmarshal([]byte(cli("admin", "apply", planFile, "--json")), &applied); err != nil ||
		applied.Owners["queues/ci"] != "infra.ts" || applied.Config.Queues["ci"].Weight != 5 ||
		applied.Config.Projects["shop"].DefaultQueue != "ci" {
		t.Fatalf("reviewed plan not applied: %+v (%v)", applied, err)
	}
	runAdminCLI(t, false, "admin", "apply", planFile) // stale, must not replan
	runAdminCLI(t, false, "queue", "update", "ci", "--weight", "10")
	for _, format := range []string{"ts", "js", "json"} {
		export := filepath.Join(dir, "copy."+format)
		cli("admin", "export", "--out", export, "--format", format)
		var cfg admin.Config
		if err := json.Unmarshal([]byte(cli("admin", "describe", export, "--json")), &cfg); err != nil || !reflect.DeepEqual(cfg, applied.Config) {
			t.Fatalf("%s export lost configuration: %+v (%v)", format, cfg, err)
		}
	}

	partial := filepath.Join(dir, "partial.json")
	if err := os.WriteFile(partial, []byte(`{"queues":{"ci":{"weight":6}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	cli("admin", "apply", partial, "--owner", "infra.ts")
	if got := cli("admin", "status", "--json"); !strings.Contains(got, `"projects/shop":"infra.ts"`) {
		t.Fatalf("omitting a policy removed it: %s", got)
	}
	key := "grants/team:dev runner shop"
	cli("admin", "apply", "--owner", "infra.ts", "--remove", key, "--remove", "projects/shop")
	if got := cli("admin", "history", "--key", key); !strings.Contains(got, "remove "+key) || strings.Contains(got, "update queues/ci") {
		t.Fatalf("unexpected resource history: %s", got)
	}
}

func TestAdminCLIReplayAndExactApply(t *testing.T) {
	// Two simultaneous runs fit on the recorded worker, but the proposed
	// queue cap should leave the second unfinished at the end of the window.
	run := simulation.Run{
		Policy: scheduler.Policy{Queue: "ci"}, Pipeline: "shop/build",
		Steps: []simulation.Step{{Name: "compile", DurationUs: 3000000}},
	}
	work := simulation.Workload{
		Version: simulation.Version, DurationUs: 5000000,
		Config: scheduler.Config{Queues: map[string]scheduler.Queue{"ci": {Weight: 1}}},
		Agents: []scheduler.Agent{{ID: "a", MaxConcurrent: 2, Handlers: []string{"compile"}}},
		Runs:   []simulation.Run{run, run},
	}
	file := filepath.Join(t.TempDir(), "infra.json")
	const manifest = `{"queues":{"ci":{"weight":1,"maxConcurrentRuns":1}}}`
	if err := os.WriteFile(file, []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	current := admin.State{ID: "test", Version: 4, Config: admin.Config{Queues: map[string]admin.Queue{
		"default": {Weight: 1}, "ci": {Weight: 1},
	}}}
	req := admin.Request{Owner: "infra.json", Adopt: true}
	if err := json.Unmarshal([]byte(manifest), &req.Config); err != nil {
		t.Fatal(err)
	}
	plan, next, err := admin.Build(current, req)
	if err != nil {
		t.Fatal(err)
	}
	mockFleetCLI(t,
		fleetExchange{"POST /api/admin/plan", req, plan},
		fleetExchange{"GET /api/simulations", nil, work},
		fleetExchange{"POST /api/admin/apply", plan, next},
	)
	path := file + ".plan"
	out := runAdminCLI(t, true, "admin", "--json", "plan", file, "--simulate", "--adopt", "--out", path)
	var preview struct{ Simulation adminReplay }
	if err := json.Unmarshal([]byte(out), &preview); err != nil {
		t.Fatal(err)
	}
	s := preview.Simulation
	if s.Baseline == nil || s.Candidate == nil || s.Baseline.Completed != 2 || s.Candidate.Completed != 1 || s.Candidate.Unfinished != 1 {
		t.Fatalf("wrong replay: %s", out)
	}
	runAdminCLI(t, true, "admin", "apply", path)
}

func TestAdminCLIInvalidInputs(t *testing.T) {
	mockFleetCLI(t) // local diagnostics must not contact the coordinator
	path := filepath.Join(t.TempDir(), "bad.json")
	for _, data := range []string{`{"queues":{"x":{"weight":0}}}`, `{"settings":{"typo":1}}`, `{} {}`} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if out := runAdminCLI(t, false, "admin", "validate", "--json", path); !strings.Contains(out, `"valid":false`) {
			t.Fatalf("missing JSON validation error: %s", out)
		}
	}
	runAdminCLI(t, false, "admin", "plan", "--since", "7d", path)
	runAdminCLI(t, false, "admin", "apply", "--remove", "projects/shop")
	runAdminCLI(t, false, "admin", "apply", path)
	runAdminCLI(t, false, "queue", "update", "ci")
}
