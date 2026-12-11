package orchestration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"nebula/internal/engine"
	"nebula/internal/orchestration"
)

func TestRecoveryPolicyBridge(t *testing.T) {
	p := compile(t, `
		import { pipeline, step } from "@nebula/sdk"
		import { exec } from "@nebula/sdk/build"
		const publish = step("publish", {recovery:"repeat", retry:{attempts:2}})
		export default pipeline("release", async () => {
			const ref = await publish("main", 2)
			await exec("build", {argv:["make", ref], outputs:["bin"], cache:{version:"v1"},
				resources:{cpu:2}, recovery:"repeat"})
			return step("finish", {recovery:"stop"})(ref)
		})
	`)
	ctx := t.Context()
	store := signalStore(t)
	var calls int
	run := engine.Run{ID: "rún-🌍", History: loseRetryResult{store}, Steps: engine.Registry{
		"publish": engine.Step2(func(ctx context.Context, ref string, n int) (string, error) {
			calls++
			// Same UTF-8 test vector as the simulator, invocation #2.
			if ref != "main" || n != 2 || engine.IdempotencyKey(ctx) != "26c142347f0c3fba379317f8e9b97f24307a707461aa0578e1536f5c569a4950" {
				t.Error("attempt changed input or identity")
			}
			if calls == 1 {
				return "", errors.New("retry")
			}
			return ref, nil
		}),
		"exec": engine.Step(func(_ context.Context, input json.RawMessage) (any, error) {
			if string(input) != `{"argv":["make","main"],"outputs":["bin"],"cache":{"version":"v1"}}` {
				t.Errorf("unexpected build input: %s", input)
			}
			return nil, nil
		}),
		"finish": engine.Step(func(_ context.Context, ref string) (string, error) { return ref, nil }),
	}}
	if _, err := p.Execute(ctx, nil, run); err == nil || !strings.Contains(err.Error(), "lost second outcome") {
		t.Fatalf("expected interruption after retry, got %v", err)
	}
	run.Resume, run.History = true, store
	for range 2 {
		out, err := p.Execute(ctx, nil, run)
		if err != nil || string(out) != `"main"` || calls != 3 {
			t.Fatalf("recovery: %s, %v, %d calls", out, err, calls)
		}
		run.Steps = nil
	}
	nodes := inspect(t, store, run.ID).Nodes
	if len(nodes) != 4 || nodes[1].Recovery != "repeat" || nodes[1].Recoveries != 1 || nodes[1].Options != nil ||
		nodes[2].Recovery != "repeat" || nodes[2].Options == nil || nodes[2].Options.Resources.CPUMillis != 2000 ||
		nodes[3].Recovery != "" {
		t.Fatalf("unexpected recovery or scheduling metadata: %+v", nodes)
	}
}

func TestRecoveryValidationInVM(t *testing.T) {
	for _, invalid := range []string{
		`step("publish", {recovery:"retry"})()`,
		`exec("build", {argv:["make"], recovery:null})`,
		`workspace({}, () => {}, {recovery:"repeat"})`,
		`workspace({}, ws => ws.exec("write", ["make"], {recovery:"repeat"}))`,
	} {
		p := compile(t, `
			import { pipeline, step } from "@nebula/sdk"
			import { exec, workspace } from "@nebula/sdk/build"
			export default pipeline("invalid", () => `+invalid+`)`)
		if _, err := p.Run(t.Context(), nil, nil); err == nil || !strings.Contains(err.Error(), "recovery") {
			t.Errorf("%s: %v", invalid, err)
		}
	}
}

// The project callback bundle also includes pipeline modules. A saved decoder,
// subscription and standalone pipeline must all use the same pre-recovery SDK.
func TestPreRecoveryBundleDigests(t *testing.T) {
	ctx := t.Context()
	files := fstest.MapFS{
		"nebula.ts": {Data: []byte(`import { project, source } from "@nebula/sdk/project"
			import publish from "./publish.ts"
			const feed = source({secretEnv:"KEY", events:{push:raw=>({ref:raw.branch})}})
			export default project({name:"app",pipelines:{publish},sources:{feed},triggers:{
				hook:feed.on("push",publish,{input:e=>e.ref})
			}})`)},
		"publish.ts": {Data: []byte(`import { pipeline, step } from "@nebula/sdk"
			import { exec, workspace } from "@nebula/sdk/build"
			import { run } from "@nebula/sdk/events"
			const log = step("log", {retry:{attempts:2}})
			export default pipeline("publish", async ref => {
				await log(ref)
				if (ref === "local") return workspace({}, ws=>ws.exec("test", ["check"]))
				await exec("push", {argv:["push", ref]})
				return [run.id, typeof globalThis.__nebulaRecovery, globalThis.__nebulaRequest.length]
			})`)},
	}
	project, _, err := orchestration.CaptureProject(ctx, files)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := project.CaptureEntry("publish.ts")
	if err != nil {
		t.Fatal(err)
	}
	project.Digest = "0070a4c2a2bc4b986af1eee830f60a4cb0812e5d83493b9e5a611d05798287a4"
	entry.Digest = "4acd0c6dad041c664a7ddc7226bb7d2461cdf940fd0dddc627fcca47ae61e256"
	if _, err := project.PinProject(ctx); err != nil {
		t.Fatal(err)
	}
	event, err := project.NormalizeSource(ctx, "feed", json.RawMessage(`{"type":"push","data":{"branch":"main"}}`))
	if err != nil {
		t.Fatal(err)
	}
	input, matched, err := project.EvaluateTrigger(ctx, "hook", event)
	if err != nil || !matched || string(input) != `"main"` {
		t.Fatalf("trigger: %s %t %v", input, matched, err)
	}
	entry.Input, entry.Timeout = string(input), time.Minute
	p, err := entry.Compile()
	if err != nil {
		t.Fatal(err)
	}
	ok := engine.Step(func(context.Context, any) (any, error) { return nil, nil })
	run := engine.Run{ID: "saved", History: signalStore(t), Steps: engine.Registry{"log": ok, "exec": ok}}
	out, err := p.Execute(ctx, input, run)
	if err != nil || string(out) != `["saved","undefined",2]` {
		t.Fatalf("saved pipeline: %s, %v", out, err)
	}
	current, err := orchestration.CompileFS(files, entry.Entry)
	if err != nil {
		t.Fatal(err)
	}
	run.Steps, run.Resume = nil, true
	replay, err := current.Execute(ctx, input, run)
	if err != nil || string(replay) != string(out) {
		t.Fatalf("history replay: %s, %v", replay, err)
	}
}
