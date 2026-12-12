import assert from "node:assert/strict"
import { test } from "node:test"
import { exec, snapshot, type Artifact } from "@nebula/sdk/build"
import { lineCount, log, readText, sha256 } from "@nebula/sdk/steps"
import { mock, simulate } from "@nebula/sdk/testing"
import build from "./build.ts"
import manifest from "./manifest.ts"

test("build uses one source tree and checks each compiled binary", async () => {
  const tree: Artifact = { kind: "tree", digest: "source", size: 10 }
  const result = await simulate(build(), {
    overrides: [
      mock(snapshot, tree),
      mock(exec, (command, { name }) => {
        if (command.outputs) return { ...tree, digest: name }
      }),
    ],
  })

  assert.equal(result.status, "passed")
  assert.equal(result.calls(snapshot).length, 1)
  const commands = result.calls(exec)
  assert.equal(commands.length, 4)
  for (const mode of ["debug", "release"] as const) {
    const compile = commands.find(call => call.name === `build-${mode}`)!
    const check = commands.find(call => call.name === `check-${mode}`)!
    assert.deepEqual(compile.input.input, tree)
    assert.deepEqual(compile.input.argv, ["make", `MODE=${mode}`])
    assert.deepEqual(compile.input.outputs, ["bin/hello"])
    assert.deepEqual(compile.input.cache, { tools: ["cc"] })
    assert.deepEqual(check.input.argv, ["./bin/hello", mode])
    assert.equal(check.input.input?.digest, `build-${mode}`)
    assert.deepEqual(result.output[mode], check.input.input)
  }
})

test("built-in references share one lazy read and retain their argument types", async () => {
  const result = await simulate(manifest({ label: "release" }), {
    overrides: [
      mock(readText, "hello\n"),
      mock(sha256, "fixture digest"),
      mock(lineCount, text => text.trim().split("\n").length),
      mock(log, () => {}),
    ],
  })

  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, { label: "release", digest: "fixture digest", lines: 1 })
  assert.equal(result.calls(readText).length, 1)
  assert.equal(result.calls(sha256)[0].input, "hello\n")
  assert.equal(result.calls(log)[0].input, "release: 1 lines")
})
