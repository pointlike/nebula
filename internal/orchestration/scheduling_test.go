package orchestration_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/scheduler"
)

func TestSchedulingBridgeAndStandalonePermits(t *testing.T) {
	p := compile(t, `
		import { pipeline, step, all } from "@nebula/sdk"
		const write = step("write", {
			concurrency: {group: key => "deploy:" + key,limit: 1},
			resources: {cpu: {min: 0.125,preferred: 2}, memory: "1.5MiB", disk: "2GiB"}
		})
		export default pipeline("job", key => all([write(key,1),write(key,2)]),
			{priority:"high",queue:"build",concurrency:{group: key => key,policy:"latest"}})
	`)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db, err := history.Open(ctx, filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var active, calls atomic.Int32
	var policy struct{ Queue, Priority, Group, Policy string }
	run := engine.Run{
		History: db, ID: "job",
		ApplyPolicy: func(raw string) error { return json.Unmarshal([]byte(raw), &policy) },
		Steps: engine.Registry{"write": engine.Step2(func(ctx context.Context, key string, value int) (int, error) {
			if engine.Placement(ctx).Resources.CPUMillis != 125 {
				t.Error("resource placement not propagated to executor")
			}
			if active.Add(1) != 1 || key != "main" {
				t.Error("overlapping or malformed write")
			}
			defer active.Add(-1)
			calls.Add(1)
			return value, nil
		})},
	}
	for range 2 {
		out, err := p.Execute(ctx, json.RawMessage(`"main"`), run)
		if err != nil || string(out) != "[1,2]" || calls.Load() != 2 {
			t.Fatalf("standalone: %s %v", out, err)
		}
		run.Resume, run.Steps, run.ApplyPolicy = true, nil, nil
	}
	if policy.Queue != "build" || policy.Priority != "high" || policy.Group != "main" || policy.Policy != "latest" {
		t.Fatalf("unexpected run policy: %+v", policy)
	}
	tr := inspect(t, db, "job")
	for _, n := range tr.Nodes {
		if n.Kind != "step" {
			continue
		}
		o := n.Options
		if n.Agent != "local" || o == nil || o.Resources != (scheduler.Resources{CPUMillis: 125, Memory: 3 << 19, Disk: 2 << 30}) || o.PreferredCPUMillis != 2000 || o.Concurrency.Group != "deploy:main" {
			t.Fatalf("lost scheduling metadata: %+v", n)
		}
	}
}

func TestRemoteWorkspaceAffinityAndCleanup(t *testing.T) {
	p := compile(t, `
		import { pipeline } from "@nebula/sdk"
		import { workspace } from "@nebula/sdk/build"
		export default pipeline("job",()=>workspace({},async ws=>{
			await ws.exec("write",["make"])
			return await ws.snapshot(["out"])
		}))
	`)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db, err := history.Open(ctx, filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := scheduler.New(scheduler.Config{})
	if err := s.Begin("job", scheduler.Policy{}); err != nil {
		t.Fatal(err)
	}
	defer s.End("job")
	for _, a := range []scheduler.Agent{
		{ID: "first", Handlers: []string{"workspace.snapshot"}},
		{ID: "second", Handlers: []string{"workspace.exec", "workspace.snapshot"}},
	} {
		if err := s.Register(a); err != nil {
			t.Fatal(err)
		}
	}
	var calls, closed atomic.Int32
	never := func(context.Context, json.RawMessage) (engine.Result, error) {
		t.Error("unexpected local execution")
		return engine.Result{}, errors.New("local handler")
	}
	run := engine.Run{History: db, ID: "job", Scheduler: s,
		Scopes: map[string]func() *engine.Scope{"workspace": func() *engine.Scope {
			return &engine.Scope{Steps: engine.Registry{"workspace.exec": never, "workspace.snapshot": never}, Close: func() error { return nil }}
		}},
		Offer: func(_ context.Context, a engine.Assignment) (engine.Reservation, error) {
			if a.Scope != 2 || a.Agent != "second" {
				t.Errorf("workspace migrated: %+v", a)
			}
			return engine.Reservation{Start: func(context.Context, json.RawMessage) (engine.Result, error) {
				calls.Add(1)
				return engine.Result{Output: json.RawMessage("null")}, nil
			}}, nil
		},
		CloseRemoteScope: func(agent, run string, id engine.ID) error {
			if agent != "second" || run != "job" || id != 2 || calls.Load() != 2 {
				t.Fatalf("premature close: %v %v %d", agent, run, id)
			}
			closed.Add(1)
			return nil
		},
	}
	for range 2 {
		out, err := p.Execute(ctx, json.RawMessage("null"), run)
		if err != nil || string(out) != "null" || closed.Load() != 1 || calls.Load() != 2 {
			t.Fatalf("workspace: %s %v, calls %d closed %d", out, err, calls.Load(), closed.Load())
		}
		run.Resume, run.Scopes = true, nil
	}
}

func TestPendingOfferDoesNotBlockTimer(t *testing.T) {
	p := compile(t, `
		import {pipeline,all,step,sleep} from "@nebula/sdk"
		const local = pipeline("branch", async()=>{await sleep(5); return step("unblock")()})
		export default pipeline("job",()=>all([step("remote")(),local()]))
	`)
	s := scheduler.New(scheduler.Config{})
	if err := s.Begin("", scheduler.Policy{}); err != nil {
		t.Fatal(err)
	}
	defer s.End("")
	for _, a := range []scheduler.Agent{{ID: "remote", Handlers: []string{"remote"}}, {ID: "local", Handlers: []string{"unblock"}}} {
		if err := s.Register(a); err != nil {
			t.Fatal(err)
		}
	}
	gate := make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	run := engine.Run{Scheduler: s, Parallelism: 2,
		Steps: engine.Registry{
			"remote":  engine.Step(func(context.Context, any) (int, error) { return 0, errors.New("wrong agent") }),
			"unblock": engine.Step(func(context.Context, any) (int, error) { close(gate); return 2, nil }),
		},
		Offer: func(ctx context.Context, a engine.Assignment) (engine.Reservation, error) {
			select {
			case <-gate:
				return engine.Reservation{Start: engine.Step(func(context.Context, any) (int, error) { return 1, nil })}, nil
			case <-ctx.Done():
				return engine.Reservation{}, ctx.Err()
			}
		},
	}
	out, err := p.Execute(ctx, json.RawMessage("null"), run)
	if err != nil || string(out) != "[1,2]" {
		t.Fatalf("timer stalled: %s %v", out, err)
	}
}
