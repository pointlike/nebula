package orchestration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"nebula/internal/engine"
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
