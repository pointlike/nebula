import assert from "node:assert/strict"
import { test } from "node:test"
import { all, child, pipeline, settled, step } from "@nebula/sdk"
import { exec, snapshot, workspace, type Artifact } from "@nebula/sdk/build"
import {
  artifact, assertCalls, assertChildRuns, assertDependsOn, fixtureMocks, mock, mockBuild, mockChild, mockSet, mockWorkspace, simulate,
  type Fixture, type FixtureFile, type Override,
} from "@nebula/sdk/testing"

const source = artifact("source", 100)
const compile = pipeline("compile", (input: Artifact) =>
  exec("build", { input, argv: ["make"], outputs: ["bin"] }))
const release = pipeline("release", () => workspace(compile(snapshot("src")), async ws => {
  await ws.exec("build", ["make", "package"])
  return ws.snapshot(["dist"])
}))
const build: Fixture<typeof exec> = ({ input, argv }, { name }) => artifact(`${input?.digest}:${name}:${argv[0]}`)
const defaults = mockSet(
  mockBuild({ snapshot: source, exec: { build } }),
  mockWorkspace({
    exec: {
      build({ input, argv }) {
        assert.deepEqual(argv, ["make", "package"])
        assert.equal(input.kind, "tree")
      },
    },
    snapshot: async ({ input, paths }) => artifact(`${input.digest}:${paths[0]}`),
  }),
)

test("snapshot fixtures receive each requested directory and shared tasks run once", async () => {
  const api = snapshot("apps/api")
  const result = await simulate(all([api, snapshot("."), api, snapshot("apps/web")]), {
    overrides: mockBuild({ snapshot: path => artifact(path) }),
  })
  assert.equal(result.status, "passed")
  assertCalls(result, snapshot, [["apps/api"], ["."], ["apps/web"]])
  assert.deepEqual(result.output.map(tree => tree.digest), ["apps/api", ".", "apps/api", "apps/web"])
})

test("a nested pipeline can run directly or inline with the same typed fixtures", async () => {
  const direct = await simulate(compile(source), { overrides: defaults })
  assert.equal(direct.status, "passed")
  assert.equal(direct.output.digest, "source:build:make")
  assertCalls(direct, exec, [[{ input: source, argv: ["make"], outputs: ["bin"] }]])
  assertCalls(direct, workspace.exec, 0)

  const result = await simulate(release(), { overrides: defaults })
  assert.equal(result.status, "passed")
  assert.equal(result.output.digest, "source:build:make:dist")
  assertDependsOn(result, compile, snapshot, "data")
  assertDependsOn(result, "workspace", compile, "data")
  assertCalls(result, workspace.exec, [[{ input: direct.output, argv: ["make", "package"] }]])
  assertCalls(result, workspace.snapshot, [[{ input: direct.output, paths: ["dist"] }]])

  const replaced = await simulate(release(), {
    overrides: mockSet(defaults, mockBuild({ exec: { build: artifact("custom") } })),
  })
  assert.equal(replaced.status, "passed")
  assert.equal(replaced.output.digest, "custom:dist")
})

test("named commands layer individually, default results are explicit and void commands return no tree", async () => {
  const commands = mockBuild({ exec: { build: artifact("debug"), lint: undefined }, defaultExec: artifact("fallback") })
  const task = all([
    compile(source), exec("other", { argv: ["cc"], outputs: ["out"] }),
    exec("lint", { argv: ["lint"] }), exec("test", { argv: ["test"] }),
  ])
  const result = await simulate(task, {
    overrides: mockSet(commands, mockBuild({ exec: { build: artifact("release") } })),
  })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, [artifact("release"), artifact("fallback"), null, null])
  await assert.rejects(simulate(task, { overrides: [...commands, ...mockBuild({ exec: { lint: undefined } })] }),
    /Duplicate mock.*exec.*lint/)

  const recovered = await simulate(workspace(source, async ws => {
    try { await ws.exec("fail", ["false"]) } catch { return ws.exec("recover", ["fix"]) }
  }), { overrides: mockWorkspace({ exec: { fail: Error("oops") }, defaultExec: undefined }) })
  assert.equal(recovered.status, "passed")
  assert.deepEqual(recovered.calls(workspace.exec).map(call => call.status), ["failed", "passed"])
})

