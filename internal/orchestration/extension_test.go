package orchestration_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/fstest"

	"nebula/internal/engine"
	"nebula/internal/orchestration"
	"nebula/internal/simulation"
)

func TestExtensionPackageValidationAndReplay(t *testing.T) {
	p, err := orchestration.CompileFS(fstest.MapFS{
		"job.ts": {Data: []byte(`
			import { pipeline } from "@nebula/sdk"
			import { deploy } from "@acme/release"
			export default pipeline("release", async service => {
				deploy(null)
				const task = deploy(service)
				return [await task, await task]
			})`)},
		"node_modules/@acme/release/package.json": {Data: []byte(`{"exports":{"nebula":"./index.ts"}}`)},
		"node_modules/@acme/release/index.ts": {Data: []byte(`
			import { extension } from "@nebula/sdk"
			export const deploy = extension("acme.deploy", {
				input(value) {
					if (typeof value !== "string") throw Error("bad service")
					return value.trim()
				},
				output(value) {
					if (typeof value !== "string") throw Error("bad receipt")
					return value.trim()
				},
				concurrency: {group: name => "deploy:" + name, limit: 1},
				retry: {attempts: 3}, recovery: "repeat",
			})`)},
	}, "job.ts")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, input, failure, stepStatus string
		response                         any
		attempts                         int
	}{
		{"valid", `" api "`, "", "passed", " ok ", 1},
		{"invalid input", `null`, "bad service", "failed", nil, 0},
		{"invalid output", `" api "`, "bad receipt", "passed", 42, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := signalStore(t)
			var calls int
			run := engine.Run{History: store, ID: "release", Steps: engine.Registry{
				"acme.deploy": engine.Step(func(_ context.Context, service string) (any, error) {
					calls++
					if service != "api" {
						t.Errorf("unexpected payload: %q", service)
					}
					return tc.response, nil
				}),
			}}
			for range 2 {
				out, err := p.Execute(t.Context(), json.RawMessage(tc.input), run)
				if tc.failure != "" {
					if err == nil || !strings.Contains(err.Error(), tc.failure) {
						t.Fatalf("expected %q, got %v", tc.failure, err)
					}
				} else if err != nil || string(out) != `["ok","ok"]` {
					t.Fatalf("output %s, error %v", out, err)
				}
				run.Resume, run.Steps = true, nil
			}
			trace := inspect(t, store, run.ID)
			if len(trace.Nodes) != 2 || calls != tc.attempts {
				t.Fatalf("calls=%d, nodes=%+v", calls, trace.Nodes)
			}
			n := trace.Nodes[1]
			if n.Name != "acme.deploy" || n.Kind != "step" || n.Status != tc.stepStatus || n.Attempts != tc.attempts {
				t.Fatalf("unexpected step: %+v", n)
			}
			if calls > 0 && (n.Options == nil || n.Options.Concurrency.Group != "deploy:api" ||
				n.Retry == nil || n.Retry.Attempts != 3 || n.Recovery != "repeat") {
				t.Fatalf("lost scheduling or retry options: %+v", n)
			}
		})
	}
}

func TestExtensionSimulationFixture(t *testing.T) {
	file := simulationFile(t, t.TempDir(), "job.ts", `
		import { extension, pipeline } from "@nebula/sdk"
		const deploy = extension("acme.deploy", {
			input: String,
			output(value) {
				if (typeof value !== "string") throw Error("bad receipt")
				return value
			},
			retry: {attempts: 3},
		})
		export default pipeline("release", () => deploy("api"))
	`)
	fixtures := json.RawMessage(`{"steps":{"acme.deploy":{"duration":"30s","output":42}}}`)
	factory, err := orchestration.SimulationFlow(t.Context(), file, fixtures)
	if err != nil {
		t.Fatal(err)
	}
	flow, err := factory(t.Context(), simulation.Run{})
	if err != nil {
		t.Fatal(err)
	}
	defer flow.Close()
	step := advanceFlow(t, flow, 0, "", "", "acme.deploy")[0]
	if step.Handler != "acme.deploy" || step.DurationUs != 30_000_000 {
		t.Fatalf("unexpected simulated step: %+v", step)
	}
	// A successful attempt with an invalid receipt fails the flow immediately.
	advanceFlow(t, flow, 1, "passed", "failed")
}
