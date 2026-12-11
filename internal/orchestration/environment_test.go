package orchestration_test

import (
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"nebula/internal/engine"
	"nebula/internal/environment"
	"nebula/internal/orchestration"
	"nebula/internal/scheduler"
)

func TestExecutionEnvironmentBridge(t *testing.T) {
	p := compile(t, `
		import { pipeline, environment } from "@nebula/sdk"
		import { exec, workspace } from "@nebula/sdk/build"
		const builder = environment("build", {image:"registry.example:5000/ci/gcc:15", network:"bridge"})
		const options = {environment:builder, resources:{cpu:0.25, disk:64}}
		export default pipeline("job", async () => {
			const tree = await exec("compile", {argv:["make"], env:{MODE:"test"}, outputs:["out"],
				cache:{version:"v1"}, recovery:"repeat", environment:builder})
			return workspace(tree, async ws => {
				await ws.exec("write", ["make"], {resources:{cpu:0.5}})
				options.environment = environment("different", {image:"gcc"})
				return ws.snapshot(["out"])
			}, options)
		})
	`)
	ctx := t.Context()
	store := signalStore(t)
	want := environment.Spec{Name: "build", Image: "registry.example:5000/ci/gcc:15", Network: "bridge"}
	pin := environment.Pin{Version: 1, Executor: "host", OS: runtime.GOOS, Arch: runtime.GOARCH}
	var resolutions int
	handler := func(input string, cpu, disk int64) engine.Handler {
		return engine.Step(func(ctx context.Context, data json.RawMessage) (string, error) {
			if string(data) != input {
				t.Errorf("handler input: %s, want %s", data, input)
			}
			opts := engine.Placement(ctx)
			pinned := want
			pinned.Pin = &pin
			if opts.Environment == nil || !opts.Environment.Equal(pinned) || opts.Resources.CPUMillis != cpu || opts.Resources.Disk != disk {
				t.Errorf("placement: %+v, environment: %+v", opts, opts.Environment)
			}
			return "tree", nil
		})
	}
	run := engine.Run{
		ID: "build", History: store,
		ResolveEnvironment: func(_ context.Context, spec environment.Spec, _ scheduler.Requirements) (environment.Pin, error) {
			resolutions++
			if !spec.Equal(want) {
				t.Errorf("authored request: %+v, want %+v", spec, want)
			}
			return pin, nil
		},
		Steps: engine.Registry{
			"exec": handler(`{"argv":["make"],"env":{"MODE":"test"},"outputs":["out"],"cache":{"version":"v1"}}`, 1000, 0),
		},
		Scopes: map[string]func() *engine.Scope{"workspace": func() *engine.Scope {
			return &engine.Scope{Steps: engine.Registry{
				"workspace.exec":     handler(`{"input":"tree","argv":["make"]}`, 500, 64),
				"workspace.snapshot": handler(`{"input":"tree","paths":["out"]}`, 250, 64),
			}, Close: func() error { return nil }}
		}},
	}
	for range 2 {
		out, err := p.Execute(ctx, nil, run)
		if err != nil || string(out) != `"tree"` || resolutions != 1 {
			t.Fatalf("execution: %s, %v, %d resolutions", out, err, resolutions)
		}
		run.Resume, run.ResolveEnvironment, run.Steps, run.Scopes = true, nil, nil, nil
	}
	if nodes := inspect(t, store, run.ID).Nodes; len(nodes) != 5 || nodes[1].Recovery != "repeat" {
		t.Fatalf("lost recovery alongside environment: %+v", nodes)
	}
}

