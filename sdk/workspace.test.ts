import assert from "node:assert/strict"
import { test } from "node:test"
import { all, isStepError, pipeline, type Task } from "@nebula/sdk"
import { snapshot, workspace, type Artifact, type Workspace } from "@nebula/sdk/build"
import { mock, simulate, type Invocation } from "@nebula/sdk/testing"
import build from "../examples/workspace.ts"

const tree: Artifact = { kind: "tree", digest: "source", size: 10 }

test("sibling builds share the source and keep each stage in its own scope", async () => {
  const result = await simulate(build(), {
    overrides: [
      mock(snapshot, tree),
      mock(workspace.exec, ({ input, argv }, { name }) => {
        assert.deepEqual(input, tree)
        const [stage, mode] = name.split("-")
        assert.equal(argv[0], stage === "check" ? "./bin/hello" : "make")
        assert.equal(argv[1], stage === "check" ? mode : stage)
      }),
      mock(workspace.snapshot, ({ paths }, { id }) => {
        assert.deepEqual(paths, ["bin/hello"])
        return { ...tree, digest: `output:${id}` }
      }),
    ],
  })

  assert.equal(result.status, "passed")
  assert.equal(result.calls(snapshot).length, 1)
  assert.equal(result.calls(workspace.exec).length, 8)
  const outputs = result.calls(workspace.snapshot)
  assert.equal(outputs.length, 2)
  const scopes = result.trace.filter(row => row.handler === "workspace")
  assert.equal(scopes.length, 2)
  for (const [i, mode] of (["debug", "release"] as const).entries()) {
    const scope = scopes[i]
    assert.deepEqual(scope.data, [result.calls(snapshot)[0].id])
    const stages: Invocation[] = result.trace.filter(row => row.parent === scope.id)
    assert.deepEqual(stages.map(row => row.name), [
      `configure-${mode}`, `compile-${mode}`, `link-${mode}`, `check-${mode}`, "snapshot",
    ])
    for (let j = 1; j < stages.length; j++) assert.deepEqual(stages[j].control, [stages[j - 1].id])
    assert.deepEqual(result.output[mode], outputs.find(row => row.id === stages[4].id)?.output)
  }
})

test("demand is lazy, shared within a simulation and fresh across simulations", async () => {
  const root = pipeline("plan", async () => {
    workspace(snapshot("."), ws => ws.exec("unused", ["make"]))
    return workspace(tree, async ws => {
      ws.exec("unused", ["make"])
      const task = ws.exec("once", ["make"])
      await all([task, task])
      return ws.snapshot(["out"])
    })
  })()
  const run = (digest: string) => simulate(root, {
    overrides: [mock(workspace.exec, undefined), mock(workspace.snapshot, { ...tree, digest })],
  })
  const results = await Promise.all([run("first"), run("second")])
  for (const [i, result] of results.entries()) {
    assert.equal(result.status, "passed")
    assert.equal(result.output.digest, i ? "second" : "first")
    assert.deepEqual(result.calls(workspace.exec).map(call => call.name), ["once"])
    assert.equal(result.calls(snapshot).length, 0)
  }
})

test("a failed command is observable and recoverable in the same scope", async () => {
  const result = await simulate(workspace(tree, async ws => {
    try {
      await ws.exec("check", ["false"])
    } catch (error) {
      assert.ok(isStepError(error) && error.step === "check" && error.kind === "handler")
      assert.match(String(error), /check: broken/)
      return ws.snapshot(["failure.log"])
    }
    throw Error("expected failure")
  }), {
    overrides: [mock(workspace.exec, new Error("broken")), mock(workspace.snapshot, tree)],
  })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, tree)
  assert.equal(result.calls(workspace.exec)[0].status, "failed")
  assert.deepEqual(result.calls(workspace.snapshot)[0].input.paths, ["failure.log"])
  assert.deepEqual(result.trace[2].control, [result.trace[1].id])
})

test("operations reject overlap and handles cannot escape the scope", async () => {
  const overlap = await simulate(workspace(tree, ws => all([
    ws.exec("write", ["make"]), ws.snapshot(["out"]),
  ])), { overrides: [mock(workspace.exec, undefined), mock(workspace.snapshot, tree)] })
  assert.equal(overlap.status, "failed")
  assert.match(String(overlap.error), /Overlapping workspace operations/)
  assert.equal(overlap.calls(workspace.exec).length, 0)
  assert.equal(overlap.calls(workspace.snapshot).length, 0)

  let leaked!: Workspace
  let deferred!: Task<void>
  let finished!: Task<void>
  const result = await simulate(pipeline("leak", async () => {
    await workspace(tree, async ws => {
      leaked = ws
      deferred = ws.exec("deferred", ["make"])
      finished = ws.exec("finished", ["make"])
      await finished
    })
    assert.throws(() => leaked.snapshot(["out"]), /escape/)
    await assert.rejects(async () => await deferred, /escape/)
    await assert.rejects(async () => await finished, /escape/)
  })(), { overrides: [mock(workspace.exec, undefined)] })
  assert.equal(result.status, "passed")
  assert.equal(result.calls(workspace.exec).length, 1)
  for (const task of [workspace(tree, ws => ws), workspace(tree, ws => ({ ws }))]) {
    const escaped = await simulate<unknown>(task)
    assert.equal(escaped.status, "failed")
    assert.match(String(escaped.error), /escape/)
  }
})

test("returning with a detached workspace operation fails before invoking its mock", async () => {
  const task = workspace(tree, async ws => {
    void Promise.resolve(ws.exec("detached", ["make"]))
    return "done"
  })
  const result = await simulate(task, { overrides: [mock(workspace.exec, undefined)] })
  assert.equal(result.status, "failed")
  assert.match(String(result.error), /unjoined work/)
  assert.equal(result.calls(workspace.exec).length, 0)
})

test("a catch branch cannot dispatch a detached workspace write", async () => {
  const task = pipeline("outer", async () => {
    try {
      await workspace(tree, async ws => {
        void Promise.resolve(ws.exec("detached", ["make"])).catch(() => {})
        await Promise.resolve()
      })
    } catch {
      return snapshot(".")
    }
  })()
  const result = await simulate(task, { overrides: [mock(workspace.exec, undefined), mock(snapshot, tree)] })
  assert.equal(result.status, "failed")
  assert.match(String(result.error), /unjoined work/)
  assert.equal(result.calls(workspace.exec).length, 0)
  assert.equal(result.calls(snapshot).length, 0)
})

function verifyTypes() {
  const fromTask: Task<Artifact> = workspace(snapshot("."), ws => ws.snapshot(["out"]))
  const direct: Task<void> = workspace(tree, ws => ws.exec("compile", ["make"]))
  const value: Task<number> = workspace(tree, async () => 42)
  // @ts-expect-error a snapshot requires a nonempty selection
  workspace(tree, ws => ws.snapshot([]))
  // @ts-expect-error a workspace input is a tree, not a local directory
  workspace(".", () => {})
  // @ts-expect-error workspace commands cannot request caching or implicit outputs
  workspace(tree, ws => ws.exec("build", { argv: ["make"], outputs: ["out"] }))
  // @ts-expect-error mocks get an artifact reference, not a task
  mock(workspace.exec, command => command.input.then)
  // @ts-expect-error snapshots must return an artifact
  mock(workspace.snapshot, () => "out")
  return { fromTask, direct, value }
}
