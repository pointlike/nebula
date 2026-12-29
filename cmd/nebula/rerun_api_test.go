package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nebula/internal/access"
	"nebula/internal/catalog"
	"nebula/internal/cluster"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/maintenance"
	"nebula/internal/orchestration"
)

func TestCoordinatorCatalogRerun(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "runs.db")
	q := coordinatorQuery(t, ctx, managedCoordinator(t, path))
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	publish := func(code string) string {
		t.Helper()
		body := fmt.Sprintf(`{"name":"app","pipelines":{"job":{"entry":"job.ts","sources":{"job.ts":%q}}}}`, code)
		var reply struct{ Revisions map[string]string }
		if err := json.Unmarshal([]byte(q("root", "/api/publish", body, 200)), &reply); err != nil {
			t.Fatal(err)
		}
		return reply.Revisions["job"]
	}
	const pipeline = "/api/pipelines/app/job"
	first := publish(`
		import { pipeline, step } from "@nebula/sdk"
		const log = step("log")
		export default pipeline("job", async p => { await log(p.text); await log("done") }, {priority:"low",queueTimeout:"1m"})
	`)
	// Whitespace and HTML-sensitive characters are part of the untyped
	// input fingerprint. A round trip through json.Marshal would change it.
	q("root", pipeline+"/run", `{"id":"original","input":{ "text" : "<private>" },"jobs":3,"priority":"high"}`, 202)
	waitForRun(t, store, "original", "passed")
	second := publish(catalogEntry)
	q("root", "/api/access", `{"op":"create","name":"service:launcher"}`, 200)
	q("root", "/api/access", `{"op":"grant","subject":"service:launcher","role":"runner","scope":"app/job"}`, 200)
	var login access.Issued
	if err := json.Unmarshal([]byte(q("root", "/api/access", `{"op":"issue","name":"service:launcher","ttl":"1h"}`, 200)), &login); err != nil {
		t.Fatal(err)
	}
	const selected = `{"source":"original","mode":"selected","steps":[3],"id":"again"`
	const dry = selected + `,"dryRun":true}`
	q("", "/api/rerun", dry, 401)
	q(login.Secret, "/api/rerun", dry, 405)
	q(login.Secret, "/api/rerun", selected+`}`, 405)
	q("root", "/api/pipelines/app/other/run", `{"from":"original"}`, 404)
	q("root", "/api/rerun", `{"source":"unknown","mode":"all"}`, 404)
	for _, invalid := range []string{
		`null`, dry + `{}`, `{"source":"original"}`, `{"source":"original","mode":"failed"}`,
		`{"source":"original","mode":"all","root":"forged"}`,
		`{"source":"original","mode":"selected","steps":[1]}`,
		`{"source":"original","mode":"selected","steps":[2.1]}`,
		`{"source":"original","mode":"all","id":"` + engine.ChildID("x", 3) + `"}`,
	} {
		q("root", "/api/rerun", invalid, 400)
	}
	raw := q("root", "/api/rerun", dry, 200)
	var plan engine.RerunPlan
	if json.Unmarshal([]byte(raw), &plan) != nil || plan.Source != "original" || plan.Root != "original" ||
		len(plan.Decisions) != 2 || plan.Decisions[0].Action != "reuse" || plan.Decisions[1].Action != "run" || strings.Contains(raw, "private") {
		t.Fatalf("plan: %s", raw)
	}
	if events, err := store.Load(ctx, "again"); err != nil || len(events) != 0 {
		t.Fatalf("dry run wrote a journal: %v %v", events, err)
	}
	if got := q("root", "/api/rerun", selected+`}`, 202); strings.TrimSpace(got) != `{"id":"again","status":"accepted"}` {
		t.Fatal(got)
	}
	d := waitForRun(t, store, "again", "passed")
	if !d.Rerun.Equal(&plan.Rerun) || len(d.Nodes) != 3 || d.Nodes[1].ReusedFrom != 2 ||
		d.Nodes[1].Attempts != 0 || d.Nodes[2].CompletedAttempts != 1 {
		t.Fatalf("selected execution: %+v", d)
	}
	var params catalog.Parameters
	if err := json.Unmarshal([]byte(q("root", pipeline+"/parameters?run=again", "", 200)), &params); err != nil ||
		params.Revision != first || params.Jobs != 3 || params.Priority != "high" {
		t.Fatalf("launch: %+v %v", params, err)
	}
	q("root", "/api/rerun", selected+`}`, 409)
	q("root", pipeline+"/run", `{"id":"repeat","from":"again"}`, 202)
	d = waitForRun(t, store, "repeat", "passed")
	if !d.Rerun.Equal(&engine.Rerun{Source: "again", Root: "original", Mode: "all"}) || d.Nodes[1].CompletedAttempts != 1 {
		t.Fatalf("run again: %+v", d)
	}
	q("root", "/api/rerun", `{"source":"original","mode":"selected","steps":[3],"only":true,"id":"diag"}`, 202)
	d = waitForRun(t, store, "diag", "passed")
	if d.Rerun == nil || !d.Rerun.Only || len(d.Nodes) != 2 || d.Nodes[1].CompletedAttempts != 1 {
		t.Fatalf("diagnostic: %+v", d)
	}
	q("root", "/api/rerun", `{"source":"diag","mode":"all"}`, 400)
	q("root", pipeline+"/run", `{"from":"diag"}`, 400)
	// A valid bundle is not enough: changing only the stored input must
	// also fail before a dry run or launch can be accepted.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	checkPolicyRows(t, db, 0) // saved launch overrides the authored priority
	params.Input = json.RawMessage(`{"text":"different"}`)
	changed, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE pipeline_runs SET parameters=? WHERE run='repeat'`, changed); err != nil {
		t.Fatal(err)
	}
	q("root", "/api/rerun", `{"source":"repeat","mode":"all","dryRun":true}`, 400)
	q("root", "/api/rerun", `{"source":"repeat","mode":"all"}`, 400)
	settings := `{"state":"%s","version":%d,"current":"` + second + `"}`
	q("root", pipeline+"/settings", fmt.Sprintf(settings, "disabled", 2), 200)
	q("root", "/api/rerun", dry, 409)
	q("root", pipeline+"/settings", fmt.Sprintf(settings, "active", 3), 200)
	// Execution pins apply even to an administrator launching older code.
	q("root", "/api/access", `{"op":"boundary","scope":"app/job","runAs":"service:launcher","revision":"`+second+`"}`, 200)
	q("root", "/api/rerun", dry, 403)
	q("root", "/api/rerun", selected+`}`, 403)
}

func checkPolicyRows(t *testing.T, db *sql.DB, want int) {
	t.Helper()
	var got int
	if err := db.QueryRow(`SELECT count(*) FROM run_policies`).Scan(&got); err != nil || got != want {
		t.Fatalf("retained policies: got %d, want %d: %v", got, want, err)
	}
}

func TestCoordinatorRerunGroupPolicy(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "runs.db")
	q := coordinatorQuery(t, ctx, managedCoordinator(t, path))
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const code = `
		import { pipeline, step } from "@nebula/sdk"
		import { run } from "@nebula/sdk/events"
		const blocked = step("log", {requires:{labels:["offline"]}})
		export default pipeline("job", p => {
			if (run.id === "diag") throw Error("entered original body")
			return p.hold ? blocked(p.group) : step("log")(p.group)
		}, {concurrency:{group: p => run.id === "diag" ? "wrong-group" : p.group}})
	`
	const endpoint = "/api/pipelines/app/job/run"
	q("root", "/api/publish", fmt.Sprintf(`{"name":"app","pipelines":{"job":{"entry":"job.ts","sources":{"job.ts":%q}}}}`, code), 200)
	q("root", endpoint, `{"id":"source","input":{"group":"shared"}}`, 202)
	waitForRun(t, store, "source", "passed")
	q("root", endpoint, `{"id":"hold","input":{"group":"shared","hold":true}}`, 202)
	waitForRun(t, store, "hold", "running")
	q("root", "/api/rerun", `{"id":"diag","source":"source","mode":"selected","steps":[2],"only":true}`, 202)
	waitForQueuedDiagnostic(t, q)
	q("root", "/api/control", `{"action":"cancel","id":"hold"}`, 200)
	waitForRun(t, store, "diag", "passed")

	db, err := maintenance.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	checkPolicyRows(t, db, 2) // the diagnostic has no reusable root policy
	if _, err := maintenance.PruneHistory(ctx, db, maintenance.Policy{Runs: time.Hour}, time.Now().Add(2*time.Hour), true); err != nil {
		t.Fatal(err)
	}
	checkPolicyRows(t, db, 0)
}

func waitForQueuedDiagnostic(t *testing.T, q func(string, string, string, int) string) running {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for {
		body := q("root", "/api/cluster?run=diag", "", 200)
		var active struct{ Runs []running }
		if err := json.Unmarshal([]byte(body), &active); err != nil {
			t.Fatal(err)
		}
		if len(active.Runs) == 1 && active.Runs[0].Group == "shared" && active.Runs[0].Status == "queued" {
			return active.Runs[0]
		}
		if time.Now().After(deadline) {
			t.Fatalf("diagnostic did not queue behind its group: %+v", active.Runs)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestCoordinatorRerunDiagnosticWake(t *testing.T) {
	dir := t.TempDir()
	path, source, config := filepath.Join(dir, "runs.db"), filepath.Join(dir, "input"), filepath.Join(dir, "config.json")
	selected := filepath.Join(source, "selected")
	if err := os.WriteFile(config, []byte(`{"queues":{"build":{"weight":1}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(selected, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NEBULA_TOKEN", "root")
	t.Setenv("NEBULA_RUN_TOKEN", "")
	ctx, stop := context.WithCancel(t.Context())
	log := notices{make(chan string, 32)}
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, []string{"--listen", "127.0.0.1:0", "--db", path, "--allow-read", source, "--artifacts", filepath.Join(dir, "objects"), "--config", config}, log)
	}()
	defer func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	q := coordinatorQuery(t, ctx, log.expect(t, "Nebula coordinator: "))
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s := orchestration.Snapshot{Entry: "job.ts", Sources: map[string]string{"job.ts": `
		import { pipeline, step } from "@nebula/sdk"
		import { run } from "@nebula/sdk/events"
		const capture = step("snapshot", {retry:{attempts:2,delay:"1s"}})
		const blocked = step("log", {requires:{labels:["offline"]}})
		export default pipeline("job", p => run.id === "source" ? capture(p.path) : blocked(p.group), {
			queue:"build", priority:"high", queueTimeout:"10s",
			concurrency:{group: p => p.group, policy:"cancel-previous"}
		})
	`}, Input: `{"group":"shared","path":"selected"}`, Timeout: time.Minute}
	if _, err := s.Pin(ctx); err != nil {
		t.Fatal(err)
	}
	submit := func(id string) {
		t.Helper()
		data, err := json.Marshal(submission{Program: s, ID: id, Detach: true})
		if err != nil {
			t.Fatal(err)
		}
		q("root", "/api/submit", string(data), 202)
	}
	submit("source")
	waitForRun(t, store, "source", "passed")
	if err := os.Remove(selected); err != nil {
		t.Fatal(err)
	}
	q("root", "/api/control", `{"action":"pause","id":"build"}`, 200)
	q("root", "/api/rerun", `{"id":"diag","source":"source","mode":"selected","steps":[2],"only":true}`, 202)
	waitForRun(t, store, "diag", "running")
	q("root", "/api/control", `{"action":"unpause","id":"build"}`, 200)
	waitForRun(t, store, "diag", "waiting")
	// A continuation must wait rather than superseding a newer group owner.
	submit("hold")
	waitForRun(t, store, "hold", "running")
	if err := os.Mkdir(selected, 0700); err != nil {
		t.Fatal(err)
	}
	if r := waitForQueuedDiagnostic(t, q); r.Queue != "build" || r.Priority != "high" {
		t.Fatalf("wake lost raw root defaults: %+v", r)
	}
	q("root", "/api/control", `{"action":"cancel","id":"hold"}`, 200)
	if d := waitForRun(t, store, "diag", "passed"); len(d.Nodes) != 2 || d.Nodes[1].CompletedAttempts != 2 {
		t.Fatalf("diagnostic retry: %+v", d)
	}
}

