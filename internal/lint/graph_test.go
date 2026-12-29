package lint

import (
	"slices"
	"testing"
)

func TestCapturedGraph(t *testing.T) {
	ds, rs := AnalyzeSources(map[string]string{
		"main.ts": `import {map} from "@nebula/sdk"
import run, {digest, other, handlers} from "./api.ts"
export async function plan(items) {
  await map(items, {concurrency: 2}, digest)
  await run("test")
  await handlers.job("test")
  return other()
}
function shadow(run) { return run() }`,
		"api.ts": `export {job as default} from "helpers"
export * as handlers from "helpers"
export {sha256 as digest} from "@nebula/sdk/steps"
export {other} from "./cycle.ts"`,
		"cycle.ts":                      `export {other} from "./api.ts"`,
		"node_modules/.exports/helpers": "./index.js",
		"node_modules/helpers/index.js": `import {step} from "@nebula/sdk"
export {send as job}
const send = step("test.send")`,
	})
	if len(ds) != 1 || ds[0].Code != "NB1010" || ds[0].File != "main.ts" || ds[0].Line != 4 {
		t.Fatalf("diagnostics: %+v", ds)
	}
	want := []Requirement{{Handler: "test.send", Line: 5, Column: 9}, {Handler: "test.send", Line: 6, Column: 9}}
	if len(rs) != 1 || !slices.Equal(rs["main.ts"], want) {
		t.Fatalf("requirements: %+v", rs)
	}
}

func TestCapturedGraphDoesNotGuess(t *testing.T) {
	ds, rs := AnalyzeSources(map[string]string{
		"main.ts": `import {job} from "helpers"
import {dynamic, wrapper, mutable} from "./helpers.ts"
export const plan = () => [job(), dynamic(), wrapper(), mutable()]`,
		// No captured package export. Don't infer one from a file name.
		"node_modules/helpers/index.js": `import {step} from "@nebula/sdk"; export const job = step("test.guessed")`,
		"helpers.ts": `import {step} from "@nebula/sdk"
export const dynamic = step(name)
export const wrapper = () => step("test.wrapped")
export let mutable = step("test.mutable")`,
	})
	if len(ds)+len(rs) != 0 {
		t.Fatalf("diagnostics: %+v, requirements: %+v", ds, rs)
	}
}