test("unknown commands and absent output trees fail outside orchestration catch", async () => {
  const task = settled([compile(source)])
  const unknown = await simulate(task, { overrides: mockBuild({ exec: { other: undefined } }) })
  assert.equal(unknown.status, "failed")
  assert.match(String(unknown.error), /No mock.*exec.*build/)
  assertCalls(unknown, exec, 0)
  const missing = await simulate(task, { overrides: mockBuild({ exec: { build: undefined } }) })
  assert.equal(missing.status, "failed")
  assert.match(String(missing.error), /Missing output artifact.*build/)

  const scoped = await simulate(release(), {
    overrides: mockBuild({ snapshot: source, defaultExec: artifact("out") }),
  })
  assert.equal(scoped.status, "failed")
  assert.match(String(scoped.error), /No mock.*workspace\.exec.*build/)
})

test("JSON replies prefer display names, including shared names across handlers, then fall back to the handler", async () => {
  const data = {
    input: { revision: "v1" },
    steps: {
      snapshot: [{ output: source }, { output: artifact("package") }],
      build: [{ output: artifact("bin") }, { output: null }],
      exec: { error: "wrong dispatch" },
      "workspace.exec": { error: "wrong dispatch" },
      "workspace.snapshot": { error: "wrong dispatch" },
    },
    children: { release: { missing: true } },
    signals: { ready: { timeout: true } },
  } satisfies FixtureFile
  const overrides: Override[] = fixtureMocks(JSON.parse(JSON.stringify(data)))
  const task = release()
  const run = () => simulate(task, { overrides })
  for (const result of [...await Promise.all([run(), run()]), await run()]) {
    assert.equal(result.status, "passed")
    assert.equal(result.output.digest, "package")
    assert.equal(result.calls(workspace.exec)[0].input.input.digest, "bin")
  }

  const fallback = await simulate(workspace(compile(source), async ws => {
    await ws.exec("check", ["test"])
    return ws.snapshot(["out"])
  }), { overrides: fixtureMocks({ steps: {
    exec: { output: artifact("bin") }, "workspace.exec": { output: null }, "workspace.snapshot": { output: artifact("out") },
  } }) })
  assert.equal(fallback.status, "passed")
  assert.equal(fallback.output.digest, "out")
})

test("JSON sequences count actual dispatches after permits, not request order or global handler indexes", async () => {
  const concurrency = { group: "serial", limit: 1 }
  const task = all(["first", "second", "third", "named"].map((name, i) => exec(name, {
    argv: [name], outputs: ["out"], concurrency: i < 2 ? concurrency : undefined,
  })))
  const result = await simulate(task, { overrides: fixtureMocks({ steps: {
    exec: ["a", "b", "c"].map(digest => ({ output: artifact(digest) })),
    named: { output: artifact("d") },
  } }) })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.calls(exec).map(call => call.name), ["first", "third", "named", "second"])
  assert.deepEqual(result.output.map(tree => tree.digest), ["a", "c", "b", "d"])
})

test("named JSON sequences include interrupted attempts and fail when a replay needs another result", async () => {
  const task = exec("build", { argv: ["make"], outputs: ["bin"], recovery: "repeat" })
  const interruptions = [{ step: exec, after: "execution" }] as const
  const run = (...trees: Artifact[]) => simulate(task, {
    overrides: fixtureMocks({ steps: { build: trees.map(output => ({ output })) } }), interruptions,
  })
  const result = await run(artifact("lost"), artifact("committed"))
  assert.equal(result.status, "passed")
  assert.equal(result.output.digest, "committed")
  assert.deepEqual(result.calls(exec).map(call => call.status), ["interrupted", "passed"])
  const exhausted = await run(artifact("lost"))
  assert.equal(exhausted.status, "failed")
  assert.match(String(exhausted.error), /Missing fixture.*build.*sequence exhausted/)
})

