package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"nebula/internal/access"
	"nebula/internal/catalog"
	"nebula/internal/cluster"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/orchestration"
	"nebula/internal/project"
	"nebula/internal/runs"
)

const catalogEntry = `
import { pipeline, step, input } from "@nebula/sdk"
const report = step<string>("log")
export default pipeline("report", async p => {
  await report("ready")
  return p.text
}, {
  title: "Prepare report", inputs: { text: input.string({default: "hello"}) }, priority: "low"
})`

func TestCatalogSubmissionFence(t *testing.T) {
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
	c := ledger.Catalog
	project := project.Project{Name: "demo", Pipelines: map[string]orchestration.Snapshot{
		"test": {Entry: "a.ts", Sources: map[string]string{"a.ts": catalogEntry}},
	}}
	refs, err := c.Publish(ctx, project, "published")
	if err != nil {
		t.Fatal(err)
	}
	project.Pipelines["test"].Sources["a.ts"] += "\n// changed"
	project.Pipelines["z"] = orchestration.Snapshot{Entry: "broken.ts", Sources: map[string]string{"broken.ts": "export default"}}
	if _, err := c.Publish(ctx, project, "published"); err == nil {
		t.Fatal("accepted invalid sibling")
	}
	items, err := c.List(ctx)
	if err != nil || len(items) != 1 || items[0].Current != refs["test"] {
		t.Fatalf("partial publish: %+v %v", items, err)
	}
	cfg := items[0].Settings
	cfg.AllowRun = true
	if err := c.Update(ctx, "demo", "test", cfg); err != nil {
		t.Fatal(err)
	}
	plan, err := c.Prepare(ctx, "demo", "test", catalog.Parameters{Input: json.RawMessage(`{}`)}, false, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Version++
	cfg.State = "disabled"
	if err := c.Update(ctx, "demo", "test", cfg); err != nil {
		t.Fatal(err)
	}
	err = ledger.Submit(ctx, "id", "profile", []byte("body"), "low", plan)
	if !errors.Is(err, catalog.ErrConflict) {
		t.Fatalf("stale plan: %v", err)
	}
	if saved, err := ledger.Saved(ctx, "profile"); err != nil || len(saved) != 0 {
		t.Fatalf("stale inbox: %+v %v", saved, err)
	}
	cfg.Version++
	cfg.State = "active"
	if err := c.Update(ctx, "demo", "test", cfg); err != nil {
		t.Fatal(err)
	}
	plan, err = c.Prepare(ctx, "demo", "test", catalog.Parameters{}, false, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Submit(ctx, "id", "profile", []byte("body"), "low", plan); err != nil {
		t.Fatal(err)
	}
	// A pre-start timeout must be visible and terminal, without inventing
	// engine events or allowing another submission to repurpose its ID.
	if err := ledger.Fail(ctx, "id", context.DeadlineExceeded); err != nil {
		t.Fatal(err)
	}
	service := runs.Service{Store: store}
	detail, err := service.Inspect(ctx, "id", true)
	if err != nil || detail.Status != "failed" || !strings.Contains(detail.Error, "timed out") {
		t.Fatalf("inspect: %+v, %v", detail, err)
	}
	if list, err := service.List(ctx); err != nil || len(list) != 1 || list[0].Revision != refs["test"] || list[0].Version != 0 {
		t.Fatalf("launch failure: %+v %v", list, err)
	}
	if err := store.Append(ctx, "id", 0, engine.Event{Kind: engine.Started}); !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("reused failed launch ID: %v", err)
	}
	// A full page of newer, unrelated runs must not hide this launch.
	for i := range 50 {
		if err := store.Append(ctx, fmt.Sprintf("other-%d", i), 0, engine.Event{Kind: engine.Started, At: detail.EndedAt + 1}); err != nil {
			t.Fatal(err)
		}
	}
	view := newCatalogAPI(&coordinator{ledger: ledger, store: store}, nil).routes(path, false, nil)
	get := func(url string, v any) {
		t.Helper()
		w := httptest.NewRecorder()
		view.ServeHTTP(w, httptest.NewRequestWithContext(context.WithValue(ctx, principalKey{}, ledger.Access.System(access.Runner)), "GET", url, nil))
		d := json.NewDecoder(bytes.NewReader(w.Body.Bytes()))
		d.DisallowUnknownFields()
		if w.Code != 200 || d.Decode(v) != nil {
			t.Fatalf("%s: %d %s", url, w.Code, w.Body)
		}
	}
	var latest map[string]runs.Summary
	get("/api/pipelines/latest", &latest)
	if r := latest["demo/test"]; r.ID != "id" || r.Status != "failed" {
		t.Fatalf("latest: %+v", latest)
	}
	var recent map[string][]history.CatalogRun
	get("/api/pipelines/recent?key=demo%2Ftest&key=demo%2Ftest&key=demo%2Fempty", &recent)
	want := history.CatalogRun{ID: "id", StartedAt: detail.StartedAt, EndedAt: detail.EndedAt, Status: "failed"}
	if len(recent) != 2 || len(recent["demo/test"]) != 1 || recent["demo/test"][0] != want ||
		recent["demo/empty"] == nil || len(recent["demo/empty"]) != 0 {
		t.Fatalf("recent: %+v", recent)
	}
	var stats history.CatalogStats
	get("/api/pipelines/demo/test/stats", &stats)
	if stats.Total != 1 || stats.Decided != 1 || stats.Passed != 0 || stats.MedianUs == nil || *stats.MedianUs != detail.DurationUs ||
		len(stats.Recent) != 1 || stats.Recent[0] != want {
		t.Fatalf("launch failure stats: %+v", stats)
	}
}

func decodeCatalogRecent(t *testing.T, data string) map[string][]history.CatalogRun {
	t.Helper()
	var rows map[string][]history.CatalogRun
	d := json.NewDecoder(strings.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&rows); err != nil {
		t.Fatalf("recent: %s (%v)", data, err)
	}
	return rows
}

func TestCatalogRecentPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runs.db")
	q := coordinatorQuery(t, t.Context(), managedCoordinator(t, path))
	bundle := fmt.Sprintf(`{"entry":"a.ts","sources":{"a.ts":%q}}`, catalogEntry)
	q("root", "/api/publish", `{"name":"app","pipelines":{"build":`+bundle+`,"private":`+bundle+`}}`, 200)
	store, err := history.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, id := range []string{"build", "private"} {
		q("root", "/api/pipelines/app/"+id+"/run", `{"id":"`+id+`","input":{"text":"sensitive"}}`, 202)
		waitForRun(t, store, id, "passed")
	}
	admin := func(body string) string { return q("root", "/api/access", body, 200) }
	admin(`{"op":"create","name":"service:reader"}`)
	admin(`{"op":"grant","subject":"service:reader","role":"viewer","scope":"app/build"}`)
	var login access.Issued
	if err := json.Unmarshal([]byte(admin(`{"op":"issue","name":"service:reader","ttl":"1h"}`)), &login); err != nil {
		t.Fatal(err)
	}
	const recent = "/api/pipelines/recent?"
	const both = recent + "key=app%2Fprivate&key=app%2Fbuild"
	q("", both, "", 401)
	q(login.Secret, "/api/pipelines/app/private/stats", "", 404)
	q(login.Secret, "/api/pipelines/app/private/forecast", "", 404)
	q(login.Secret, "/api/pipelines/app/build/forecast?revision=bad", "", 400)
	if err := store.ProjectCompleted(t.Context(), []string{"build", "private"}); err != nil {
		t.Fatal(err)
	}
	const prediction = "/api/pipelines/app/build/forecast"
	body := q(login.Secret, prediction, "", 200)
	var report struct{ Samples, TypicalUs int64 }
	if err := json.Unmarshal([]byte(body), &report); err != nil || report.Samples != 1 || report.TypicalUs <= 0 ||
		strings.Contains(body, "sensitive") || strings.Contains(body, `"log"`) {
		t.Fatalf("pipeline forecast: %s (%v)", body, err)
	}
	for token, n := range map[string]int{"root": 2, login.Secret: 1} {
		data := q(token, both, "", 200)
		rows := decodeCatalogRecent(t, data)
		if len(rows) != n || len(rows["app/build"]) != 1 ||
			rows["app/build"][0].ID != "build" || rows["app/build"][0].Status != "passed" {
			t.Fatalf("recent: %s", data)
		}
	}
	for _, key := range []string{"", "app", "app/", "/build", "app//build", "app%2F..", "app%2Fbad+name", "app%zz"} {
		q(login.Secret, recent+"key=app%2Fbuild&key="+key, "", 400)
	}
	// Count duplicates and hidden keys toward the request limit.
	keys := strings.Repeat("key=app%2Fprivate&", 50)
	if got := q(login.Secret, recent+keys, "", 200); strings.TrimSpace(got) != "{}" {
		t.Fatal(got)
	}
	q(login.Secret, recent+keys+"key=app%2Fbuild", "", 400)
	admin(`{"op":"revoke","subject":"service:reader","role":"viewer","scope":"app/build"}`)
	q(login.Secret, prediction, "", 404)
	if got := q(login.Secret, both, "", 200); strings.TrimSpace(got) != "{}" {
		t.Fatal(got)
	}
}

