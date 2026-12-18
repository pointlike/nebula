package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"nebula/internal/access"
	"nebula/internal/binding"
	"nebula/internal/engine"
	"nebula/internal/environment"
	"nebula/internal/history"
	"nebula/internal/runs"
	"nebula/internal/scheduler"
)

func TestExplainRun(t *testing.T) {
	t.Setenv("NEBULA_TOKEN", "root")
	t.Setenv("NEBULA_RUN_TOKEN", "")
	t.Setenv("NEBULA_AGENT_TOKEN", "agent-secret")
	t.Setenv("NEBULA_CONFIG_DIR", t.TempDir())
	bundle, config, _, _ := credentialFixture(t)
	bad, _ := echoExtension(t)
	extensionFile(t, bad, "echo.sh", "cat >/dev/null\necho private-log >&2\necho not-json\n")
	entry := extensionFile(t, t.TempDir(), "job.ts", `
		import { pipeline, all, secret, step } from "@nebula/sdk"
		import { exec } from "@nebula/sdk/build"
		export default pipeline("demo", input => {
			if (input.fail) return step("sha256")(step("test.echo")(input.text))
			return all([
				step("test.echo", {secretFiles:{PRIVATE_FILE:secret("publish")}})(input.text),
				step("test.use")(input.text),
				exec("link", {argv:["private-argv"], requires:{labels:["hidden-label"]}}),
				step("log", {resources:{cpu:853}})(input.text),
			])
		})
	`)
	db := filepath.Join(t.TempDir(), "runs.db")
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	start := func(args ...string) notices {
		n := notices{make(chan string, 64)}
		wg.Go(func() {
			if err := run(ctx, args, io.Discard, n); err != nil && ctx.Err() == nil {
				t.Errorf("%s: %v", args[0], err)
			}
		})
		return n
	}
	base := start("serve", "--db", db, "--listen", "127.0.0.1:0", "--no-local-exec",
		"--extension", bundle, "--extension", bad, "--bindings", config, "--allow-exec", "--artifacts", t.TempDir(),
		"--cpu", "1").expect(t, "Nebula coordinator: ")
	start("agent", "--connect", base, "--name", "hidden-agent", "--allow-exec", "--extension", bad,
		"--dir", t.TempDir(), "--cpu", "1").expect(t, "Agent hidden-agent connected")
	query := coordinatorQuery(t, ctx, base)
	for _, project := range []string{"team", "private-project"} {
		if err := run(ctx, []string{"publish", "--server", base, "--project", project, "--name", "demo", entry}, io.Discard, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	admin := func(body string) string { return query("root", "/api/access", body, 200) }
	admin(`{"op":"create","name":"service:client"}`)
	admin(`{"op":"grant","subject":"service:client","role":"viewer","scope":"team/demo"}`)
	var viewer access.Issued
	if err := json.Unmarshal([]byte(admin(`{"op":"issue","name":"service:client","label":"bot","ttl":"1h"}`)), &viewer); err != nil {
		t.Fatal(err)
	}

	const launch = "/api/pipelines/team/demo/run"
	query("root", "/api/pipelines/private-project/demo/run", `{"id":"other-run","input":{"fail":true,"text":"private-text"}}`, 202)
	query("root", launch, `{"id":"stuck","previews":true,"input":{"text":"private-input"}}`, 202)
	query(viewer.Secret, "/api/explain?run=other-run", "", 404)
	query(viewer.Secret, "/api/explain", "", 404)
	query("root", "/api/explain?run=unknown", "", 404)

	var report runExplanation
	for {
		data := query("root", "/api/explain?run=stuck", "", 200)
		if err := json.Unmarshal([]byte(data), &report); err != nil {
			t.Fatal(err)
		}
		if len(report.Work) == 4 || report.Status == "failed" {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("no placement report: %s", data)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if len(report.Work) != 4 {
		t.Fatalf("placement: %+v", report)
	}
	for i, want := range []struct{ name, code, hint string }{
		{"test.echo", "binding_unavailable", "nebula resource inspect publish"},
		{"test.use", "extension_unavailable", "nebula extension inspect test.use"},
		{"link", "missing_label", "hidden-label"},
		{"log", "agent_capacity", "853000 millicores"},
	} {
		item := report.Work[i]
		if item.Name != want.name || item.Invocation <= 0 || item.State != "queued" || item.Code != want.code || !strings.Contains(item.Hint, want.hint) {
			t.Fatalf("work %d: %+v", i, item)
		}
	}
	t.Run("cluster views", func(t *testing.T) {
		checkClusterViews(t, coordinatorQuery(t, ctx, base), viewer.Secret, report.Work[2].Invocation)
	})
	var pretty bytes.Buffer
	if err := run(ctx, []string{"explain", "--server", base, "stuck"}, &pretty, io.Discard); err != nil || !json.Valid(pretty.Bytes()) || strings.Contains(pretty.String(), "private-") {
		t.Fatalf("default CLI: %v %s", err, pretty.String())
	}
	checkScoped := func(id string) runExplanation {
		t.Helper()
		data := query(viewer.Secret, "/api/explain?run="+id, "", 200)
		if legacy := query(viewer.Secret, "/api/cluster?run="+id, "", 200); legacy != data {
			t.Fatalf("inconsistent restricted endpoints: %s vs %s", data, legacy)
		}
		for _, hidden := range []string{"hidden-", "private-", "other-run", "publish", "PRIVATE_FILE", "registry-token", "853000", "millicores", "agent-secret", "not-json"} {
			if strings.Contains(data, hidden) {
				t.Fatalf("exposed %q in %s", hidden, data)
			}
		}
		var r runExplanation
		if err := json.Unmarshal([]byte(data), &r); err != nil || r.Run != id {
			t.Fatalf("explain: %v %s", err, data)
		}
		return r
	}
	if r := checkScoped("stuck"); r.Phase != "queued" || r.Code != "queued" || r.Queued != 4 || r.Executing != 0 ||
		len(r.Work) != 4 || r.Work[0].Code != "binding_unavailable" || r.Work[0].Hint == "" {
		t.Fatalf("scoped placement: %+v", r)
	}
	data := query(viewer.Secret, "/api/runs?phase=queued", "", 200)
	var page runs.Page
	if err := json.Unmarshal([]byte(data), &page); err != nil || len(page.Runs) != 1 ||
		page.Runs[0].ID != "stuck" || page.Runs[0].Queued != 4 || page.Runs[0].Executing != 0 ||
		strings.Contains(data, "hidden-") || strings.Contains(data, "private-") {
		t.Fatalf("scoped queue: %s %v", data, err)
	}
	query("root", "/api/control", `{"action":"cancel","id":"stuck"}`, 200)
	query("root", launch, `{"id":"broken","previews":true,"input":{"fail":true,"text":"private-input"}}`, 202)
	store, err := history.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	waitForRun(t, store, "broken", "failed")
	r := checkScoped("broken")
	if r.Status != "failed" || r.Code != "invalid-result" || r.Failed != 1 || r.Blocked != 1 || len(r.Work) != 2 ||
		r.Work[0].Name != "test.echo" || r.Work[1].Name != "sha256" || r.Work[1].Code != "blocked_dependency" ||
		r.Work[1].Dependency != r.Work[0].Invocation || !strings.Contains(r.Hint, "Side effects") {
		t.Fatalf("failure report: %+v", r)
	}
	var out bytes.Buffer
	if err := run(ctx, []string{"explain", "broken", "--json", "--server", base}, &out, io.Discard); err != nil || !json.Valid(out.Bytes()) || !strings.Contains(out.String(), `"code":"invalid-result"`) {
		t.Fatalf("JSON CLI: %v %s", err, out.String())
	}
}

func TestExplainEnvironment(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	for _, a := range []scheduler.Agent{
		{ID: "a", Handlers: []string{"log"}},
		{ID: "b", OS: "linux", Arch: "amd64", Handlers: []string{"exec"}, Container: true},
	} {
		if err := s.Register(a); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Begin("job", scheduler.Policy{}); err != nil {
		t.Fatal(err)
	}
	session, err := s.Open(t.Context(), "job", 1)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	opt := scheduler.Options{Environment: &environment.Spec{Name: "tools", Image: "tools:latest", Network: "bridge",
		Pin: &environment.Pin{Version: 1, Executor: "container", OS: "linux", Arch: "amd64", Network: "bridge",
			Image: "docker.io/library/tools@sha256:" + strings.Repeat("a", 64)}}}
	if err := session.Submit([]scheduler.Request{{Invocation: 1, Handler: "exec", Options: opt}}); err != nil {
		t.Fatal(err)
	}
	snap := s.Inspect("job", 1)
	result := explainPlacement(&snap.Waiting[0], snap.Agents, false)
	if result.Code != "environment" || !strings.Contains(result.Hint, "--allow-container-network") {
		t.Fatalf("missed matching agent's network constraint: %+v", result)
	}
}

func TestExplainWideRun(t *testing.T) {
	// Active leases aren't included in Inspect's ready limit. The combined
	// response must still be bounded and redact both kinds of agent ID.
	snap := scheduler.Snapshot{Total: 1, Waiting: []scheduler.Work{{
		Run: "job", Invocation: 1, State: "queued", Reason: "collecting capacity on hidden-agent",
	}}}
	d := runs.Detail{Trace: engine.Trace{Status: "running", Nodes: make([]engine.Node, explainLimit+1)}}
	d.Nodes[0].Name = strings.Repeat("x", 2048) + "hidden-suffix"
	for i := 1; i < len(d.Nodes); i++ {
		d.Nodes[i].Name = "compile"
		snap.Active = append(snap.Active, scheduler.Work{Run: "job", Invocation: i + 1, State: "running", Agent: "hidden-agent"})
	}
	viewer := access.Principal{Policy: &access.Policy{}}
	r := (&coordinator{}).explainRun(viewer, "job", d, snap)
	data, err := json.Marshal(r)
	if err != nil || !r.Truncated || len(r.Work) != explainLimit || r.Work[0].Reason != "collecting capacity" || bytes.Contains(data, []byte("hidden")) {
		t.Fatalf("unbounded or unsafe explanation: %v %d items, truncated=%t", err, len(r.Work), r.Truncated)
	}
}

func TestExplainSplitBindings(t *testing.T) {
	w := scheduler.Work{State: "queued", Reason: "binding unavailable",
		Options: scheduler.Options{Bindings: []binding.Request{{Name: "token"}, {Name: "store", Type: "bucket/v1"}}},
		Blocked: map[string]string{"a": "binding unavailable", "b": "binding unavailable", "c": "agent access denied"}}
	agents := []scheduler.AgentState{
		{Agent: scheduler.Agent{ID: "a", Bindings: []binding.Capability{{Name: "store", Type: "bucket/v1"}}}},
		{Agent: scheduler.Agent{ID: "b", Bindings: []binding.Capability{{Name: "token"}}}},
	}
	if hint := explainPlacement(&w, agents, true).Hint; !strings.Contains(hint, "split across agents") {
		t.Fatalf("misreported missing binding: %s", hint)
	}
	agents[0].ID = "c"
	if hint := explainPlacement(&w, agents, true).Hint; !strings.Contains(hint, "nebula resource inspect store") {
		t.Fatalf("counted an ineligible agent: %s", hint)
	}
}
