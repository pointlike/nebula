import assert from "node:assert/strict"
import { test } from "node:test"
import { exec, snapshot } from "@nebula/sdk/build"
import { assertCalls, assertDependsOn, fixtureMocks, simulate } from "@nebula/sdk/testing"
import build from "./build.ts"
import fixtures from "./fixtures.json" with { type: "json" }

test("the smoke test runs the compiled artifact", async () => {
  const result = await simulate(build(), { overrides: fixtureMocks(fixtures) })
  assert.equal(result.status, "passed")
  assertCalls(result, snapshot, [["."]])

  const [compile, smoke] = result.calls(exec)
  assertDependsOn(result, smoke, compile, "data")
  assert.deepEqual(compile.input.input, fixtures.steps.snapshot.output)
  assert.deepEqual(compile.input.outputs, ["hello"])
  assert.deepEqual(smoke.input.input, fixtures.steps.compile.output)
  assert.deepEqual(smoke.input.argv, ["./hello"])
  assert.deepEqual(result.output, fixtures.steps.compile.output)
})