func TestExecutionEnvironmentValidationInVM(t *testing.T) {
	for _, invalid := range []struct{ expr, message string }{
		{`environment("../bad", {image:"gcc"})`, "environment name"},
		{`environment("bad", {image:"--privileged"})`, "OCI image"},
		{`environment("bad", {image:"gcc", network:"host"})`, "network"},
		{`environment("bad", {image:"gcc", pin:{}})`, "environment options"},
		{`step("other", {environment:builder})()`, "Only exec and workspace"},
		{`exec("build", {argv:["make"], environment:{...builder, pin:{}}})`, "environment()"},
		{`workspace({}, ws => ws.exec("write", ["make"], {environment:builder}))`, "environment on the workspace"},
		{`workspace({}, ws => ws.snapshot(["bin"], {environment:builder}))`, "environment on the workspace"},
		{`globalThis.__nebulaSchedule(1, JSON.stringify({environment:{...builder,
			pin:{version:1,executor:"host",os:"linux",arch:"amd64"}}}))`, "environment pin"},
	} {
		p := compile(t, `
			import { pipeline, step, environment } from "@nebula/sdk"
			import { exec, workspace } from "@nebula/sdk/build"
			const builder = environment("build", {image:"gcc:15"})
			export default pipeline("invalid", () => `+invalid.expr+`)`)
		if _, err := p.Run(t.Context(), nil, nil); err == nil || !strings.Contains(err.Error(), invalid.message) {
			t.Errorf("%s: %v, expected %q", invalid.expr, err, invalid.message)
		}
	}
}

// The SDKs immediately before and after environments shared the original
// promise resolver. Projects and standalone pipelines pin different bundles.
func TestPreEnvironmentBundleDigests(t *testing.T) {
	checkSavedSDK(t, "72a737dd7b269b9bb50c43f12a8fa0a2603e26f5cd2b95acd03d734c0473933f",
		"494e3f5619a9ed47049fb9d9991c8e440af8f0f2c1d52eb228e6344b92f97846", "false")
}

func TestPreResolverBundleDigests(t *testing.T) {
	checkSavedSDK(t, "8377ab0f81235dac511d4229755b7345dccc1a0062f129e7b0191a547156a239",
		"699bf68964911483741a97cac133140274d3aee86961c8745280ed2315c04ef1", "true")
}

func checkSavedSDK(t *testing.T, projectDigest, entryDigest, want string) {
	t.Helper()
	ctx := t.Context()
	files := fstest.MapFS{
		"nebula.ts": {Data: []byte(`import { project } from "@nebula/sdk/project"
			import build from "./build.ts"
			export default project({ name:"app", pipelines:{build} })`)},
		"build.ts": {Data: []byte(`import * as sdk from "@nebula/sdk"
			import { workspace } from "@nebula/sdk/build"
			export default sdk.pipeline("build", async ref => {
				if (ref) return workspace({}, ws => ws.exec("write", ["make"]))
				await sdk.exec("check", {argv:["test"], recovery:"repeat", resources:{cpu:0.25}})
				return Object.keys(sdk).includes("environment")
			})`)},
	}
	project, _, err := orchestration.CaptureProject(ctx, files)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := project.CaptureEntry("build.ts")
	if err != nil {
		t.Fatal(err)
	}
	project.Digest, entry.Digest = projectDigest, entryDigest
	if _, err := project.PinProject(ctx); err != nil {
		t.Fatal(err)
	}
	entry.Input, entry.Timeout = "null", time.Minute
	p, err := entry.Compile()
	if err != nil {
		t.Fatal(err)
	}
	store := signalStore(t)
	run := engine.Run{ID: "saved", History: store, Steps: engine.Registry{
		"exec": engine.Step(func(context.Context, any) (any, error) { return nil, nil }),
	}}
	out, err := p.Execute(ctx, json.RawMessage(entry.Input), run)
	if err != nil || string(out) != want {
		t.Fatalf("saved pipeline: %s, %v", out, err)
	}
	if nodes := inspect(t, store, run.ID).Nodes; len(nodes) != 2 || nodes[1].Recovery != "repeat" {
		t.Fatalf("lost recovery policy on saved command: %+v", nodes)
	}
	current, err := orchestration.CompileFS(files, entry.Entry)
	if err != nil {
		t.Fatal(err)
	}
	run.Steps, run.Resume = nil, true
	replay, err := current.Execute(ctx, json.RawMessage(entry.Input), run)
	if err != nil || string(replay) != string(out) {
		t.Fatalf("history replay: %s, %v", replay, err)
	}
}