func TestCoordinatorRawRerun(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "runs.db")
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s := orchestration.Snapshot{Entry: "job.ts", Sources: map[string]string{"job.ts": `
		import { pipeline, step } from "@nebula/sdk"
		import { run } from "@nebula/sdk/events"
		const log = step("log")
		export default pipeline("job", async p => {
			await log("starting")
			return log(run.id === "broken" ? {} : p.text)
		})
	`}, Input: ` { "text" : "private input" } `, Jobs: 1, Timeout: time.Minute}
	if _, err := s.Pin(ctx); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(submission{Program: s, ID: "broken", Detach: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Run("submit", func(t *testing.T) {
		q := coordinatorQuery(t, ctx, managedCoordinator(t, path))
		q("root", "/api/submit", strings.Replace(string(b), `"program":{`, `"program":{"allowRead":".",`, 1), 400)
		q("root", "/api/submit", strings.Replace(string(b), `"program":{`, `"program":{"rerun":{"source":"forged"},`, 1), 400)
		q("root", "/api/submit", string(b), 202)
		waitForRun(t, store, "broken", "failed")
		if got := q("root", "/api/run?id=broken", "", 200); strings.Contains(got, "private input") || strings.Contains(got, "import {") {
			t.Fatalf("snapshot leaked: %s", got)
		}
	})
	q := coordinatorQuery(t, ctx, managedCoordinator(t, path))
	const req = `{"source":"broken","mode":"failed"}`
	var accepted struct{ ID, Status string }
	if err := json.Unmarshal([]byte(q("root", "/api/rerun", req, 202)), &accepted); err != nil ||
		accepted.Status != "accepted" || !strings.HasPrefix(accepted.ID, "run-") {
		t.Fatalf("acceptance: %+v %v", accepted, err)
	}
	d := waitForRun(t, store, accepted.ID, "passed")
	if !d.Rerun.Equal(&engine.Rerun{Source: "broken", Root: "broken", Mode: "failed", Steps: []engine.ID{3}}) ||
		len(d.Nodes) != 3 || d.Nodes[1].ReusedFrom != 2 || d.Nodes[2].CompletedAttempts != 1 {
		t.Fatalf("remote retry: %+v", d)
	}
	events, err := store.Load(ctx, accepted.ID)
	var saved orchestration.Snapshot
	if err != nil || len(events) == 0 || json.Unmarshal(events[0].ResumeData, &saved) != nil ||
		saved.Input != s.Input || saved.Digest != s.Digest || saved.Jobs != s.Jobs || saved.Timeout != s.Timeout {
		t.Fatalf("lost raw snapshot: %+v %v", saved, err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	checkPolicyRows(t, db, 0) // no authored policy
	if _, err := db.Exec(`UPDATE checkpoints SET value=X'00' WHERE run='broken' AND seq=1`); err != nil {
		t.Fatal(err)
	}
	q("root", "/api/rerun", req, 400)
}

func TestCoordinatorRerunRecoveryAndWake(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "runs.db")
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s := orchestration.Snapshot{Entry: "job.ts", Sources: map[string]string{"job.ts": `
		import { pipeline, step, child } from "@nebula/sdk"
		import { signal } from "@nebula/sdk/events"
		const gate = signal("gate", x => x)
		const log = step("log")
		const nested = pipeline("nested", text => log(text))
		export default pipeline("job", async p => {
			await log(p)
			await gate({key:"x", timeout:"1h"})
			await log("approved")
			return child(nested, p)
		})
	`}, Input: `"input"`, Timeout: time.Minute}
	if _, err := s.Pin(ctx); err != nil {
		t.Fatal(err)
	}
	var plan engine.RerunPlan
	t.Run("source", func(t *testing.T) {
		q := coordinatorQuery(t, ctx, managedCoordinator(t, path))
		b, err := json.Marshal(submission{Program: s, ID: "source", Detach: true})
		if err != nil {
			t.Fatal(err)
		}
		q("root", "/api/submit", string(b), 202)
		waitForRun(t, store, "source", "waiting")
		q("root", "/api/rerun", `{"source":"source","mode":"all"}`, 400)
		q("root", "/api/signal", `{"id":"go","run":"source","name":"gate","key":"x","data":0}`, 202)
		waitForRun(t, store, "source", "passed")
		q("root", "/api/rerun", `{"source":"`+engine.ChildID("source", 5)+`","mode":"all"}`, 400)
		raw := q("root", "/api/rerun", `{"source":"source","mode":"selected","steps":[4],"dryRun":true}`, 200)
		if err := json.Unmarshal([]byte(raw), &plan); err != nil {
			t.Fatal(err)
		}
	})
	// Simulate a crash after the inbox transaction but before Started.
	ledger, err := cluster.OpenLedger(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(inboxProgram{Snapshot: s, Rerun: &plan.Rerun})
	if err != nil {
		t.Fatal(err)
	}
	who := access.Run{Actor: access.Admin, RunAs: access.Admin, Origin: "submission"}
	err = ledger.SubmitAs(ctx, "again", "cluster-v1:", data, "", nil, who, &plan.Rerun)
	if closeErr := ledger.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	t.Run("restart before start", func(t *testing.T) {
		managedCoordinator(t, path)
		waitForRun(t, store, "again", "waiting")
	})
	q := coordinatorQuery(t, ctx, managedCoordinator(t, path))
	q("root", "/api/signal", `{"id":"go","run":"again","name":"gate","key":"x","data":0}`, 202)
	d := waitForRun(t, store, "again", "passed")
	if !d.Rerun.Equal(&plan.Rerun) || len(d.Nodes) != 5 || d.Nodes[1].ReusedFrom != 2 ||
		d.Nodes[3].CompletedAttempts != 1 || d.Nodes[4].ChildID != engine.ChildID("again", 5) {
		t.Fatalf("recovered execution: %+v", d)
	}
	if child := waitForRun(t, store, d.Nodes[4].ChildID, "passed"); child.Rerun != nil || child.Nodes[1].CompletedAttempts != 1 {
		t.Fatalf("child inherited rerun: %+v", child)
	}
}
