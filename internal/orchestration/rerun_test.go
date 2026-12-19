package orchestration_test

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"

	"nebula/internal/engine"
)

// Publication uses exactly the same bytes on both runs. Only the control
// dependency on the selected check can tell the planner to repeat it.
func TestSelectiveRerunPreservesGates(t *testing.T) {
	const entry = `pipeline("release", release)`
	for _, tc := range []struct{ name, checks, entry string }{
		{"sequential", `await lint(image); await unit(image)`, entry},
		{"all", `await all([unit(image), lint(image)])`, entry},
		{"named", `await all({ unit: unit(image), lint: lint(image) })`, entry},
		{"settled", `await settled({ unit: unit(image), lint: lint(image) })`, entry},
		{"map", `await map([unit, lint], {concurrency: 1}, check => check(image))`, entry},
		{"mapSettled", `await mapSettled([unit, lint], {concurrency: 2}, check => check(image))`, entry},
		{"plain", `await lint(image); await unit(image)`, `release`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := compile(t, `
				import { all, map, mapSettled, pipeline, settled, step } from "@nebula/sdk"
				const build = step("build"), unit = step("unit"), lint = step("lint"), publish = step("publish")
				async function release() {
					const image = build("v1")
					`+tc.checks+`
					return publish(await image)
				}
				export default `+tc.entry+`
			`)
			store := signalStore(t)
			ctx := t.Context()
			var publishes atomic.Int32
			echo := engine.Step(func(_ context.Context, v string) (string, error) { return v, nil })
			run := engine.Run{ID: "original", History: store, Parallelism: 1, Steps: engine.Registry{
				"build": echo, "unit": echo, "lint": echo,
				"publish": engine.Step(func(_ context.Context, v string) (string, error) {
					publishes.Add(1)
					return v, nil
				}),
			}}
			execute := func(want int32) {
				t.Helper()
				out, err := p.Execute(ctx, json.RawMessage("null"), run)
				if err != nil || string(out) != `"v1"` || publishes.Load() != want {
					t.Fatalf("%s: output %s, publishes %d, error %v", run.ID, out, publishes.Load(), err)
				}
			}
			execute(1)
			events, err := store.Load(ctx, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			req := engine.Rerun{Source: run.ID, Mode: "selected"}
			for _, n := range inspect(t, store, run.ID).Nodes {
				if n.Name == "unit" {
					req.Steps = []engine.ID{n.ID}
				}
			}
			plan, err := engine.PlanRerun(ctx, req, events, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range plan.Decisions {
				if (d.Action == "run") != (d.Name == "unit" || d.Name == "publish") {
					t.Fatalf("unexpected plan: %+v", plan.Decisions)
				}
			}
			run.ID, run.Rerun = "again", &plan.Rerun
			execute(2)
			for _, n := range inspect(t, store, run.ID).Nodes {
				if n.Kind == "step" && (n.ReusedFrom != 0) != (n.Name == "build" || n.Name == "lint") {
					t.Fatalf("unexpected execution: %+v", n)
				}
			}
			run.Resume, run.Rerun, run.Steps = true, nil, nil
			execute(2)
		})
	}
}
