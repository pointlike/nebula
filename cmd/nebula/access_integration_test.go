package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"nebula/internal/access"
	"nebula/internal/artifact"
	"nebula/internal/cluster"
	"nebula/internal/history"
	"nebula/internal/maintenance"
	"nebula/internal/runs"
	"nebula/internal/trigger"
)

func waitForRun(t *testing.T, store *history.Store, id, status string) runs.Detail {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for {
		d, err := (runs.Service{Store: store}).Inspect(t.Context(), id, false)
		if err == nil && d.Status == status && len(d.Nodes) > 0 {
			return d
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: expected %s: %+v %v", id, status, d, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestDelegatedExecutionAndRevocation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "runs.db")
	config := filepath.Join(dir, "config.json")
	t.Setenv("NEBULA_TOKEN", "root")
	t.Setenv("NEBULA_RUN_TOKEN", "")
	t.Setenv("NEBULA_AGENT_TOKEN", "worker-secret")
	t.Setenv("SPARE_TOKEN", "spare-secret")
	write := func(file, body string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("OFF_TOKEN", "old-secret")
	write(config, `{"agents":{
		"worker":{"pool":"prod","tokenEnv":"NEBULA_AGENT_TOKEN"},
		"spare":{"pool":"prod","tokenEnv":"SPARE_TOKEN"},
		"off":{"pool":"prod","tokenEnv":"OFF_TOKEN","disabled":true}
	}}`)
	entry := filepath.Join(dir, "main.ts")
	write(entry, catalogEntry)
	ctx, stop := context.WithTimeout(t.Context(), 40*time.Second)
	var wg sync.WaitGroup
	defer func() { stop(); wg.Wait() }()
	start := func(args ...string) notices {
		log := notices{make(chan string, 128)}
		wg.Go(func() {
			if err := run(ctx, args, io.Discard, log); err != nil && ctx.Err() == nil {
				t.Error(err)
			}
		})
		return log
	}
	server := start("serve", "--db", path, "--listen", "127.0.0.1:0", "--config", config)
	base := server.expect(t, "Nebula coordinator: ")
	query := coordinatorQuery(t, ctx, base)
	for id, secret := range map[string]string{"off": "old-secret", "spare": "worker-secret", "worker": "root"} {
		req, err := http.NewRequestWithContext(ctx, "GET", base+"/api/agent", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Nebula-Agent", id)
		req.Header.Set("Authorization", "Bearer "+secret)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 401 {
			t.Fatalf("invalid credential for %q reached WebSocket handshake: %v", id, res.Status)
		}
	}
	admin := func(body string) string {
		t.Helper()
		return query("root", "/api/access", body, 200)
	}
	publish := func(project string) string {
		t.Helper()
		var out strings.Builder
		if err := run(ctx, []string{"publish", "--server", base, "--project", project, "--name", "build", entry}, &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		var resp struct{ Revisions map[string]string }
		if err := json.Unmarshal([]byte(out.String()), &resp); err != nil {
			t.Fatal(err)
		}
		return resp.Revisions["build"]
	}
	rev := publish("releases")
	publish("private")
	admin(`{"op":"create","name":"service:launcher"}`)
	admin(`{"op":"create","name":"service:deploy"}`)
	admin(`{"op":"team","name":"team:release"}`)
	admin(`{"op":"add","name":"service:launcher","team":"team:release"}`)
	admin(`{"op":"grant","subject":"team:release","role":"runner","scope":"releases/build"}`)
	admin(`{"op":"grant","subject":"service:deploy","role":"use","scope":"pool:prod"}`)
	admin(`{"op":"boundary","scope":"releases","pools":["prod"]}`)
	bind := func(digest string) string {
		return fmt.Sprintf(`{"op":"boundary","scope":"releases/build","agents":["worker","off"],"runAs":"service:deploy","revision":%q}`, digest)
	}
	query("root", "/api/access", bind(strings.Repeat("0", 64)), 400)
	admin(bind(rev))
	var login access.Issued
	if err := json.Unmarshal([]byte(admin(`{"op":"issue","name":"service:launcher","label":"bot","ttl":"1h"}`)), &login); err != nil {
		t.Fatal(err)
	}
	key := login.Secret
	const target = "/api/pipelines/releases/build"
	query(key, "/api/access", "", 404)
	const check = "/api/access/effective?name=service:launcher&scope=releases/build"
	query(key, check, "", 404)
	if data := query("root", check, "", 200); !strings.Contains(data, `"agents":["worker"]`) ||
		!strings.Contains(data, `"agentPools":{"worker":"prod"}`) || !strings.Contains(data, `"limits":[{"scope":"releases"`) ||
		!strings.Contains(data, `"delegatedGrants":[{"subject":"service:deploy","role":"use","scope":"pool:prod"}`) ||
		!strings.Contains(data, `"runAs":"service:deploy"`) || !strings.Contains(data, "team:release") {
		t.Fatal(data)
	}
	query(key, "/api/access", `{"op":"grant","subject":"service:launcher","role":"admin","scope":"*"}`, 403)
	query(key, "/api/submit", `{}`, 405)
	query(key, "/api/pipelines/private/build/run", `{}`, 404)
	query(key, target+"/run", `{"priority":"critical"}`, 403)
	if list := query(key, "/api/pipelines", "", 200); !strings.Contains(list, "releases") || strings.Contains(list, "private") {
		t.Fatal(list)
	}
	if agents := query(key, "/api/agents", "", 200); strings.Contains(agents, "worker") {
		t.Fatal(agents)
	}
	launch := func() string {
		t.Helper()
		var res struct{ ID string }
		if err := json.Unmarshal([]byte(query(key, target+"/run", `{}`, 202)), &res); err != nil || res.ID == "" {
			t.Fatal(err)
		}
		return res.ID
	}
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	wait := func(id, status string) runs.Detail {
		t.Helper()
		return waitForRun(t, store, id, status)
	}
	// An eligible but disconnected agent queues. Removing the pool grant
	// must wake the run and must not substitute the embedded agent.
	queued := launch()
	wait(queued, "running")
	admin(`{"op":"revoke","subject":"service:deploy","role":"use","scope":"pool:prod"}`)
	if d := wait(queued, "failed"); !strings.Contains(d.Error, "agent access denied") {
		t.Fatal(d.Error)
	}
	for _, path := range []string{"/api/run?id=", "/api/cluster?run="} {
		if got := query(key, path+queued, "", 200); !strings.Contains(got, "agent access denied") || strings.Contains(got, "worker") {
			t.Fatal(got)
		}
	}
	admin(`{"op":"grant","subject":"service:deploy","role":"use","scope":"agent:worker"}`)
	worker := start("agent", "--connect", base, "--name", "worker", "--dir", filepath.Join(dir, "agent"))
	worker.expect(t, "Agent worker connected")
	id := launch()
	d := wait(id, "passed")
	if d.Nodes[len(d.Nodes)-1].Agent != "worker" {
		t.Fatal(d.Nodes)
	}
	detail := query(key, "/api/run?id="+id, "", 200)
	for _, s := range []string{`"actor":"service:launcher"`, `"runAs":"service:deploy"`, `"canReadLogs":false`} {
		if !strings.Contains(detail, s) {
			t.Fatalf("missing %s: %s", s, detail)
		}
	}
	query("root", "/api/pipelines/private/build/run", `{"id":"other"}`, 202)
	wait("other", "passed")
	query(key, "/api/run?id=other", "", 404)
	if page := query(key, "/api/runs?limit=1", "", 200); !strings.Contains(page, id) || strings.Contains(page, "other") {
		t.Fatal(page)
	}
	if home := query(key, "/api/overview", "", 200); !strings.Contains(home, id) ||
		strings.Contains(home, "other") || strings.Contains(home, `"fleet"`) {
		t.Fatalf("scoped overview: %s", home)
	}
	var activity struct{ Series []history.OutcomeBucket }
	series := query(key, "/api/overview/activity?hours=6", "", 200)
	if err := json.Unmarshal([]byte(series), &activity); err != nil || len(activity.Series) != 12 ||
		activity.Series[11] != (history.OutcomeBucket{Passed: 1, Failed: 1}) {
		t.Fatalf("scoped activity: %s (%v)", series, err)
	}
	query(key, "/api/signal", `{"id":"m","run":"other","name":"x","key":"k","data":0}`, 403)
	query(key, "/api/control", `{"action":"drain","id":"worker"}`, 403)
	admin(`{"op":"grant","subject":"team:release","role":"manage","scope":"agent:worker"}`)
	query(key, "/api/control", `{"action":"drain","id":"worker"}`, 200)
	if data := query(key, "/api/agents", "", 200); !strings.Contains(data, `"canUse":false`) || strings.Contains(data, "spare") {
		t.Fatal(data)
	}
	write(entry, strings.Replace(catalogEntry, "hello", "changed", 1))
	publish("releases")
	query(key, target+"/run", `{}`, 403)
	if data := query("root", check, "", 200); !strings.Contains(data, `"agents":[]`) || !strings.Contains(data, "revision differs") {
		t.Fatal(data)
	}
	admin(`{"op":"disable","name":"service:deploy"}`)
	admin(`{"op":"remove","team":"team:release","name":"service:launcher"}`)
	query(key, "/api/run?id="+id, "", 404)
	admin(`{"op":"revoke-token","id":"` + login.Token.ID + `"}`)
	query(key, "/api/me", "", 401)
	var events []access.Event
	data := query("root", "/api/audit?q=launcher", "", 200)
	if strings.Contains(data, key) || json.Unmarshal([]byte(data), &events) != nil {
		t.Fatal(data)
	}
	var accepted, denied, drained int
	for _, e := range events {
		if e.Actor != "service:launcher" {
			continue
		}
		switch {
		case e.Action == "launch" && strings.Contains(e.Target, id) && e.Result == "accepted":
			accepted++
		case e.Target == target+"/run" && e.Result == "403":
			denied++
		case e.Action == "drain" && e.Target == "worker" && e.Result == "ok":
			drained++
		}
	}
	if accepted != 1 || denied != 2 || drained != 1 {
		t.Fatal(events)
	}
	for _, invalid := range []string{"before=0", "before=-1", "from=yesterday", "to=0", "from=3&to=3"} {
		query("root", "/api/audit?"+invalid, "", 400)
	}
	data = query("root", "/api/audit?from=0&actor=LAUNCHER&action=launch&target="+id+"&result=accepted", "", 200)
	if json.Unmarshal([]byte(data), &events) != nil || len(events) != 1 || events[0].Actor != "service:launcher" {
		t.Fatal(data)
	}
}

func TestAgentCredentialsMustBeDistinct(t *testing.T) {
	t.Setenv("NEBULA_TOKEN", "bootstrap")
	t.Setenv("NEBULA_RUN_TOKEN", "runner")
	t.Setenv("WORKER_A", "a")
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"agents":{
		"a":{"pool":"general","tokenEnv":"WORKER_A"},
		"b":{"pool":"production","tokenEnv":"WORKER_B"}
	}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"", "a", "bootstrap", "runner"} {
		t.Setenv("WORKER_B", invalid)
		if _, err := config(path); err == nil {
			t.Fatal("accepted missing or reused enrollment secret")
		}
	}
}

func TestGroupSupersessionChecksAllVictims(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "runs.db")
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ledger, err := cluster.OpenLedger(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	c := coordinator{tokenAuth: true, ledger: ledger}
	const caller = "service:ci"
	edit := func(change access.Change) {
		t.Helper()
		if _, err := ledger.Access.Apply(ctx, ledger.Access.System(access.Admin), change); err != nil {
			t.Fatal(err)
		}
	}
	edit(access.Change{Op: "create", Name: caller})
	edit(access.Change{Op: "grant", Subject: caller, Role: "runner", Scope: "one"})
	who := access.Run{Actor: caller, RunAs: caller, Scope: "one/tests"}
	var canceled []string
	var queue []*running
	for _, scope := range []string{"private/jobs", "one/tests", "two/build"} {
		queue = append(queue, &running{who: access.Run{Scope: scope}, cancel: func() { canceled = append(canceled, scope) }})
	}
	checkDenied := func(active bool) {
		t.Helper()
		if err := c.supersede(who, queue, active); !errors.Is(err, access.ErrDenied) || len(canceled) != 0 || queue[1].Status != "" {
			t.Fatalf("partial supersession: %v, %v", err, canceled)
		}
	}
	checkDenied(false)
	edit(access.Change{Op: "grant", Subject: caller, Role: "operator", Scope: "two"})
	checkDenied(true)
	if err := c.supersede(who, queue, false); err != nil || strings.Join(canceled, ",") != "one/tests,two/build" {
		t.Fatalf("latest: %v, %v", err, canceled)
	}
	canceled = nil
	edit(access.Change{Op: "grant", Subject: caller, Role: "operator", Scope: "private/jobs"})
	if err := c.supersede(who, queue[:1], true); err != nil || strings.Join(canceled, ",") != "private/jobs" {
		t.Fatalf("cancel-previous: %v, %v", err, canceled)
	}
}

func TestAccessAcrossSignalWakeAndRestart(t *testing.T) {
	t.Setenv("NEBULA_TOKEN", "root")
	t.Setenv("NEBULA_RUN_TOKEN", "shared")
	dir, src := t.TempDir(), t.TempDir()
	path := filepath.Join(dir, "runs.db")
	if err := os.WriteFile(filepath.Join(src, "note"), []byte("published file"), 0600); err != nil {
		t.Fatal(err)
	}
	const code = `import {pipeline,step} from "@nebula/sdk"
	import {snapshot} from "@nebula/sdk/build"
	import {signal} from "@nebula/sdk/events"
	const done=signal("done",v=>v)
	export default pipeline("release", async()=>{
		await snapshot(".")
		await done({key:"v1",timeout:"1d"})
		await step("log")("after signal")
	})`
	entry := filepath.Join(dir, "main.ts")
	if err := os.WriteFile(entry, []byte(code), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	objects := filepath.Join(dir, "artifacts")
	args := func() []string {
		return []string{"--listen", "127.0.0.1:0", "--db", path, "--allow-read", src, "--artifacts", objects}
	}
	start := func() (string, func()) {
		child, stop := context.WithCancel(ctx)
		log := notices{make(chan string, 64)}
		var wg sync.WaitGroup
		wg.Go(func() {
			if err := serve(child, args(), log); err != nil && child.Err() == nil {
				t.Error(err)
			}
		})
		close := func() { stop(); wg.Wait() }
		t.Cleanup(close)
		return log.expect(t, "Nebula coordinator: "), close
	}
	base, stop := start()
	var out strings.Builder
	if err := run(ctx, []string{"publish", "--server", base, "--project", "app", "--name", "release", entry}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	var published struct{ Revisions map[string]string }
	if err := json.Unmarshal([]byte(out.String()), &published); err != nil {
		t.Fatal(err)
	}
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	query := coordinatorQuery(t, ctx, base)
	admin := func(body string) string { return query("root", "/api/access", body, 200) }
	admin(`{"op":"create","name":"service:client"}`)
	admin(`{"op":"grant","subject":"service:client","role":"runner","scope":"app"}`)
	admin(`{"op":"grant","subject":"service:client","role":"use","scope":"agent:local"}`)
	var login access.Issued
	if err := json.Unmarshal([]byte(admin(`{"op":"issue","name":"service:client","ttl":"1h"}`)), &login); err != nil {
		t.Fatal(err)
	}
	const api = "/api/pipelines/app/release"
	setShared := func(version int, allow bool) {
		query("root", api+"/settings", fmt.Sprintf(`{"version":%d,"allowRun":%t,"state":"active","current":%q}`,
			version, allow, published.Revisions["release"]), 200)
	}
	setShared(1, true)
	launch := func(key string) string {
		var res struct{ ID string }
		if err := json.Unmarshal([]byte(query(key, api+"/run", `{}`, 202)), &res); err != nil {
			t.Fatal(err)
		}
		waitForRun(t, store, res.ID, "waiting")
		return res.ID
	}
	id, shared := launch(login.Secret), launch("shared")
	files := "/api/run-artifact?id=" + id
	query(login.Secret, files, "", 404)
	query(login.Secret, "/api/logs?id="+id, "", 403)
	admin(`{"op":"grant","subject":"service:client","role":"artifacts","scope":"app/release"}`)
	var refs []artifact.Ref
	if err := json.Unmarshal([]byte(query(login.Secret, files, "", 200)), &refs); err != nil || len(refs) != 1 {
		t.Fatal(refs, err)
	}
	if data := query(login.Secret, "/api/run?id="+id, "", 200); strings.Contains(data, refs[0].Digest) || !strings.Contains(data, `"canReadPreviews":false`) {
		t.Fatal(data)
	}
	if !strings.Contains(query(login.Secret, files+"&digest="+refs[0].Digest, "", 200), "published file") {
		t.Fatal("artifact-only download failed")
	}
	admin(`{"op":"revoke","subject":"service:client","role":"use","scope":"agent:local"}`)
	admin(`{"op":"grant","subject":"service:client","role":"signal","scope":"app/release"}`)
	backup := filepath.Join(dir, "snapshot")
	if err := maintenance.Backup(ctx, path, objects, backup); err != nil {
		t.Fatal(err)
	}
	stop()
	path = filepath.Join(dir, "restored.db")
	// Keep the same artifact path: it is part of the execution profile.
	if err := os.Rename(objects, objects+".old"); err != nil {
		t.Fatal(err)
	}
	if err := maintenance.Restore(ctx, backup, path, objects); err != nil {
		t.Fatal(err)
	}
	store, err = history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	t.Setenv("NEBULA_TOKEN", "")
	t.Setenv("NEBULA_RUN_TOKEN", "")
	if err := serve(ctx, args(), io.Discard); err == nil || !strings.Contains(err.Error(), "requires NEBULA_TOKEN") {
		t.Fatalf("unexpected anonymous restart: %v", err)
	}
	t.Setenv("NEBULA_TOKEN", "root")
	t.Setenv("NEBULA_RUN_TOKEN", "shared")
	base, _ = start()
	query = coordinatorQuery(t, ctx, base)
	if !strings.Contains(query("root", "/api/audit?q="+id, "", 200), `"action":"launch"`) ||
		!strings.Contains(query(login.Secret, files+"&digest="+refs[0].Digest, "", 200), "published file") {
		t.Fatal("restored history lost the launch record or artifact grant")
	}
	setShared(2, false)
	for _, run := range []string{id, shared} {
		query(login.Secret, "/api/signal", `{"id":"go","run":"`+run+`","name":"done","key":"v1","data":1}`, 202)
		d := waitForRun(t, store, run, "failed")
		if d.Failure == nil || d.Failure.Kind != "agent_access" {
			t.Fatalf("wrong failure after wake: %+v", d)
		}
		for _, node := range d.Nodes {
			if node.Name == "log" && node.AuthorizedAt != 0 {
				t.Fatalf("revoked run executed: %+v", node)
			}
		}
	}
	if data := query(login.Secret, "/api/run?id="+shared, "", 200); !strings.Contains(data, `"runAs":"system:runner"`) {
		t.Fatalf("signal sender replaced execution principal: %s", data)
	}
}

func managedCoordinator(t *testing.T, path string) string {
	t.Helper()
	t.Setenv("NEBULA_TOKEN", "root")
	t.Setenv("NEBULA_RUN_TOKEN", "")
	ctx, stop := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	t.Cleanup(func() { stop(); wg.Wait() })
	log := notices{make(chan string, 32)}
	wg.Go(func() {
		if err := serve(ctx, []string{"--listen", "127.0.0.1:0", "--db", path}, log); err != nil && ctx.Err() == nil {
			t.Error(err)
		}
	})
	return log.expect(t, "Nebula coordinator: ")
}

func TestScopedPublicationAndSettings(t *testing.T) {
	base := managedCoordinator(t, filepath.Join(t.TempDir(), "history.db"))
	q := coordinatorQuery(t, t.Context(), base)
	admin := func(body string) string { return q("root", "/api/access", body, 200) }
	admin(`{"op":"create","name":"service:editor"}`)
	admin(`{"op":"grant","subject":"service:editor","role":"maintainer","scope":"app"}`)
	var login access.Issued
	if err := json.Unmarshal([]byte(admin(`{"op":"issue","name":"service:editor","ttl":"1h"}`)), &login); err != nil {
		t.Fatal(err)
	}
	key := login.Secret
	// Scoped maintainers can inspect their pipeline code, but automation
	// history (including retained inputs) belongs to the admin mux only.
	for _, path := range []string{"summary", "activity", "receipts", "events/rcpt_test", "deliveries/evt_test"} {
		q(key, "/api/automation/"+path, "", 404)
	}
	const api = "/api/pipelines/app/build"
	bundle := fmt.Sprintf(`{"entry":"a.ts","sources":{"a.ts":%q}}`, catalogEntry)
	body := `{"name":"app","pipelines":{"build":` + bundle + `}}`
	q(key, "/api/publish", body, 403)
	admin(`{"op":"grant","subject":"service:editor","role":"publish","scope":"app/build"}`)
	q(key, "/api/publish", `{"name":"app","config":`+bundle+`,"pipelines":{"build":`+bundle+`}}`, 403)
	q(key, "/api/publish", `{"name":"app","pipelines":{"build":`+bundle+`,"other":`+bundle+`}}`, 403)
	publish := func(data string) string {
		t.Helper()
		var reply struct{ Revisions map[string]string }
		if err := json.Unmarshal([]byte(q(key, "/api/publish", data, 200)), &reply); err != nil {
			t.Fatal(err)
		}
		return reply.Revisions["build"]
	}
	first := publish(body)
	current := publish(strings.Replace(body, "hello", "updated", 1))
	settings := func(version int, revision string, want int) {
		t.Helper()
		q(key, api+"/settings", fmt.Sprintf(`{"version":%d,"priority":"low","current":%q,"state":"active","allowRun":true}`, version, revision), want)
	}
	settings(2, first, 409)
	settings(2, current, 200)
	if data := q("root", "/api/pipelines", "", 200); !strings.Contains(data, `"allowRun":false`) {
		t.Fatal("maintainer changed shared execution permissions", data)
	}
	admin(`{"op":"create","name":"service:deployer"}`)
	admin(`{"op":"boundary","scope":"app/build","runAs":"service:deployer","revision":"` + current + `"}`)
	q(key, "/api/publish", body, 403)
	settings(3, current, 403)
	q(key, api+"/sources", "", 200)
	if data := q(key, "/api/pipelines", "", 200); strings.Contains(data, `"maintain"`) || strings.Contains(data, `"publish"`) {
		t.Fatal("advertised forbidden admin actions", data)
	}
	if data := q("root", "/api/audit?q="+first, "", 200); !strings.Contains(data, `"actor":"service:editor","action":"publish","target":"app/build `+first) {
		t.Fatal(data)
	}
}

func TestManagedTriggerExecution(t *testing.T) {
	t.Setenv("HOOK_SECRET", "fixture-hook")
	path := filepath.Join(t.TempDir(), "history.db")
	base := managedCoordinator(t, path)
	q := coordinatorQuery(t, t.Context(), base)
	store, err := history.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	q("root", "/api/publish", fmt.Sprintf(`{"name":"app","pipelines":{"build":{"entry":"a.ts","sources":{"a.ts":%q}}}}`, catalogEntry), 200)
	const hook = `{"project":"app","name":"update","pipeline":"build","kind":"webhook","authentication":"bearer","secretEnv":"HOOK_SECRET"}`
	var tr trigger.Trigger
	if err := json.Unmarshal([]byte(q("root", "/api/triggers", hook, 200)), &tr); err != nil {
		t.Fatal(err)
	}
	fire := func(want string) runs.Detail {
		t.Helper()
		var receipt struct{ DeliveryID string }
		if err := json.Unmarshal([]byte(q("fixture-hook", "/hooks/"+tr.ID, `{"text":"ok"}`, 202)), &receipt); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			var list []trigger.Delivery
			if err := json.Unmarshal([]byte(q("root", "/api/triggers/"+tr.ID+"/deliveries", "", 200)), &list); err != nil {
				t.Fatal(err)
			}
			for _, d := range list {
				if d.ID == receipt.DeliveryID && d.Run != "" {
					detail := waitForRun(t, store, d.Run, want)
					info := q("root", "/api/run?id="+d.Run, "", 200)
					if !strings.Contains(info, `"origin":"trigger:`+d.ID+`"`) || !strings.Contains(info, `"runAs":"system:automation"`) {
						t.Fatal(info)
					}
					return detail
				}
			}
		}
		t.Fatal("delivery did not launch")
		return runs.Detail{}
	}
	if d := fire("failed"); d.Failure == nil || d.Failure.Kind != "agent_access" {
		t.Fatal(d)
	}
	q("root", "/api/access", `{"op":"grant","subject":"system:automation","role":"use","scope":"agent:local"}`, 200)
	fire("passed")
}

func TestBrowserSessionBoundary(t *testing.T) {
	ctx := t.Context()
	base := managedCoordinator(t, filepath.Join(t.TempDir(), "history.db"))
	q := coordinatorQuery(t, ctx, base)
	q("root", "/api/access", `{"op":"create","name":"user:dev","password":"private-password"}`, 200)
	request := func(method, path, body string, cookie *http.Cookie, action string, want int) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if action != "" {
			req.Header.Set("X-Nebula-Action", action)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("%s: %v", path, res.Status)
		}
		return res
	}
	request("GET", "/", "", nil, "", 200)
	request("GET", "/api/me", "", nil, "", 401)
	const body = `{"name":"dev","password":"private-password"}`
	request("POST", "/auth/login", body, nil, "", 403)
	cookies := request("POST", "/auth/login", body, nil, "schedule", 200).Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteLaxMode {
		t.Fatal("missing protected session")
	}
	cookie := cookies[0]
	request("GET", "/api/me", "", cookie, "", 200)
	q(cookie.Value, "/api/me", "", 401)
	request("POST", "/api/access", `{"op":"issue","ttl":"1h"}`, cookie, "", 403)
	request("POST", "/auth/logout", `{}`, cookie, "schedule", 200)
	request("GET", "/api/me", "", cookie, "", 401)
}
