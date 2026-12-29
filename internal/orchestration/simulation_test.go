package orchestration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nebula/internal/orchestration"
	"nebula/internal/simulation"
)

func simulationFile(t *testing.T, dir, name, source string) string {
	t.Helper()
	filename := filepath.Join(dir, name)
	if err := os.WriteFile(filename, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	return filename
}

func TestLoadScenario(t *testing.T) {
	dir := t.TempDir()
	simulationFile(t, dir, "rates.ts", `export const rates: number[] = [1, 2, 4]`)
	filename := simulationFile(t, dir, "study.ts", `
		import { scenario } from "@nebula/sdk/simulation"
		import { rates } from "./rates.ts"
		const absent = ["Date", "process", "require", "fetch", "setTimeout", "__nebulaRequest"]
		if (Math.random || absent.some(k => k in globalThis)) throw Error("ambient capabilities")
		export default scenario({
			duration: "1h30m", sweep: rates.map(x => x / 2),
			steps: { upload: { retry: { attempts: 2, delayMs: 1000 } } },
			fleet: { amd: { replicas: 0 } },
			faults: [{ type: "crash", at: "250us", duration: "2s", pool: "amd" }],
			expectations: { failedRuns: 0 }
		})
	`)
	s, err := orchestration.LoadScenario(t.Context(), filename)
	if err != nil {
		t.Fatal(err)
	}
	if s.Duration != 5400000000 || len(s.Sweep) != 3 || s.Sweep[0] != 0.5 ||
		s.Steps["upload"].Retry == nil || s.Steps["upload"].Retry.MaxDelayMs != 36500*24*60*60*1000 ||
		len(s.Faults) != 1 || s.Faults[0].At != 250 || s.Faults[0].Duration != 2000000 ||
		s.Fleet["amd"].Replicas == nil || *s.Fleet["amd"].Replicas != 0 || s.Expectations.FailedRuns == nil {
		t.Fatalf("unexpected scenario: %+v", s)
	}
	if _, err := orchestration.Compile("entry.ts", `import "@nebula/sdk/simulation"; export default () => 1`); err == nil {
		t.Error("scenario module available to normal pipeline execution")
	}
}

func TestLoadScenarioRestrictions(t *testing.T) {
	dir := t.TempDir()
	for _, source := range []string{
		`import "node:fs"; export default {}`,
		`import "@nebula/sdk/testing"; export default {}`,
		`import "../outside.ts"; export default {}`,
		`export default require("./other.ts")`,
		`export default () => ({})`,
		`export default Promise.resolve({})`,
		`export const study = {}`,
		`export default []`,
		`export default { name: null }`,
		`export default { name: "one", name: "two" }`,
		`export default { duration: "1ns" }`,
		`export default { duration: 500 }`,
		`export default { seed: NaN }`,
		`export default { iterations: 3.5 }`,
		`export default { misspelled: undefined }`,
		`export default { fleet: { fast: { replica: 2 } } }`,
		`export default { steps: { build: { multiplier() {} } } }`,
		`export default { flow: "pipeline.ts" }`,
		`Promise.reject("bad"); export default {}`,
	} {
		file := simulationFile(t, dir, "invalid.ts", source)
		if s, err := orchestration.LoadScenario(t.Context(), file); err == nil {
			t.Errorf("accepted %s: %+v", source, s)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	file := simulationFile(t, dir, "loop.ts", `while (true) {} export default {}`)
	if _, err := orchestration.LoadScenario(ctx, file); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("module was not interrupted: %v", err)
	}
}

func advanceFlow(t *testing.T, f simulation.Flow, index int, status, terminal string, names ...string) []simulation.Step {
	t.Helper()
	steps, got, err := f.Advance(index, simulation.Outcome{Status: status})
	if err != nil || got != terminal || len(steps) != len(names) {
		t.Fatalf("advance(%d, %q): steps=%+v terminal=%q err=%v", index, status, steps, got, err)
	}
	for i, name := range names {
		if steps[i].Name != name || len(steps[i].After) != 0 {
			t.Fatalf("expected a ready %q step, got %+v", name, steps[i])
		}
	}
	return steps
}

func TestSimulationFlowBranches(t *testing.T) {
	const dir = "../../examples/simulation/"
	s, err := orchestration.LoadScenario(t.Context(), dir+"scenario.ts")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(dir + "workload.json")
	if err != nil {
		t.Fatal(err)
	}
	var w simulation.Workload
	if err := json.Unmarshal(raw, &w); err != nil {
		t.Fatal(err)
	}
	fixtures, err := os.ReadFile(dir + "fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	factory, err := orchestration.SimulationFlow(t.Context(), dir+"pipeline.ts", fixtures)
	if err != nil {
		t.Fatal(err)
	}
	report, err := simulation.Analyze(t.Context(), &w, s, simulation.Options{Flow: factory})
	if err != nil {
		t.Fatal(err)
	}
	var rebuilt int
	for _, step := range report.Candidate.Steps {
		if step.Name == "rebuild" {
			rebuilt = step.Attempts
		}
	}
	if rebuilt == 0 || report.Candidate.Retries == 0 || report.Candidate.Failed != 0 || len(report.Violations) != 0 {
		t.Fatalf("cache failures should trigger retries and successful rebuilds: %+v", report.Candidate)
	}
	for _, hit := range []bool{false, true} {
		f, err := factory(t.Context(), w.Runs[0])
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(f.Close)
		cache := advanceFlow(t, f, 0, "", "", "cache")[0]
		if cache.DurationUs != 1000000 || cache.Retry == nil || cache.Retry.Attempts != 2 || cache.Retry.DelayMs != 250 {
			t.Fatalf("cache: %+v", cache)
		}
		index := 1
		if !hit {
			wait := advanceFlow(t, f, index, "failed", "", "sleep")[0]
			if !wait.Wait || wait.DurationUs != 1000000 {
				t.Fatalf("sleep: %+v", wait)
			}
			rebuild := advanceFlow(t, f, 2, "passed", "", "rebuild")[0]
			if rebuild.DurationUs != 15000000 || rebuild.TransferUs != 2000000 || rebuild.Recovery != "repeat" ||
				rebuild.Options == nil || rebuild.Options.Requires.Pool != "linux" || rebuild.Options.Resources.Memory != 512<<20 {
				t.Fatalf("rebuild: %+v", rebuild)
			}
			index = 3
		}
		publish := advanceFlow(t, f, index, "passed", "", "publish")[0]
		if publish.Options == nil || publish.Options.Concurrency.Group != "publish:canary" {
			t.Fatalf("publish: %+v", publish)
		}
		if hit {
			advanceFlow(t, f, index+1, "failed", "failed")
		} else {
			advanceFlow(t, f, index+1, "passed", "passed")
		}
	}
}

func TestSimulationFlowNoEffects(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "effect")
	file := simulationFile(t, dir, "pipeline.ts", fmt.Sprintf(`
		import { all, pipeline, step } from "@nebula/sdk"
		import { readText } from "@nebula/sdk/steps"
		import { exec, workspace } from "@nebula/sdk/build"
		const verify = step("verify")
		let runs = 0
		export default pipeline("build", async () => {
			if (++runs !== 1 || typeof process !== "undefined" || Math.random) throw Error()
			const text = readText()
			const [value] = await all([verify(text), exec("write", { argv: ["touch", %q] }), text])
			if (value !== true || await text !== "fake") throw Error()
			await workspace({kind: "tree", digest: "fixture", size: 0}, async ws => {
				await ws.exec("edit", ["touch", %q])
				await ws.snapshot(["effect"])
			})
		})
	`, marker, marker))
	factory, err := orchestration.SimulationFlow(t.Context(), file, json.RawMessage(`{"steps":{
		"readText":{"duration":"10ms","output":"fake"}, "verify":{"duration":"20ms","output":true},
		"exec":{"duration":"1s"}, "edit":{"duration":"2s"}, "workspace.snapshot":{"duration":"30ms"}
	}}`))
	if err != nil {
		t.Fatal(err)
	}
	// The factory captured its entire bundle before any run started.
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		f, err := factory(t.Context(), simulation.Run{Pipeline: "test"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(f.Close)
		first := advanceFlow(t, f, 0, "", "", "readText", "write")
		if first[1].Handler != "exec" || first[1].DurationUs != 1000000 {
			t.Fatal(first)
		}
		advanceFlow(t, f, 2, "passed", "")
		advanceFlow(t, f, 1, "passed", "", "verify")
		exec := advanceFlow(t, f, 3, "passed", "", "edit")[0]
		snapshot := advanceFlow(t, f, 4, "passed", "", "snapshot")[0]
		if exec.Handler != "workspace.exec" || exec.Workspace == 0 || snapshot.Workspace != exec.Workspace {
			t.Fatalf("workspace affinity lost: %+v %+v", exec, snapshot)
		}
		advanceFlow(t, f, 5, "passed", "passed")
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("command touched the filesystem: %v", err)
	}
}

func TestSimulationFlowInputAndCancellation(t *testing.T) {
	file := simulationFile(t, t.TempDir(), "pipeline.ts", `
		import { pipeline, input, sleep } from "@nebula/sdk"
		export default pipeline("timer", ({ delay }) => sleep(delay), {
			inputs: { delay: input.number({ default: 42 }) },
		})
	`)
	if _, err := orchestration.SimulationFlow(t.Context(), file, json.RawMessage(`{"input":{"delay":false}}`)); err == nil {
		t.Fatal("accepted invalid typed input")
	}
	factory, err := orchestration.SimulationFlow(t.Context(), file, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f, err := factory(ctx, simulation.Run{})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if step := advanceFlow(t, f, 0, "", "", "sleep")[0]; !step.Wait || step.DurationUs != 42000 {
		t.Fatal(step)
	}
	if _, _, err := f.Advance(2, simulation.Outcome{Status: "passed"}); err == nil {
		t.Fatal("accepted completion for a nonexistent step")
	}
	cancel()
	if _, _, err := f.Advance(1, simulation.Outcome{Status: "passed"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled flow: %v", err)
	}
}

func TestSimulationFlowErrors(t *testing.T) {
	dir := t.TempDir()
	file := simulationFile(t, dir, "invalid.ts", `export default () => {}`)
	for _, fixtures := range []string{
		``, `null`, `{} {}`, `{"steps":null}`, `{"steps":{"a":{"duration":"-1s"}}}`, `{"steps":{"a":{}}}`,
		`{"step":{}}`, `{"steps":{"a":{"duration":"1s","transfer":"2s"}}}`,
		`{"steps":{"a":{"duration":"1s","handler":"exec"}}}`,
	} {
		if _, err := orchestration.SimulationFlow(t.Context(), file, json.RawMessage(fixtures)); err == nil {
			t.Errorf("accepted malformed fixtures %s", fixtures)
		}
	}
	for _, tc := range []struct{ source, want string }{
		{`import { step } from "@nebula/sdk"; export default () => step("send")()`, "missing simulation fixture"},
		{`import { child, pipeline } from "@nebula/sdk"; const other = pipeline("other", () => 0); export default () => child(other)`, "does not support child"},
		{`import { signal } from "@nebula/sdk/events"; export default () => signal("ok", v => v)({ key: "a", timeout: 1 })`, "does not support signal"},
		{`import { environment } from "@nebula/sdk"; import { exec } from "@nebula/sdk/build"; export default () => exec("x", { environment: environment("app", { image: "app" }), argv: ["x"] })`, "execution environment"},
		{`import { pipeline } from "@nebula/sdk"; export default pipeline("x", () => 1, { concurrency: { group: "prod" } })`, "run concurrency groups"},
		{`export default () => new Promise(() => {})`, "stalled"},
	} {
		file := simulationFile(t, dir, "unsupported.ts", tc.source)
		factory, err := orchestration.SimulationFlow(t.Context(), file, nil)
		if err != nil {
			t.Fatal(err)
		}
		f, err := factory(t.Context(), simulation.Run{})
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = f.Advance(0, simulation.Outcome{})
		f.Close()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("expected %q, got %v", tc.want, err)
		}
	}
}
