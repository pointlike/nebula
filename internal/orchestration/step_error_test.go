package orchestration_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/orchestration"
	"nebula/internal/scheduler"
	"nebula/internal/simulation"
)

type stepExit int

func (e stepExit) Error() string { return "busy" }
func (e stepExit) ExitCode() int { return int(e) }

func TestStepErrorReplay(t *testing.T) {
	p := compile(t, `
		import { pipeline, step, isStepError, StepError } from "@nebula/sdk"
		import { exec } from "@nebula/sdk/build"
		async function inspect(task) {
			try { await task } catch (e) {
				if (!isStepError(e) || !(e instanceof StepError) || !(e instanceof Error)) throw e
				if (typeof e.stack !== "string" || JSON.stringify(e) !== "{}" || "cache" in e) throw Error("unexpected error data")
				return [e.kind, e.step, e.attempt, "exitCode" in e, e.exitCode, String(e)]
			}
		}
		export default pipeline("demo", async () => [
			await inspect(exec("compile", {argv:["make"], recovery:"repeat", retry:{attempts:2, when:{exitCodes:[75]}}})),
			await inspect(step("read")()),
			await inspect(step("decode")()),
			await inspect(step("encode")()),
			await inspect(step("slow", {timeout: 50})()),
		])
	`)
	run := engine.Run{ID: "typed-errors", History: signalStore(t), Steps: engine.Registry{
		"exec": func(ctx context.Context, _ json.RawMessage) (engine.Result, error) {
			_, _, attempt := engine.ObservedAttempt(ctx)
			switch attempt {
			case 1:
				return engine.Result{}, engine.ErrOutcomeLost
			case 2:
				return engine.Result{}, stepExit(75)
			default:
				return engine.Result{Cache: &engine.CacheInfo{Key: "private"}}, stepExit(42)
			}
		},
		"read": engine.Step(func(context.Context, any) (any, error) {
			return nil, errors.New("exit status 75")
		}),
		"decode": engine.Step(func(context.Context, any) (any, error) {
			return nil, engine.InvalidInput(errors.New("bad argument"))
		}),
		"encode": func(context.Context, json.RawMessage) (engine.Result, error) {
			return engine.Result{}, nil
		},
		"slow": func(ctx context.Context, _ json.RawMessage) (engine.Result, error) {
			<-ctx.Done()
			return engine.Result{}, ctx.Err()
		},
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	const want = `[["process","compile",3,true,42,"Error: compile: busy"],` +
		`["handler","read",1,false,null,"Error: read: exit status 75"],` +
		`["invalid-input","decode",1,false,null,"Error: decode: bad argument"],` +
		`["invalid-result","encode",1,false,null,"Error: encode: invalid JSON result"],` +
		`["timeout","slow",1,false,null,"Error: slow: step timeout: context deadline exceeded"]]`
	for range 2 {
		out, err := p.Execute(ctx, nil, run)
		if err != nil || string(out) != want {
			t.Fatalf("resume=%t: %s (%v)", run.Resume, out, err)
		}
		run.Resume, run.Steps = true, nil
	}
}

func TestStepErrorQueueTimeout(t *testing.T) {
	p := compile(t, `
		import { step, isStepError } from "@nebula/sdk"
		export default async () => {
			try { await step("wait", {queueTimeout: 1})() }
			catch (error) {
				if (!isStepError(error)) throw error
				return [error.kind, error.step, error.attempt, error.message]
			}
		}
	`)
	s := scheduler.New(scheduler.Config{})
	if err := s.Begin("queue", scheduler.Policy{}); err != nil {
		t.Fatal(err)
	}
	defer s.End("queue")
	run := engine.Run{ID: "queue", History: signalStore(t), Scheduler: s, Steps: engine.Registry{
		"wait": engine.Step(func(context.Context, any) (any, error) { t.Error("unexpected execution"); return nil, nil }),
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for range 2 {
		out, err := p.Execute(ctx, nil, run)
		if err != nil || string(out) != `["queue-timeout","wait",0,"wait: queue timeout waiting for capacity"]` {
			t.Fatalf("resume=%t: %s (%v)", run.Resume, out, err)
		}
		run.Resume, run.Steps, run.Scheduler = true, nil, nil
	}
}

func TestStepErrorChildBoundary(t *testing.T) {
	p := compile(t, `
		import { child, isStepError, pipeline, settled, step } from "@nebula/sdk"
		const leaf = pipeline("leaf", () => step("read")())
		export default pipeline("root", async () => {
			const [inline, separate] = await settled([leaf(), child(leaf)])
			return [isStepError(inline.error), isStepError(separate.error), String(separate.error)]
		})
	`)
	out, err := p.Run(t.Context(), nil, engine.Registry{
		"read": engine.Step(func(context.Context, any) (any, error) { return nil, errors.New("offline") }),
	})
	if err != nil || string(out) != `[true,false,"Error: leaf: pipeline failed: Error: read: offline"]` {
		t.Fatalf("%s (%v)", out, err)
	}
}

func TestStepErrorSimulationFlow(t *testing.T) {
	file := simulationFile(t, t.TempDir(), "job.ts", `
		import { pipeline, step, isStepError } from "@nebula/sdk"
		async function expect(task, kind, attempt, code) {
			try { await task } catch (e) {
				if (isStepError(e) && e.kind === kind && e.attempt === attempt && e.exitCode === code) return
				throw e
			}
			throw Error("missing failure")
		}
		export default pipeline("job", async () => {
			await expect(step("compile", {retry:{attempts:2}})(), "process", 2, 75)
			await expect(step("slow", {timeout:1})(), "timeout", 1)
			await expect(step("blocked", {queueTimeout:1, requires:{labels:["gpu"]}})(), "queue-timeout", 0)
		})
	`)
	factory, err := orchestration.SimulationFlow(t.Context(), file, json.RawMessage(`{"steps":{
		"compile":{"duration":"1ms"}, "slow":{"duration":"2ms"}, "blocked":{"duration":"1ms"}
	}}`))
	if err != nil {
		t.Fatal(err)
	}
	w := simulation.Workload{
		Version: simulation.Version, DurationUs: 10000, Runs: []simulation.Run{{Pipeline: "job"}},
		Agents: []scheduler.Agent{{ID: "host", Handlers: []string{"*"}, MaxConcurrent: 1}},
	}
	scenario := simulation.Scenario{Faults: []simulation.Fault{{Type: "failure", Step: "compile", ExitCode: new(75)}}}
	report, err := simulation.Analyze(t.Context(), &w, scenario, simulation.Options{Flow: factory})
	if err != nil || report.Candidate.Passed != 1 || report.Candidate.Attempts != 3 {
		t.Fatalf("%+v (%v)", report.Candidate, err)
	}
}
