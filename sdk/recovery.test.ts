import assert from "node:assert/strict"
import { test } from "node:test"
import { setImmediate } from "node:timers/promises"
import { all, pipeline, step, type Task } from "@nebula/sdk"
import { exec, workspace, type Artifact } from "@nebula/sdk/build"
import { mock, simulate, type InterruptionFixture } from "@nebula/sdk/testing"

const tree: Artifact = { kind: "tree", digest: "input", size: 2 }

test("only the interrupted invocation repeats, with its original arguments and key", async () => {
  const publish = step<(input: { n: number }, tag: string) => string>("publish", { recovery: "repeat" })
  const job = pipeline("release", () => {
    const shared = publish({ n: 1 }, "main")
    return all([shared, shared, publish({ n: 2 }, "other")])
  })
  const effects: string[] = []
  const result = await simulate(job(), {
    runId: "rún-🌍",
    interruptions: [{ step: publish, after: "execution" }],
    overrides: [mock(publish, async (input, tag, { attempt, idempotencyKey }) => {
      effects.push(idempotencyKey)
      if (tag === "main" && attempt === 1) await setImmediate()
      return `${tag}:${input.n++}:${attempt}`
    })],
  })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, ["main:1:2", "main:1:2", "other:2:1"])
  const calls = result.calls(publish)
  assert.deepEqual(calls.map(c => [c.id, c.attempt, c.status]), [
    [2, 1, "interrupted"], [3, 1, "passed"], [2, 2, "passed"],
  ])
  assert.deepEqual(calls[0].args, [{ n: 1 }, "main"])
  assert.deepEqual(calls[2].args, calls[0].args)
  assert.ok(!("output" in calls[0]) && !("error" in calls[0]))
  const key = "26c142347f0c3fba379317f8e9b97f24307a707461aa0578e1536f5c569a4950"
  assert.deepEqual(effects, [key, calls[1].idempotencyKey, key])
  assert.notEqual(calls[1].idempotencyKey, key)
  assert.equal(calls[0].idempotencyKey, key)
  assert.equal(result.trace.filter(row => row.handler === "publish").length, 2)
})

test("an unknown result stops outside catch and retry, including after the one allowed repeat", async () => {
  for (const recovery of [undefined, "stop", "repeat"] as const) {
    const send = step("send", { recovery, retry: { attempts: 5, delay: "1h" } })
    let caught = false
    const job = pipeline("send-once", async () => {
      try { await send() } catch { caught = true }
    })
    const interruptions: InterruptionFixture[] = [{ step: "send", after: "execution" }]
    if (recovery === "repeat") interruptions.push({ step: send, after: "execution", attempt: 2 })
    const result = await simulate(job(), { overrides: [mock(send, undefined)], interruptions })
    assert.equal(result.status, "failed")
    assert.match(String(result.error), /send.*unknown result/)
    assert.equal(caught, false)
    assert.equal(result.elapsedMs, 0)
    assert.deepEqual(result.calls(send).map(c => c.status), interruptions.map(() => "interrupted"))
  }
})

test("lost errors leave the retry budget and exponential backoff intact", async () => {
  const push = step<void, string>("push", {
    recovery: "repeat", retry: { attempts: 3, delay: 100, backoff: "exponential" },
  })
  const result = await simulate(push(), {
    interruptions: [{ step: "push", after: "execution", attempt: 2 }],
    overrides: [mock(push, ({ attempt }) => {
      if (attempt < 4) throw Error(`failed ${attempt}`)
      return "sent"
    })],
  })
  assert.equal(result.status, "passed")
  assert.equal(result.output, "sent")
  const calls = result.calls(push)
  assert.deepEqual(calls.map(c => [c.status, c.elapsedMs]), [
    ["failed", 0], ["interrupted", 100], ["failed", 100], ["passed", 300],
  ])
  assert.ok(!("error" in calls[1]))
  assert.equal(new Set(calls.map(c => c.idempotencyKey)).size, 1)
})

test("exec recovery stays outside scheduling, input and cache options", async () => {
  const command = { input: tree, argv: ["make"], outputs: ["bin"], cache: { version: "v1" } } as const
  const result = await simulate(exec("build", { ...command, recovery: "repeat", resources: { cpu: 2 } }), {
    interruptions: [{ step: exec, after: "execution" }],
    overrides: [mock(exec, (_, { attempt }) => ({ ...tree, digest: `out:${attempt}` }))],
  })
  assert.equal(result.status, "passed")
  assert.equal(result.output.digest, "out:2")
  assert.deepEqual(result.calls(exec).map(c => c.input), [command, command])
  assert.deepEqual(result.trace[0].scheduling, {
    resources: { cpuMillis: 2000, memory: 0, disk: 0 }, preferredCPUMillis: 0,
  })
})

test("reject invalid policies, mutable workspace options and malformed interruption fixtures", async () => {
  // @ts-expect-error no other recovery policy
  assert.throws(() => step("bad", { recovery: "retry" }), /recovery/)
  // @ts-expect-error null is not an implicit stop
  assert.throws(() => exec("bad", { argv: ["make"], recovery: null }), /recovery/)
  const placement = { resources: { cpu: 2 }, recovery: "repeat" } as const
  // @ts-expect-error recovery cannot be requested on a mutable scope
  assert.throws(() => workspace(tree, () => {}, placement), /recovery/)
  // @ts-expect-error recovery cannot be requested on a mutable command
  const invalid = await simulate(workspace(tree, ws => ws.exec("write", ["make"], placement)))
  assert.equal(invalid.status, "failed")
  assert.match(String(invalid.error), /recovery/)
  const alias = step("workspace.exec", { recovery: "repeat" })
  const scoped = await simulate(workspace(tree, () => alias()), { overrides: [mock(alias, undefined)] })
  assert.equal(scoped.status, "failed")
  assert.equal(scoped.calls(alias).length, 0)

  const send = step("send")
  const valid = { step: send, after: "execution" }
  let executed = false
  const overrides = [mock(send, () => { executed = true })]
  for (const fixtures of [
    null, {}, [null], [{}], [{ ...valid, after: "start" }], [{ ...valid, atempt: 2 }],
    [{ ...valid, step: " " }], [{ ...valid, step: "typo" }], [{ ...valid, step: send() }],
    [valid, { ...valid, step: "send", attempt: 1 }],
    ...[0, 1.5, -1, null, "2", Infinity].map(attempt => [{ ...valid, attempt }]),
  ]) {
    await assert.rejects(simulate(send(), { overrides, interruptions: fixtures as InterruptionFixture[] }))
  }
  assert.equal(executed, false)
})

function verifyTypes() {
  const task: Task<void> = exec("check", { argv: ["make"], recovery: "stop" })
  mock(exec, (command, info) => {
    // @ts-expect-error recovery is not a handler input
    command.recovery
    // @ts-expect-error the key is read-only
    info.idempotencyKey = ""
  })
  // @ts-expect-error the target must be a handler reference or name
  void simulate(task, { interruptions: [{ step: task, after: "execution" }] })
  // @ts-expect-error only loss after execution is supported
  void simulate(task, { interruptions: [{ step: exec, after: "start" }] })
}
