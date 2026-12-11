import assert from "node:assert/strict"
import { test } from "node:test"
import { all, environment, pipeline, step, type Environment, type EnvironmentOptions, type Task } from "@nebula/sdk"
import { exec, workspace, type Artifact } from "@nebula/sdk/build"
import { local, mock, simulate, type EnvironmentOverride, type Invocation } from "@nebula/sdk/testing"

const gcc = environment("gcc", { image: "gcc:15" })
const other = environment("other", { image: "registry.example:5000/ci/build:v2", network: "bridge" })
const tree: Artifact = { kind: "tree", digest: "fixture", size: 10 }

test("environments copy validated options and expose only a frozen declaration", () => {
  const options: EnvironmentOptions = { image: `ghcr.io/build/tools@sha256:${"ab".repeat(32)}` }
  const builder = environment("CI.1_a-b", options)
  const expected = { name: "CI.1_a-b", image: options.image, network: "none" }
  options.image = "other"
  options.network = "bridge"
  assert.deepEqual(builder, expected)
  assert.deepEqual(JSON.parse(JSON.stringify(builder)), expected)
  assert.ok(Object.isFrozen(builder))
  assert.ok(Object.isFrozen(builder.replaceWith(local())))
  assert.ok(Object.isFrozen(local()))

  for (const name of ["", " one", "é", "x\n", "a/b", ".hidden", "_x", "-bad", "x".repeat(101)]) {
    assert.throws(() => environment(name, options), /environment name/)
  }
  for (const image of [
    "", "-it", "/bin/sh", "../gcc", "a//b", "GCC", "gcc:", "gcc:.", "https://example.com/a",
    "gcc --privileged", "gcc;id", "gcc\0", "gcc\n", "gcc:$(id)", "registry:port/team/name", "bad_host.org/cc",
    "gcc@sha256:abc", `gcc@sha256:${"A".repeat(64)}`, `gcc@sha512:${"a".repeat(64)}`,
    `gcc:${"a".repeat(129)}`, "x".repeat(256),
  ]) {
    assert.throws(() => environment("bad", { image }), /image/, image)
  }
  // @ts-expect-error a network is a policy, not an arbitrary container flag
  assert.throws(() => environment("bad", { image: "gcc", network: "host" }), /network/)
  // @ts-expect-error only the execution owner may attach a pin
  assert.throws(() => environment("bad", { image: "gcc", pin: {} }), /environment options/)
})

test("simulation substitutions are run-local, single hop and independent of handler input", async () => {
  const command = { argv: ["make"], env: { MODE: "debug" }, outputs: ["bin"], cache: { version: "1" } } as const
  const build: Task<Artifact> = pipeline("job", (builder: Environment) =>
    exec("build", { ...command, environment: builder, recovery: "repeat" }))(gcc)
  const run = (environments?: readonly EnvironmentOverride[]) => simulate(build, {
    environments,
    interruptions: [{ step: exec, after: "execution" }],
    overrides: [mock(exec, (input, info) => {
      assert.deepEqual(input, command)
      assert.deepEqual(info.requestedEnvironment, gcc)
      assert.ok(Object.isFrozen(info.requestedEnvironment))
      assert.ok(Object.isFrozen(info.effectiveEnvironment))
      return { ...tree, digest: `${info.effectiveEnvironment?.name}:${info.attempt}` }
    })],
  })
  const results = await Promise.all([
    run(), run([gcc.replaceWith(local())]), run([gcc.replaceWith(other), other.replaceWith(local())]),
  ])
  for (const [i, expected] of [gcc, local(), other].entries()) {
    const result = results[i]
    assert.equal(result.status, "passed")
    assert.equal(result.output.digest, `${expected.name}:2`)
    assert.deepEqual(result.trace[result.calls(exec)[0].id - 1].scheduling?.environment, gcc)
    assert.deepEqual(result.calls(exec).map(c => c.status), ["interrupted", "passed"])
    for (const call of result.calls(exec)) {
      assert.deepEqual(call.requestedEnvironment, gcc)
      assert.deepEqual(call.effectiveEnvironment, expected)
      assert.deepEqual(call.args, [command])
    }
  }
  const plain = await simulate(exec("host", { argv: ["true"] }), { overrides: [mock(exec, undefined)] })
  assert.equal(plain.status, "passed")
  assert.equal(plain.trace[0].scheduling, undefined)
  assert.ok(!("requestedEnvironment" in plain.calls(exec)[0]))
  assert.ok(!("effectiveEnvironment" in plain.calls(exec)[0]))
})

test("reusing a task preserves declarations in options but isolates mutable arguments", async () => {
  const options = { targets: [gcc], calls: 0 }
  const task = pipeline("job", async (input: typeof options) => {
    await exec("compile", { argv: ["make"], environment: input.targets[0] })
    return ++input.calls
  })(options)
  for (const target of [other, local()]) {
    const result = await simulate(task, {
      environments: [gcc.replaceWith(target)],
      overrides: [mock(exec, undefined)],
    })
    assert.equal(result.status, "passed")
    assert.equal(result.output, 1)
    assert.equal(result.calls(exec)[0].effectiveEnvironment, target)
  }
  assert.equal(options.calls, 0)
})

