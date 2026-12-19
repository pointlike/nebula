package orchestration_test

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"nebula/internal/artifact"
	"nebula/internal/engine"
	"nebula/internal/local"
)

func TestExecRetryExitCodeAndPublication(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("requires sh")
	}
	dir := t.TempDir()
	objects, err := artifact.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	handler := (local.Runner{TempDir: dir, Store: objects}).Handler("project", false)
	p := compile(t, `
		import { pipeline } from "@nebula/sdk"
		import { exec } from "@nebula/sdk/build"
		export default pipeline("job", async marker => {
			const retry = { attempts: 3, when: { exitCodes: [75] } }
			const build = {
				argv: ["sh", "-c", 'if ! test -f "$1"; then touch "$1"; exit 75; fi; echo ok > out', "build", marker],
				outputs: ["out"], cache: {version: "v1"}
			}
			const tree = await exec("compile", {...build, retry, timeout:"10s", queueTimeout:"5s"})
			const cached = await exec("cached", build)
			try { await exec("permanent", {argv:["sh", "-c", "exit 42"], retry}) } catch {}
			try { await exec("no-output", {argv:["sh", "-c", "true"], outputs:["missing"], retry:{attempts:3}}) } catch {}
			return tree.digest === cached.digest
		})
	`)
	store := signalStore(t)
	run := engine.Run{ID: "exec", History: store, Steps: engine.Registry{
		"exec": func(ctx context.Context, payload json.RawMessage) (engine.Result, error) {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(payload, &fields); err != nil || fields["retry"] != nil || fields["timeout"] != nil || fields["queueTimeout"] != nil {
				t.Errorf("unexpected command input: %s (%v)", payload, err)
			}
			return handler(ctx, payload)
		},
	}}
	input, _ := json.Marshal(filepath.Join(dir, "marker"))
	for range 2 {
		if out, err := p.Execute(t.Context(), input, run); err != nil || string(out) != "true" {
			t.Fatalf("exec: %s, %v", out, err)
		}
		run.Steps, run.Resume = nil, true
	}
	nodes := inspect(t, store, run.ID).Nodes
	compiled, cached, permanent, invalid := nodes[1], nodes[2], nodes[3], nodes[4]
	if compiled.Attempts != 2 || compiled.Options.TimeoutMs != 10000 || compiled.Options.QueueTimeoutMs != 5000 ||
		compiled.History[0].Failure.Kind != "process" || *compiled.History[0].Failure.ExitCode != 75 ||
		cached.Cache.Status != "hit" || compiled.Cache.Key != cached.Cache.Key ||
		permanent.Attempts != 1 || *permanent.Failure.ExitCode != 42 ||
		invalid.Attempts != 1 || invalid.Failure.Kind != "invalid-result" {
		t.Fatalf("unexpected exec attempts: %+v", nodes)
	}
}

func TestRetryHandlerFilterAcrossStepAndExtension(t *testing.T) {
	p := compile(t, `
		import { pipeline, extension, step } from "@nebula/sdk"
		const publish = extension("demo.publish", {
			input: String, output: String, retry: {attempts:2, when:{kinds:["handler", "process"], exitCodes:[75]}}
		})
		const read = step("read", {retry:{attempts:3, when:{exitCodes:[75]}}})
		export default pipeline("job", async () => {
			try { await read() } catch {}
			return publish("ok")
		})
	`)
	store := signalStore(t)
	h := engine.Step(func(ctx context.Context, arg any) (any, error) {
		if _, _, n := engine.ObservedAttempt(ctx); n == 1 {
			return nil, errors.New("busy")
		}
		return arg, nil
	})
	run := engine.Run{ID: "handlers", History: store, Steps: engine.Registry{"demo.publish": h, "read": h}}
	if out, err := p.Execute(t.Context(), nil, run); err != nil || string(out) != `"ok"` {
		t.Fatalf("handler: %s, %v", out, err)
	}
	nodes := inspect(t, store, run.ID).Nodes
	if nodes[1].Attempts != 1 || nodes[1].Status != "failed" || nodes[2].Attempts != 2 {
		t.Fatalf("wrong retry selection: %+v", nodes)
	}
}

func TestRetryValidationInVM(t *testing.T) {
	for _, invalid := range []string{
		`step("x", {retry:{attempts:2, jitter:1}})()`,
		`step("x", {retry:{attempts:2, when:{kinds:["timeout"]}}})()`,
		`exec("x", {argv:["x"], retry:{attempts:2, when:{exitCodes:[1.5]}}})`,
		`workspace({}, () => {}, {retry:{attempts:2}})`,
		`workspace({}, ws => ws.exec("x", ["x"], {retry:{attempts:2}}))`,
	} {
		p := compile(t, `
			import { pipeline, step } from "@nebula/sdk"
			import { exec, workspace } from "@nebula/sdk/build"
			export default pipeline("invalid", () => `+invalid+`)`)
		if _, err := p.Run(t.Context(), nil, nil); err == nil || !strings.Contains(err.Error(), "retry") {
			t.Errorf("%s: %v", invalid, err)
		}
	}
}