func TestStandaloneSchemaDefaults(t *testing.T) {
	dir := t.TempDir()
	path, entry := filepath.Join(dir, "runs.db"), filepath.Join(dir, "job.ts")
	if err := os.WriteFile(entry, []byte(catalogEntry), 0600); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"run", "resume"} {
		var out bytes.Buffer
		if err := run(t.Context(), []string{command, "--db", path, "--id", "defaults", entry}, &out, io.Discard); err != nil || strings.TrimSpace(out.String()) != `"hello"` {
			t.Fatalf("%s: %s %v", command, out.String(), err)
		}
	}
	if err := run(t.Context(), []string{"run", "--input", "null", entry}, io.Discard, io.Discard); err == nil {
		t.Fatal("treated explicit null as an omitted object")
	}
}

func TestPublishLaunchAndRerun(t *testing.T) {
	t.Setenv("NEBULA_TOKEN", "admin")
	t.Setenv("NEBULA_RUN_TOKEN", "runner")
	dir := t.TempDir()
	path := filepath.Join(dir, "runs.db")
	write := func(name, source string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("main.ts", catalogEntry)
	write("nebula.json", `{"name":"demo","pipelines":{"test":"main.ts"}}`)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	log := notices{make(chan string, 32)}
	wg.Go(func() {
		if err := serve(ctx, []string{"--listen", "127.0.0.1:0", "--db", path}, log); err != nil && ctx.Err() == nil {
			t.Error(err)
		}
	})
	base := log.expect(t, "Nebula coordinator: ")
	const target = "/api/pipelines/demo/test"
	request := coordinatorQuery(t, ctx, base)
	query := func(want int, credential, url, body string) string {
		t.Helper()
		return request(credential, url, body, want)
	}
	publishProject := func() string {
		t.Helper()
		var out bytes.Buffer
		if err := run(ctx, []string{"publish", "--server", base, dir}, &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		var result struct{ Revisions map[string]string }
		if err := json.Unmarshal(out.Bytes(), &result); err != nil || len(result.Revisions["test"]) != 64 {
			t.Fatal(out.String())
		}
		return result.Revisions["test"]
	}
	first := publishProject()
	if first != publishProject() {
		t.Fatal("identical publish changed revision")
	}
	if items := query(200, "runner", "/api/pipelines", ""); strings.Contains(items, "import ") || !strings.Contains(items, "Prepare report") {
		t.Fatal(items)
	}
	query(401, "other", target, "")
	query(405, "runner", "/api/publish", "{}")
	query(405, "runner", "/api/submit", "{}")
	query(405, "runner", target+"/settings", "{}")
	query(404, "runner", target+"/sources", "")
	query(403, "runner", target+"/run", "{}")
	query(400, "admin", target+"/run", `null`)
	query(400, "admin", target+"/run", `{"input":{"text":true}}`)
	query(400, "admin", target+"/run", `{"input":{"extra":true}}`)
	config := `{"version":1,"allowRun":true,"priority":"high","state":"active","current":"` + first + `"}`
	query(200, "admin", target+"/settings", config)
	query(409, "admin", target+"/settings", config)
	query(403, "runner", target+"/run", `{"priority":"critical"}`)
	query(403, "runner", target+"/run", `{"previews":true}`)
	query(403, "runner", target+"/run", `{"id":"collision"}`)
	var accepted struct{ ID string }
	if err := json.Unmarshal([]byte(query(202, "runner", target+"/run", `{"input":{}}`)), &accepted); err != nil {
		t.Fatal(err)
	}
	log.expect(t, `run "`+accepted.ID+`" finished`)
	query(404, "runner", target+"/parameters?run="+accepted.ID, "")
	params := query(200, "admin", target+"/parameters?run="+accepted.ID, "")
	if !strings.Contains(params, `"text":"hello"`) || !strings.Contains(params, `"priority":"high"`) {
		t.Fatal(params)
	}
	write("main.ts", strings.Replace(catalogEntry, `"hello"`, `"world"`, 1))
	second := publishProject()
	if first == second {
		t.Fatal("new source must create a revision")
	}
	query(403, "runner", target+"/run", `{"revision":"`+first+`"}`)
	query(403, "runner", target+"/run", `{"from":"`+accepted.ID+`"}`)
	if err := os.Remove(filepath.Join(dir, "main.ts")); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ id, rev, opts string }{
		{"repeat", first, ""}, {"new", second, `,"latest":true`},
	} {
		query(202, "admin", target+"/run", `{"id":"`+test.id+`","from":"`+accepted.ID+`"`+test.opts+`}`)
		log.expect(t, `run "`+test.id+`" finished`)
		got := query(200, "admin", target+"/parameters?run="+test.id, "")
		if got != strings.Replace(params, first, test.rev, 1) {
			t.Fatalf("unexpected rerun parameters: %s", got)
		}
		query(409, "admin", target+"/run", `{"id":"`+test.id+`"}`)
	}
	cfg := `{"version":3,"state":"archived","current":"` + first + `"}`
	query(200, "admin", target+"/settings", cfg)
	query(409, "admin", target+"/run", `{}`)
	archived := query(200, "runner", "/api/pipelines/recent?key=demo%2Ftest", "")
	if rows := decodeCatalogRecent(t, archived)["demo/test"]; len(rows) != 3 || rows[0].ID != "new" {
		t.Fatalf("archived history: %s", archived)
	}
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	list, err := store.List(ctx)
	if err != nil || len(list) != 3 {
		t.Fatalf("runs: %v %v", list, err)
	}
	for _, r := range list {
		if r.Project != "demo" || r.Pipeline != "test" || r.Status != "passed" || (r.Revision == second) != (r.ID == "new") {
			t.Fatalf("unexpected summary: %+v", r)
		}
	}
	t.Run("resume observes authorization and version fences", func(t *testing.T) {
		ledger, err := cluster.OpenLedger(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer ledger.Close()
		if err := ledger.Catalog.Update(ctx, "demo", "test", catalog.Settings{Version: 4, State: "active", Current: first}); err != nil {
			t.Fatal(err)
		}
		plan, err := ledger.Catalog.Prepare(ctx, "demo", "test", catalog.Parameters{Priority: "high"}, true, 30*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		saved, err := json.Marshal(plan.Program)
		if err != nil {
			t.Fatal(err)
		}
		events, err := store.Load(ctx, accepted.ID)
		if err != nil || len(events) < 3 || events[1].Kind != engine.Ready || events[2].Kind != engine.Authorized {
			t.Fatalf("unexpected prefix: %v %v", events, err)
		}
		for id, n := range map[string]int{"ready": 2, "authorized": 3} {
			if err := ledger.Submit(ctx, id, "cluster-v1:", saved, "high", plan); err != nil {
				t.Fatal(err)
			}
			for i, e := range events[:n] {
				e.At = 1
				if err := store.Append(ctx, id, i, e); err != nil {
					t.Fatal(err)
				}
			}
		}
		query(405, "runner", "/api/resume", `{"id":"ready","version":2}`)
		query(409, "admin", "/api/resume", `{"id":"ready","version":1}`)
		if msg := query(409, "admin", "/api/resume", `{"id":"authorized","version":3}`); !strings.Contains(msg, "refusing to repeat") {
			t.Fatal(msg)
		}
		if report := query(200, "admin", "/api/insights/system", ""); !strings.Contains(report, `"kind":"recovery"`) {
			t.Fatalf("no alert for missing outcome: %s", report)
		}
		query(202, "admin", "/api/resume", `{"id":"ready","version":2}`)
		log.expect(t, `run "ready" finished`)
		query(409, "admin", "/api/resume", `{"id":"ready","version":2}`)
		var stats struct {
			RecoveryRefusals int
			Steps            struct{ Attempts int }
			ReplayTime       struct{ Count int }
		}
		raw := query(200, "admin", "/api/telemetry", "")
		if json.Unmarshal([]byte(raw), &stats) != nil || stats.RecoveryRefusals != 1 || stats.Steps.Attempts != 4 || stats.ReplayTime.Count != 1 {
			t.Fatalf("refusal or replay counted as new work: %+v", stats)
		}
	})
}
