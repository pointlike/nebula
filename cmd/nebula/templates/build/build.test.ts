import assert from "node:assert/strict"
import { test } from "node:test"
import { exec, snapshot, type Artifact } from "@nebula/sdk/build"
import { assertDependsOn, mock, simulate } from "@nebula/sdk/testing"
import build from "./build.ts"

test("the smoke test runs the compiled artifact", async () => {
  const source: Artifact = { kind: "tree", digest: "source", size: 100 }
  const binary: Artifact = { kind: "tree", digest: "binary", size: 1024 }
  const result = await simulate(build(), {
    overrides: [
      mock(snapshot, source),
      mock(exec, command => { if (command.outputs) return binary }),
    ],
  })

  assert.equal(result.status, "passed")
  const [compile, smoke] = result.calls(exec)
  assertDependsOn(result, smoke, compile, "data")
  assert.deepEqual(compile.input.input, source)
  assert.deepEqual(smoke.input.input, binary)
  assert.deepEqual(smoke.input.argv, ["./hello"])
  assert.deepEqual(result.output, binary)
})
