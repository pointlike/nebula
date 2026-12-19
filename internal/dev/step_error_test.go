package dev

import (
	"testing"

	"nebula/internal/engine"
	"nebula/internal/orchestration"
)

func TestStepErrorFixtures(t *testing.T) {
	p, err := orchestration.Compile("job.ts", `
		import { pipeline, step, isStepError } from "@nebula/sdk"
		import { exec } from "@nebula/sdk/build"
		async function inspect(task) {
			try { await task } catch (e) {
				if (!isStepError(e)) throw e
				return [e.kind, e.step, e.attempt, e.exitCode]
			}
		}
		export default pipeline("job", async () => [
			await inspect(exec("build", {argv:["make"], retry:{attempts:2}})),
			await inspect(step("read")()),
			await inspect(step("slow", {timeout:10, retry:{attempts:3}})()),
		])
	`)
	if err != nil {
		t.Fatal(err)
	}
	fixtures, err := ParseFixtures([]byte(`{"steps":{"build":[{"error":"retry"},{"error":"bad","exitCode":42}],"read":{"error":"exit status 42"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	report, err := Run(t.Context(), p, Options{Fixtures: fixtures, Auto: true, Overrides: map[engine.ID][]Reply{
		4: {{AtMs: 20, Output: []byte("null")}},
	}})
	if err != nil || string(report.Output) != `[["process","build",2,42],["handler","read",1,null],["timeout","slow",1,null]]` {
		t.Fatalf("%s (%v)", report.Output, err)
	}
}