test("workspace pins the declaration for every operation while merging resource overrides", async () => {
  const defaults = {
    environment: gcc, resources: { cpu: 0.5, disk: 128 }, requires: { pool: "build" },
    concurrency: { group: "test", limit: 1 },
  }
  const task = workspace(tree, async ws => {
    await ws.exec("first", ["make"])
    defaults.environment = other
    await ws.exec("second", ["test"], { resources: { cpu: 2 }, requires: { labels: ["ssd"] } })
    return ws.snapshot(["out"])
  }, defaults)
  const result = await simulate(task, {
    environments: [gcc.replaceWith(local())],
    overrides: [
      mock(workspace.exec, (_, info) => { assert.equal(info.effectiveEnvironment, local()) }),
      mock(workspace.snapshot, ({ paths }, info) => {
        assert.deepEqual(paths, ["out"])
        assert.deepEqual(info.requestedEnvironment, gcc)
        return tree
      }),
    ],
  })
  assert.equal(result.status, "passed")
  const commands = result.calls(workspace.exec)
  assert.deepEqual(commands.map(c => c.input), [{ input: tree, argv: ["make"] }, { input: tree, argv: ["test"] }])
  const [snapshot] = result.calls(workspace.snapshot)
  assert.deepEqual(snapshot.input, { input: tree, paths: ["out"] })
  for (const call of [...commands, snapshot]) {
    assert.deepEqual(call.requestedEnvironment, gcc)
    assert.equal(call.effectiveEnvironment, local())
    const placement: Invocation["scheduling"] = result.trace[call.id - 1].scheduling
    assert.ok(placement)
    assert.deepEqual(placement.environment, gcc)
    assert.deepEqual(placement.concurrency, defaults.concurrency)
    assert.equal(placement.resources.disk, 128)
    assert.equal(placement.resources.cpuMillis, call.name === "second" ? 2000 : 500)
  }
  assert.deepEqual(result.trace[commands[1].id - 1].scheduling?.requires, { pool: "build", labels: ["ssd"] })
})

test("reject forged declarations and invalid substitutes before dispatch", async () => {
  const plain = { name: "gcc", image: "gcc", network: "none" } as const
  // @ts-expect-error raw specs cannot supply environments
  assert.throws(() => exec("bad", { argv: ["make"], environment: plain }), /environment\(\)/)
  // @ts-expect-error local is a simulation target only
  assert.throws(() => workspace(tree, () => {}, { environment: local() }), /environment\(\)/)
  // @ts-expect-error replacements must be declared or local()
  assert.throws(() => gcc.replaceWith(plain), /environment\(\)/)
  const options = { resources: { cpu: 1 }, environment: gcc }
  // @ts-expect-error non-literal options cannot add environments to arbitrary steps
  assert.throws(() => step("log", options), /environment/)
  // @ts-expect-error even a command with resources cannot change the scope's environment
  const invalid = await simulate(workspace(tree, ws => ws.exec("bad", ["make"], options), { environment: other }))
  assert.equal(invalid.status, "failed")
  assert.match(String(invalid.error), /environment/)
  assert.equal(invalid.calls(workspace.exec).length, 0)

  const alias = step("workspace.exec")
  const switched = await simulate(workspace(tree, async ws => {
    await ws.exec("write", ["make"])
    await alias()
  }, { environment: gcc }), { overrides: [mock(workspace.exec, undefined)] })
  assert.equal(switched.status, "failed")
  assert.match(String(switched.error), /workspace cannot change environment/)
  assert.equal(switched.calls(alias).length, 1)

  let started = false
  const root = pipeline("plan", () => { started = true })()
  for (const bad of [null, {}, [null], [gcc], [local()], [{ requested: gcc, effective: plain }]]) {
    await assert.rejects(simulate(root, { environments: bad as EnvironmentOverride[] }), /environment/)
  }
  const same = environment("gcc", { image: "gcc:15" })
  await assert.rejects(simulate(root, { environments: [gcc.replaceWith(other), same.replaceWith(local())] }), /Duplicate/)
  assert.equal(started, false)
})

test("conflicting definitions for one name fail the entire turn before invoking mocks", async () => {
  const task = all([
    exec("first", { argv: ["make"], environment: gcc }),
    exec("second", { argv: ["test"], environment: environment("gcc", { image: "gcc:16" }) }),
  ])
  const result = await simulate(task, { overrides: [mock(exec, undefined)] })
  assert.equal(result.status, "failed")
  assert.match(String(result.error), /"gcc" changed/)
  assert.equal(result.calls(exec).length, 0)
})

function verifyTypes(builder: Environment) {
  // @ts-expect-error environments are immutable
  builder.image = "gcc:16"
  // @ts-expect-error a declaration must specify its image
  environment("gcc", {})
  // @ts-expect-error a declaration alone is not a substitution
  void simulate(exec("check", { argv: ["make"] }), { environments: [gcc] })
  // @ts-expect-error snapshots have no per-operation options
  workspace(tree, ws => ws.snapshot(["out"], { environment: gcc }))
  mock(exec, (command, info) => {
    // @ts-expect-error scheduling metadata is never part of handler input
    command.environment
    // @ts-expect-error the simulation must not mutate the agent's request
    info.requestedEnvironment!.network = "bridge"
  })
}