test("JSON singletons repeat, finite arrays include retries and restart in each child", async () => {
  const read = step<() => string>("read", { retry: { attempts: 2, delay: 4 } })
  const tag = step<() => string>("tag")
  const job = pipeline("job", () => all([read(), tag(), tag()]))
  const overrides = fixtureMocks({ steps: {
    read: [{ error: "busy" }, { output: "ready" }], tag: { output: "v1" },
  } })
  const result = await simulate(all([job(), child(job)]), { overrides })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, [["ready", "v1", "v1"], ["ready", "v1", "v1"]])
  assert.equal(result.elapsedMs, 4)
  assertCalls(result, read, 2)
  assertCalls(result.calls(job)[0].result!, read, 2)

  for (const replies of [[{ error: "busy" }], [{ error: "busy" }, { missing: true }]]) {
    const failure = await simulate(settled([read()]), { overrides: fixtureMocks({ steps: { read: replies } }) })
    assert.equal(failure.status, "failed")
    assert.match(String(failure.error), /Missing fixture.*steps\["read"\]\[1\]/)
    assertCalls(failure, read, 1)
  }
})

test("a scrubbed placeholder cannot run, fall through or become a caught child failure", async () => {
  const steps = { build: { missing: true }, exec: { output: artifact("fallback") }, unused: { missing: true } }
  const overrides = fixtureMocks({ steps })
  const result = await simulate(settled([child(compile, source)]), { overrides })
  assert.equal(result.status, "failed")
  assert.match(String(result.error), /Missing fixture.*build.*missing: true/)
  assertCalls(result.calls(compile)[0].result!, exec, 0)
  assert.throws(() => assertChildRuns(result, compile, [[artifact("other")]]), /args\[0\]\.digest.*\nExpected: 'other'\nReceived: 'source'/)
  const fixed = await simulate(compile(source), {
    overrides: mockSet(overrides, mockBuild({ exec: { build: artifact("fixed") } })),
  })
  assert.equal(fixed.status, "passed")
  assert.equal(fixed.output.digest, "fixed")
})

test("a missing parallel reply is diagnosed before running sibling mocks", async () => {
  const read = step<() => string>("read")
  const notify = step("notify")
  let sent = false
  const result = await simulate(all([notify(), read(), read()]), {
    overrides: mockSet(mock(notify, () => { sent = true }), fixtureMocks({ steps: { read: [{ output: "one" }] } })),
  })
  assert.equal(result.status, "failed")
  assert.match(String(result.error), /steps\["read"\]\[1\].*exhausted/)
  assert.equal(sent, false)
  assertCalls(result, read, 0)
})

test("JSON fixtures reject invalid step replies with their path and ignore other sections", () => {
  assert.deepEqual(fixtureMocks({ input: false, children: {}, signals: {} }), [])
  assert.throws(() => fixtureMocks({ step: {} }), /Unknown fixture field "step"/)
  for (const bad of [null, [], {}, { output: undefined }, { output: Infinity }, { output: new Date() }, { error: "" },
    { error: false }, { missing: false },
    { output: null, error: "bad" }, { timeout: true }, [{ output: true }, { extra: 1 }]]) {
    assert.throws(() => fixtureMocks({ steps: { bad } }), /steps\["bad"\]/)
  }
})

function verifyTypes() {
  const send = step<(version: string, count: number) => boolean>("send")
  const sent: Fixture<typeof send> = async (version, count, { attempt }) => version.length === count + attempt
  mock(send, sent)
  const built: Fixture<typeof compile> = (tree, { runId }) => artifact(runId, tree.size)
  mockChild(compile, built)
  mockBuild({ exec: { test: ({ argv }, { attempt }) => artifact(argv[0], attempt) } })
  // @ts-expect-error a step fixture receives all business arguments before attempt metadata
  const wrong: Fixture<typeof send> = (version, count: string) => version === count
  // @ts-expect-error a child fixture must return the declared artifact
  const invalidChild: Fixture<typeof compile> = () => "digest"
  // @ts-expect-error exec sees a resolved input tree
  mockBuild({ exec: { compile: command => command.input?.then } })
  // @ts-expect-error the snapshot needs a tree
  mockBuild({ snapshot: "source" })
  // @ts-expect-error a workspace command has no outputs
  mockWorkspace({ exec: { build: artifact("out") } })
  // @ts-expect-error a snapshot callback must return an artifact, not a path
  mockWorkspace({ snapshot: ({ paths }) => paths[0] })
  // @ts-expect-error a step reply has one result
  const mixed: FixtureFile = { steps: { test: { error: "busy", output: null } } }
  // @ts-expect-error only signals can time out
  const invalid: FixtureFile = { children: { test: { timeout: true } } }
  // @ts-expect-error a finite sequence cannot be empty
  const empty: FixtureFile = { steps: { read: [] } }
}
