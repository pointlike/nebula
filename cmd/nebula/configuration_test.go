package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"nebula/internal/access"
	"nebula/internal/catalog"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/maintenance"
	"nebula/internal/orchestration"
	"nebula/internal/trigger"
)

func TestManagedLaunchConfiguration(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "runs.db")
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	const preview = "/api/admin/config?pipeline=app%2Fjob"
	const saved = "/api/admin/config?run=before"
	const pipeline = "/api/pipelines/app/job"
	var recorded string
	t.Run("launch", func(t *testing.T) {
		base := managedCoordinator(t, path)
		q := coordinatorQuery(t, ctx, base)
		q("root", "/api/publish", fmt.Sprintf(`{"name":"app","pipelines":{"job":{"entry":"job.ts","sources":{"job.ts":%q}}}}`, limitedPipeline), 200)
		q("root", "/api/admin", `{"version":1,"config":{
			"queues":{"ci":{"weight":1}},
			"settings":{"defaultPriority":"low","maxParallelism":6,"maxTimeout":"20s"},
			"projects":{"app":{"defaultQueue":"ci","defaultPriority":"high","allowedQueues":["ci"],"limits":{"maxParallelism":3,"maxTimeout":"10s"}}}
		}}`, 200)
		var cfg catalog.Configuration
		if err := json.Unmarshal([]byte(q("root", preview, "", 200)), &cfg); err != nil {
			t.Fatal(err)
		}
		if cfg.Queue.Effective != "ci" || cfg.Queue.Source != "project default" || cfg.Priority.Effective != "high" || cfg.Jobs.Requested != 1 ||
			cfg.TimeoutMs.Requested != 120000 || cfg.TimeoutMs.Effective != 10000 || cfg.TimeoutMs.Source != "pipeline definition" {
			t.Fatalf("wrong defaults: %+v", cfg)
		}
		q("root", "/api/access", `{"op":"create","name":"service:launcher"}`, 200)
		q("root", "/api/access", `{"op":"grant","subject":"service:launcher","scope":"app/job","role":"runner"}`, 200)
		q("root", "/api/access", `{"op":"boundary","scope":"app/job","runAs":"service:launcher","revision":"`+cfg.Revision+`"}`, 200)
		var token access.Issued
		if err := json.Unmarshal([]byte(q("root", "/api/access", `{"op":"issue","name":"service:launcher","label":"bot","ttl":"1h"}`, 200)), &token); err != nil {
			t.Fatal(err)
		}
		q(token.Secret, preview, "", 404)
		q(token.Secret, pipeline+"/run", `{"jobs":8}`, 403)
		q("root", preview+"&run=before", "", 400)
		q("root", preview+"&jobs=-1", "", 400)
		if got := q("root", preview+"&queue=default", "", 200); !strings.Contains(got, "not allowed") {
			t.Fatal(got)
		}
		q("root", pipeline+"/run", `{"id":"denied","queue":"default"}`, 409)
		q("root", "/api/admin/config?run=denied", "", 404)

		var out bytes.Buffer
		if err := run(ctx, []string{"config", "explain", "app/job", "--server", base, "--jobs", "9", "--timeout", "1m", "--priority", "critical", "--json"}, &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(out.Bytes(), &cfg); err != nil {
			t.Fatal(err)
		}
		if cfg.Blocked != "" || cfg.Jobs.Requested != 9 || cfg.Jobs.Effective != 3 || cfg.Jobs.Source != "launch override" || len(cfg.Jobs.Constraints) != 2 ||
			cfg.TimeoutMs.Requested != 60000 || cfg.TimeoutMs.Effective != 10000 || len(cfg.TimeoutMs.Constraints) != 3 ||
			cfg.Identity.Requested != access.Admin || cfg.Identity.Effective != "service:launcher" || cfg.Identity.Source != "execution boundary" {
			t.Fatalf("wrong preview: %s", out.String())
		}
		q("root", pipeline+"/run", `{"id":"before","input":"<private>","priority":"critical","jobs":9,"timeoutMs":60000}`, 202)
		waitForRun(t, store, "before", "waiting")
		q(token.Secret, saved, "", 404)
		recorded = q("root", saved, "", 200)
		var actual catalog.Configuration
		cfg.Run = "before"
		if err := json.Unmarshal([]byte(recorded), &actual); err != nil || !reflect.DeepEqual(actual, cfg) || strings.Contains(recorded, "private") {
			t.Fatalf("preview and admission disagree: %+v vs %s (%v)", cfg, recorded, err)
		}
		q("root", "/api/admin", `{"version":2,"config":{
			"queues":{"ci":{"weight":1,"archived":true}},
			"projects":{"app":{"limits":{"maxParallelism":1,"maxTimeout":"5s"}}}
		}}`, 200)
	})
	if t.Failed() {
		return
	}
	base := managedCoordinator(t, path)
	q := coordinatorQuery(t, ctx, base)
	var future catalog.Configuration
	if err := json.Unmarshal([]byte(q("root", preview, "", 200)), &future); err != nil {
		t.Fatal(err)
	}
	if future.Version != 3 || future.Queue.Effective != "default" || future.Priority.Effective != "low" || future.TimeoutMs.Effective != 5000 {
		t.Fatalf("future launch missed new settings: %+v", future)
	}
	if got := q("root", saved, "", 200); got != recorded {
		t.Fatalf("historical settings changed after restart: %s", got)
	}
	q("root", "/api/signal", `{"id":"go","run":"before","name":"next","key":"one","data":0}`, 202)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Inspect the second suspension, not just the immutable inspector row:
	// replay must not reapply the new allowlist, defaults or ceilings.
	deadline := time.Now().Add(5 * time.Second)
	for {
		var data []byte
		err := db.QueryRowContext(ctx, `SELECT metadata FROM wakeups WHERE run='before' AND EXISTS (
			SELECT 1 FROM signals WHERE run='before' AND closed=1)`).Scan(&data)
		if err == nil {
			var s orchestration.Snapshot
			if err := json.Unmarshal(data, &s); err != nil || s.Queue != "ci" || s.Priority != "critical" || s.Jobs != 3 || s.Timeout != 10*time.Second {
				t.Fatalf("replay changed settings: %+v %v", s, err)
			}
			break
		}
		if err != sql.ErrNoRows || time.Now().After(deadline) {
			t.Fatalf("missing second wake: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	q("root", "/api/signal", `{"id":"go2","run":"before","name":"next","key":"two","data":0}`, 202)
	waitForRun(t, store, "before", "passed")
	q("root", "/api/rerun", `{"source":"before","mode":"all","dryRun":true}`, 409)
	q("root", "/api/rerun", `{"source":"before","mode":"all","id":"again"}`, 409)
	var out bytes.Buffer
	if err := run(ctx, []string{"config", "explain", "--run", "before", "--server", base}, &out, io.Discard); err != nil || !strings.Contains(out.String(), "service:launcher") || !strings.Contains(out.String(), "project maximum: 10s") {
		t.Fatalf("recorded CLI: %v %s", err, out.String())
	}
	if _, err := maintenance.PruneHistory(ctx, db, maintenance.Policy{Runs: time.Hour}, time.Now().Add(2*time.Hour), true); err != nil {
		t.Fatal(err)
	}
	q("root", saved, "", 404)
}

func TestManagedSubmissionAndChild(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "runs.db")
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	base := managedCoordinator(t, path)
	q := coordinatorQuery(t, ctx, base)
	q("root", "/api/admin", `{"version":1,"config":{
		"queues":{"ci":{"weight":1},"old":{"weight":1,"archived":true}},
		"settings":{"defaultQueue":"ci","defaultPriority":"high","defaultTimeout":"9s","maxParallelism":3,"maxTimeout":"10s"},
		"projects":{"app":{"defaultQueue":"default","allowedQueues":["default","ci"],"limits":{"maxParallelism":2,"maxTimeout":"5s"}}}
	}}`, 200)
	read := func(id string) catalog.Configuration {
		t.Helper()
		var cfg catalog.Configuration
		if err := json.Unmarshal([]byte(q("root", "/api/admin/config?run="+url.QueryEscape(id), "", 200)), &cfg); err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	s := orchestration.Snapshot{Entry: "job.ts", Sources: map[string]string{"job.ts": `import { pipeline } from "@nebula/sdk"; export default pipeline("raw", () => 1)`}, Input: "null", Jobs: 10}
	if _, err := s.Pin(ctx); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id, queue string
		status    int
	}{{"raw", "", 202}, {"denied", "old", 409}} {
		s.Queue = tc.queue
		body, err := json.Marshal(submission{Program: s, ID: tc.id, Detach: true})
		if err != nil {
			t.Fatal(err)
		}
		q("root", "/api/submit", string(body), tc.status)
	}
	waitForRun(t, store, "raw", "passed")
	if cfg := read("raw"); cfg.Queue.Effective != "ci" || cfg.Priority.Effective != "high" || cfg.TimeoutMs.Effective != 9000 || cfg.Jobs.Effective != 3 || cfg.Scope != "" {
		t.Fatalf("wrong raw admission: %+v", cfg)
	}
	// The legacy wire fallback must not override a managed default, nor
	// should an explicit --timeout 30s be mistaken for that fallback.
	entry := filepath.Join(t.TempDir(), "job.ts")
	if err := os.WriteFile(entry, []byte(s.Sources["job.ts"]), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id    string
		flags []string
		want  int64
	}{{"inherited", nil, 9000}, {"explicit", []string{"--timeout", "30s"}, 10000}} {
		args := []string{"run", "--remote", "--id", tc.id, "--server", base, entry}
		if err := run(ctx, append(args, tc.flags...), io.Discard, io.Discard); err != nil {
			t.Fatal(err)
		}
		if cfg := read(tc.id); cfg.TimeoutMs.Effective != tc.want {
			t.Fatalf("%s timeout: %+v", tc.id, cfg.TimeoutMs)
		}
	}
	// A pre-management CLI omitted both selectors unless explicitly set.
	// Resolve them from the pinned definition before checking archival.
	for _, queue := range []string{"default", "old"} {
		s := orchestration.Snapshot{Entry: "job.ts", Sources: map[string]string{"job.ts": fmt.Sprintf(`
			import {pipeline} from "@nebula/sdk"
			export default pipeline("legacy", () => 1, {queue:%q, priority:"low"})
		`, queue)}}
		if _, err := s.Pin(ctx); err != nil {
			t.Fatal(err)
		}
		s.Input, s.Timeout = "null", time.Minute
		body, err := json.Marshal(submission{Program: s, ID: "legacy-" + queue, Detach: true})
		if err != nil {
			t.Fatal(err)
		}
		if queue == "old" {
			q("root", "/api/submit", string(body), 409)
			s.Timeout = 0 // A direct API request cannot bypass archival by omitting the budget.
			body, err = json.Marshal(submission{Program: s, ID: "unbudgeted", Detach: true})
			if err != nil {
				t.Fatal(err)
			}
			q("root", "/api/submit", string(body), 409)
			continue
		}
		q("root", "/api/submit", string(body), 202)
		waitForRun(t, store, "legacy-default", "passed")
		if cfg := read("legacy-default"); cfg.Queue.Effective != "default" || cfg.Priority.Effective != "low" {
			t.Fatalf("lost legacy selectors: %+v", cfg)
		}
	}
	const code = `
		import { pipeline, child } from "@nebula/sdk"
		const task = pipeline("other", () => 1, {queue:"ci",priority:"low",jobs:12})
		const denied = pipeline("denied", () => 2, {queue:"old"})
		export default pipeline("parent", blocked => blocked ? child(denied) : child(task), {jobs:12})
	`
	q("root", "/api/publish", fmt.Sprintf(`{"name":"app","pipelines":{"job":{"entry":"job.ts","sources":{"job.ts":%q}}}}`, code), 200)
	q("root", "/api/pipelines/app/job/run", `{"id":"bad","input":true}`, 202)
	waitForRun(t, store, "bad", "failed")
	q("root", "/api/pipelines/app/job/run", `{"id":"parent","input":false}`, 202)
	waitForRun(t, store, "parent", "passed")
	child := read(engine.ChildID("parent", 2))
	if child.Scope != "app/job" || child.Identity.Source != "parent run" || child.Queue.Effective != "ci" || child.Priority.Effective != "low" || child.Jobs.Effective != 2 || child.TimeoutMs.Effective != 5000 {
		t.Fatalf("wrong child admission: %+v", child)
	}
}

func TestTriggerAndRerunConfiguration(t *testing.T) {
	t.Setenv("HOOK_SECRET", "fixture-hook")
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "runs.db")
	q := coordinatorQuery(t, ctx, managedCoordinator(t, path))
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	const code = `import {pipeline} from "@nebula/sdk"; export default pipeline("job", () => 1, {queue:"default", priority:"low", jobs:9})`
	q("root", "/api/publish", fmt.Sprintf(`{"name":"app","pipelines":{"job":{"entry":"job.ts","sources":{"job.ts":%q}}}}`, code), 200)
	q("root", "/api/admin", `{"version":1,"config":{
		"queues":{"ci":{"weight":1}},
		"settings":{"defaultTimeout":"8s","maxParallelism":5},
		"projects":{"app":{"defaultPriority":"high","limits":{"maxParallelism":4}}}
	}}`, 200)
	read := func(query string) catalog.Configuration {
		t.Helper()
		var cfg catalog.Configuration
		if err := json.Unmarshal([]byte(q("root", "/api/admin/config?"+query, "", 200)), &cfg); err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	cfg := read("pipeline=app/job")
	if cfg.Priority.Effective != "low" || cfg.Priority.Source != "pipeline definition" {
		t.Fatalf("definition did not override project: %+v", cfg)
	}
	q("root", "/api/pipelines/app/job/settings", fmt.Sprintf(`{"version":%d,"current":%q,"state":"active","queue":"ci","priority":"critical"}`, cfg.PipelineVersion, cfg.Revision), 200)

	var hook trigger.Trigger
	if err := json.Unmarshal([]byte(q("root", "/api/triggers", `{"project":"app","name":"update","pipeline":"job","kind":"webhook","authentication":"bearer","secretEnv":"HOOK_SECRET"}`, 200)), &hook); err != nil {
		t.Fatal(err)
	}
	q("fixture-hook", "/hooks/"+hook.ID, `{"event":"build"}`, 202)
	end := time.Now().Add(5 * time.Second)
	var source string
	for source == "" {
		var list []trigger.Delivery
		if err := json.Unmarshal([]byte(q("root", "/api/triggers/"+hook.ID+"/deliveries", "", 200)), &list); err != nil {
			t.Fatal(err)
		}
		if len(list) == 1 && list[0].Run != "" {
			source = list[0].Run
			break
		}
		if time.Now().After(end) {
			t.Fatalf("missing launch: %+v", list)
		}
		time.Sleep(10 * time.Millisecond)
	}
	waitForRun(t, store, source, "passed")
	first := read("run=" + source)
	if first.Identity.Effective != access.Automation || first.Queue.Effective != "ci" || first.Queue.Source != "pipeline settings" ||
		first.Priority.Effective != "critical" || first.Jobs.Effective != 4 || first.TimeoutMs.Effective != 8000 {
		t.Fatalf("unexpected trigger admission: %+v", first)
	}

	q("root", "/api/admin", `{"version":2,"config":{"projects":{"app":{"limits":{"maxParallelism":1,"maxTimeout":"2s"}}}}}`, 200)
	q("root", "/api/rerun", fmt.Sprintf(`{"id":"again","source":%q,"mode":"all"}`, source), 202)
	q("root", "/api/pipelines/app/job/run", fmt.Sprintf(`{"id":"latest","from":%q,"latest":true}`, source), 202)
	for _, id := range []string{"again", "latest"} {
		waitForRun(t, store, id, "passed")
		next := read("run=" + id)
		if next.Identity.Effective != access.Admin || next.Jobs.Source != "recorded run" || next.Jobs.Requested != 4 ||
			next.Jobs.Effective != 1 || next.TimeoutMs.Requested != 8000 || next.TimeoutMs.Effective != 2000 {
			t.Fatalf("%s missed current constraints: %+v", id, next)
		}
	}
	q("root", "/api/admin", `{"version":3,"config":{"projects":{"app":{"allowedQueues":["default"]}}}}`, 200)
	result := q("root", "/api/triggers/"+hook.ID+"/test", `{"payload":{}}`, 200)
	if !strings.Contains(result, "not allowed") || !strings.Contains(result, `"status":"invalid"`) {
		t.Fatal(result)
	}
}
