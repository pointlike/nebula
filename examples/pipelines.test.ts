import assert from "node:assert/strict"
import { test } from "node:test"
import { exec, snapshot, type Artifact } from "@nebula/sdk/build"
import { log } from "@nebula/sdk/steps"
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

test("the release manifest uses one version for both platforms", async () => {
  const result = await simulate(manifest({ version: "2.1" }), { overrides: [mock(log, undefined)] })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, { linux: "app-v2.1-linux-x64.tar.gz", mac: "app-v2.1-mac-arm64.tar.gz" })
  const messages = result.calls(log).map(call => call.input)
  assert.equal(messages.pop(), "Manifest ready")
  assert.deepEqual(messages.sort(), ["Planned app-v2.1-linux-x64.tar.gz", "Planned app-v2.1-mac-arm64.tar.gz"])
})
