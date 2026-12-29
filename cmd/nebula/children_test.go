package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"nebula/internal/access"
	"nebula/internal/cluster"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/orchestration"
	"nebula/internal/scheduler"
)

func startChildServer(t *testing.T, path string) (context.Context, string) {
	t.Helper()
	t.Setenv("NEBULA_TOKEN", "test-admin")
	t.Setenv("NEBULA_RUN_TOKEN", "")
	t.Setenv("NEBULA_AGENT_TOKEN", "")
	cfg := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfg, []byte(`{"maxRuns":1,"queues":{"default":{"weight":1,"maxConcurrentRuns":1}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
	server := notices{make(chan string, 64)}
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, []string{"serve", "--db", path, "--listen", "127.0.0.1:0", "--config", cfg}, io.Discard, server)
	}()
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return ctx, server.expect(t, "Nebula coordinator: ")
}

func TestChildAdmissionInheritsPinnedAuthority(t *testing.T) {
	dir := t.TempDir()
	path, entry := filepath.Join(dir, "runs.db"), filepath.Join(dir, "build.ts")
	ctx, base := startChildServer(t, path)
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := os.WriteFile(entry, []byte(`
		import { pipeline, child } from "@nebula/sdk"
		import { signal } from "@nebula/sdk/events"
		import { log } from "@nebula/sdk/steps"
		const ready = signal("ready", x => x)
		const target = pipeline("unrelated", () => log("private"))
		export default pipeline("build", async () => {
			await ready({key:"x",timeout:"1h"})
			return child(target)
		})
	`), 0600); err != nil {
		t.Fatal(err)
	}
	var published bytes.Buffer
	if err := run(ctx, []string{"publish", "--server", base, "--project", "app", "--name", "build", entry}, &published, io.Discard); err != nil {
		t.Fatal(err)
	}
	var p struct{ Revisions map[string]string }
	if err := json.Unmarshal(published.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	query := coordinatorQuery(t, ctx, base)
	admin := func(body string) string { return query("test-admin", "/api/access", body, 200) }
	admin(`{"op":"create","name":"service:author"}`)
	admin(`{"op":"create","name":"service:worker"}`)
	admin(`{"op":"grant","subject":"service:author","role":"runner","scope":"app/build"}`)
	admin(`{"op":"grant","subject":"service:worker","role":"use","scope":"agent:local"}`)
	admin(`{"op":"boundary","scope":"app/build","runAs":"service:worker","revision":"` + p.Revisions["build"] + `"}`)
	var token access.Issued
	if err := json.Unmarshal([]byte(admin(`{"op":"issue","name":"service:author","label":"bot","ttl":"1h"}`)), &token); err != nil {
		t.Fatal(err)
	}
	for _, revoked := range []bool{false, true} {
		var launch struct{ ID string }
		if err := json.Unmarshal([]byte(query(token.Secret, "/api/pipelines/app/build/run", `{}`, 202)), &launch); err != nil {
			t.Fatal(err)
		}
		waitForRun(t, store, launch.ID, engine.Waiting)
		if revoked {
			admin(`{"op":"revoke","subject":"service:author","role":"runner","scope":"app/build"}`)
		}
		query("test-admin", "/api/signal", `{"id":"go","run":"`+launch.ID+`","name":"ready","key":"x","data":0}`, 202)
		id := engine.ChildID(launch.ID, 3)
		if revoked {
			waitForRun(t, store, launch.ID, "failed")
			if events, err := store.Load(ctx, id); err != nil || len(events) != 0 {
				t.Fatalf("revoked admission created child history: %v %v", events, err)
			}
			query(token.Secret, "/api/lineage?id="+launch.ID, "", 404)
			continue
		}
		waitForRun(t, store, launch.ID, "passed")
		detail := query(token.Secret, "/api/run?id="+id, "", 200)
		for _, field := range []string{`"actor":"service:author"`, `"runAs":"service:worker"`, `"canReadLogs":false`} {
			if !strings.Contains(detail, field) {
				t.Fatalf("missing %s: %s", field, detail)
			}
		}
		if data := query(token.Secret, "/api/lineage?id="+launch.ID, "", 200); !strings.Contains(data, id) || strings.Contains(data, "private") {
			t.Fatal(data)
		}
		if stats, err := store.CatalogStats(ctx, "app", "build"); err != nil || stats.Total != 1 || stats.Passed != 1 {
			t.Fatalf("counted child as independent launch: %+v %v", stats, err)
		}
	}
}

func TestCoordinatorStructuredChildren(t *testing.T) {
	dir := t.TempDir()
	path, entry := filepath.Join(dir, "runs.db"), filepath.Join(dir, "matrix.ts")
	ctx, base := startChildServer(t, path)
	store, err := history.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := os.WriteFile(entry, []byte(`
		import { pipeline, child, all, mapSettled } from "@nebula/sdk"
		import { run, signal } from "@nebula/sdk/events"
		import { log } from "@nebula/sdk/steps"
		const group = {concurrency:{group:"one"}}
		const gate = signal("done", x => x)
		const leaf = pipeline("leaf", async text => {
			if (text === "fail") throw Error("bad target")
			if (text === "pause") await gate({key:"x",timeout:"1h"})
			await log("done")
			return {id:run.id,count:text.split("\n").length}
		}, group)
		const branch = pipeline("branch", async text => {
			const shared = child(leaf, text)
			const [a,b] = await all([shared,shared])
			if (a !== b) throw Error("lost shared result")
			return a
		}, group)
		export default pipeline("matrix", async inputs => {
			const values = await mapSettled(inputs, {concurrency: 2}, text => child(branch, text))
			return values.map(r => r.status === "passed" ? r.value : String(r.error))
		}, group)
	`), 0600); err != nil {
		t.Fatal(err)
	}
	submit := func(id, input string) string {
		t.Helper()
		var out bytes.Buffer
		if err := run(ctx, []string{"run", "--id", id, "--remote", "--server", base, "--input", input, entry}, &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	leaf := func(id string, invocation engine.ID) string {
		return engine.ChildID(engine.ChildID(id, invocation), 2)
	}
	out := submit("matrix", `["hello\nworld","fail","bye"]`)
	if !strings.Contains(out, leaf("matrix", 2)) || !strings.Contains(out, leaf("matrix", 4)) ||
		!strings.Contains(out, "bad target") || !strings.Contains(out, `"count":2`) {
		t.Fatal(out)
	}
	list, err := store.List(ctx)
	if err != nil || len(list) != 7 {
		t.Fatalf("want root, 3 branches, 3 leaves: %v %v", list, err)
	}
	if out := submit("cancel", `["pause"]`); !strings.Contains(out, `"status":"waiting"`) {
		t.Fatal(out)
	}
	query := coordinatorQuery(t, ctx, base)
	query("test-admin", "/api/control", `{"action":"cancel","id":"cancel"}`, 200)
	for _, id := range []string{"cancel", engine.ChildID("cancel", 2), leaf("cancel", 2)} {
		waitForRun(t, store, id, engine.Canceled)
	}
	// A submitted ID or snapshot cannot impersonate an internal child.
	for _, body := range []string{
		`{"id":"` + engine.ChildID("spoof", 2) + `","program":{"input":"null","timeout":1}}`,
		`{"id":"spoof","program":{"childDepth":1,"input":"null","timeout":1}}`,
	} {
		query("test-admin", "/api/submit", body, 409)
	}
}

func TestChildGroupDoesNotSupersedeItsParent(t *testing.T) {
	for _, policy := range []string{"reject", "latest", "cancel-previous"} {
		t.Run(policy, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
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
				const root = "parent"
				request := func(id engine.ID) engine.ChildRequest {
					input := []byte("null")
					return engine.ChildRequest{ID: engine.ChildID(root, id), Invocation: id, Name: "job",
						Input: input, InputHash: fmt.Sprintf("%x", sha256.Sum256(input))}
				}
				first, second := request(1), request(2)
				if err := store.Append(ctx, root, 0, engine.Event{Kind: engine.Started}); err != nil {
					t.Fatal(err)
				}
				if err := store.Append(ctx, root, 1, engine.Event{Kind: engine.Ready, Children: []engine.ChildRequest{first, second}}); err != nil {
					t.Fatal(err)
				}
				c := coordinator{ctx: ctx, scheduler: scheduler.New(scheduler.Config{}), store: store, ledger: ledger,
					logs: io.Discard, groups: make(map[string][]*running)}
				join := func(id string, resume bool) *running {
					t.Helper()
					if err := c.scheduler.Begin(id, scheduler.Policy{}); err != nil {
						t.Fatal(err)
					}
					run, cancel := context.WithCancel(ctx)
					t.Cleanup(cancel)
					r := &running{ID: id, resume: resume, open: make(chan struct{}), turn: make(chan struct{}), cancel: cancel}
					c.admitting = append(c.admitting, r)
					close(r.turn)
					go func() {
						if err := c.policy(run, r, engine.RunPolicy{Group: "one", Policy: policy}); err != nil {
							t.Error(err)
						}
					}()
					synctest.Wait()
					return r
				}
				parent := join(root, false)
				a := join(first.ID, false) // parent still holds the group
				if a.Status != "queued" {
					t.Fatal("child did not queue behind its parent")
				}
				c.finish(ctx, parent, reply{})
				parent = join(root, true) // parent resumes while a sibling is active
				b := join(second.ID, false)
				if a.Status != "running" || parent.Status != "queued" || b.Status != "queued" {
					t.Fatal("group order lost", a.Status, parent.Status, b.Status)
				}
				c.finish(ctx, a, reply{})
				if parent.Status != "running" || b.Status != "queued" {
					t.Fatal("queued parent did not regain the group")
				}
				c.finish(ctx, parent, reply{})
				c.finish(ctx, b, reply{})
				synctest.Wait()
			})
		})
	}
}

// A parent replays its own result checkpoint, without re-running child VMs.
// Verify returned artifacts against actual exports, even across a grandchild.
func TestChildArtifactReplay(t *testing.T) {
	dir := t.TempDir()
	path, objects := filepath.Join(dir, "run.db"), filepath.Join(dir, "objects")
	entry, source := filepath.Join(dir, "job.ts"), filepath.Join(dir, "src")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "hello"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(entry, []byte(`
		import { pipeline, child } from "@nebula/sdk"
		import { snapshot } from "@nebula/sdk/build"
		const leaf = pipeline("leaf", () => snapshot("."))
		const mid = pipeline("exec", async () => ({
			source: await child(leaf),
			label: "sha256:" + "0".repeat(64),
		}))
		export default pipeline("parent", () => child(mid))
	`), 0600); err != nil {
		t.Fatal(err)
	}
	var result bytes.Buffer
	execute := func(action string) error {
		result.Reset()
		return run(t.Context(), []string{action, "--id", "tree", "--db", path, "--allow-read", source,
			"--artifacts", objects, entry}, &result, io.Discard)
	}
	if err := execute("run"); err != nil {
		t.Fatal(err)
	}
	var out struct{ Source struct{ Digest string } }
	if err := json.Unmarshal(result.Bytes(), &out); err != nil || out.Source.Digest == "" {
		t.Fatalf("%s: %v", result.String(), err)
	}
	if err := os.Remove(filepath.Join(source, "hello")); err != nil {
		t.Fatal(err)
	}
	if err := execute("resume"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(objects, "sha256", strings.TrimPrefix(out.Source.Digest, "sha256:")+".tar")); err != nil {
		t.Fatal(err)
	}
	if err := execute("resume"); err == nil || !strings.Contains(err.Error(), "recover child") {
		t.Fatalf("replayed a missing child artifact: %v", err)
	}
}

type cutHistory struct {
	*history.Store
	after string
}

var errCut = errors.New("stop after durable commit")

func (s cutHistory) Append(ctx context.Context, id string, version int, e engine.Event) error {
	if err := s.Store.Append(ctx, id, version, e); err != nil {
		return err
	}
	if e.Kind == s.after {
		return errCut
	}
	return nil
}

// Reopen a real SQLite inbox and journal at each boundary, without deleting
// events or synthesizing wake records. The only effect must occur exactly once.
func TestCoordinatorChildRecovery(t *testing.T) {
	const root = "parent"
	dir := t.TempDir()
	entry := filepath.Join(dir, "parent.ts")
	if err := os.WriteFile(entry, []byte(`
		import { all, child, pipeline } from "@nebula/sdk"
		import { log } from "@nebula/sdk/steps"
		const effect = pipeline("effect", async value => { await log(value); return value })
		export default pipeline("parent", () => {
			const shared = child(effect, "once")
			return all([shared,shared])
		})
	`), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := orchestration.CaptureSubmission(t.Context(), entry, "", "")
	if err != nil {
		t.Fatal(err)
	}
	s.Timeout = 10 * time.Second
	p, err := s.Compile()
	if err != nil {
		t.Fatal(err)
	}
	for _, cut := range []string{engine.Dispatched, engine.Waiting, "admitted", "canceled-before-start", engine.Started, engine.Finished, engine.ChildCompleted} {
		t.Run(cut, func(t *testing.T) {
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "runs.db")
			store, err := history.Open(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			ledger, err := cluster.OpenLedger(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			const profile = "cluster-v1:"
			data, _ := json.Marshal(s)
			if err := ledger.Submit(ctx, root, profile, data, "", nil); err != nil {
				t.Fatal(err)
			}
			execute := func(id string, program orchestration.Snapshot, resume bool, stop string) error {
				run := engine.Run{
					ID: id, Definition: profile + "cli-v1:", History: cutHistory{store, stop}, Resume: resume,
					ResumeKey: profile, ResumeData: func() ([]byte, error) { return json.Marshal(program) },
					Steps: builtinSteps(io.Discard), ChildDepth: program.ChildDepth,
					Children: func(ctx context.Context, _ []engine.ChildRequest) ([]engine.Result, error) {
						return store.ChildResults(ctx, id)
					},
				}
				_, err := p.Execute(ctx, json.RawMessage(program.Input), run)
				return err
			}
			var parentCut string
			if cut == engine.Dispatched || cut == engine.Waiting {
				parentCut = cut
			}
			err = execute(root, s, false, parentCut)
			var wait *engine.WaitingError
			if parentCut != "" {
				if !errors.Is(err, errCut) {
					t.Fatal(err)
				}
			} else {
				if !errors.As(err, &wait) {
					t.Fatal(err)
				}
				b, err := ledger.NextChildren(ctx, profile, 1)
				if err != nil || len(b.Requests) != 1 {
					t.Fatal(b, err)
				}
				child := s
				child.Input, child.ChildDepth = string(b.Requests[0].Input), 1
				data, _ := json.Marshal(child)
				who, err := ledger.Access.Run(ctx, root)
				if err != nil {
					t.Fatal(err)
				}
				id := b.Requests[0].ID
				if err := ledger.SubmitChild(ctx, root, id, profile, data, who); err != nil {
					t.Fatal(err)
				}
				if cut == "canceled-before-start" {
					if ok, err := store.RequestCancel(ctx, root, 0); err != nil || !ok {
						t.Fatalf("cancel root: %t %v", ok, err)
					}
					saved, err := ledger.Saved(ctx, profile)
					if err != nil || len(saved) != 2 || saved[0].Kind != engine.Canceled || saved[1].Kind != engine.Canceled {
						t.Fatalf("pending submission survived cancellation: %+v %v", saved, err)
					}
				} else if cut != "admitted" {
					if err := execute(id, child, false, cut); cut == engine.ChildCompleted {
						if err != nil || !errors.Is(execute(root, s, true, cut), errCut) {
							t.Fatalf("did not reach delivery: %v", err)
						}
					} else if !errors.Is(err, errCut) {
						t.Fatal(err)
					}
				}
			}
			if err := errors.Join(ledger.Close(), store.Close()); err != nil {
				t.Fatal(err)
			}
			ctx, _ = startChildServer(t, path)
			store, err = history.Open(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			if cut == "canceled-before-start" {
				waitForRun(t, store, root, engine.Canceled)
				if events, err := store.Load(ctx, engine.ChildID(root, 2)); err != nil || len(events) != 0 {
					t.Fatalf("restarted a canceled child: %v %v", events, err)
				}
				return
			}
			waitForRun(t, store, root, "passed")
			events, err := store.Load(ctx, root)
			if err != nil || events[len(events)-1].OutputHash != fmt.Sprintf("%x", sha256.Sum256([]byte(`["once","once"]`))) {
				t.Fatalf("result: %v %v", events, err)
			}
			child := waitForRun(t, store, engine.ChildID(root, 2), "passed")
			if len(child.Nodes) != 2 || child.Nodes[1].CompletedAttempts != 1 {
				t.Fatalf("expected one effect: %+v", child.Nodes)
			}
		})
	}
}
