import assert from "node:assert/strict"
import { test } from "node:test"
import { setImmediate } from "node:timers/promises"
import { all, pipeline, step, type Task } from "@nebula/sdk"
import { exec, snapshot } from "@nebula/sdk/build"
import { mock, simulate } from "@nebula/sdk/testing"

const checkout = step<string, string>("checkout")
const unit = step<string>("unit")
const integration = step<string>("integration")
const publish = step<string, string>("publish")
const verify = pipeline("verify", async (ref: string) => {
  const image = checkout(ref)
  await all([unit(image), integration(image)])
  return await image
})
const release = pipeline("release", async (ref: string) => {
  publish("unused")
  return publish(verify(ref))
})

test("one lazy checkout feeds a nested join and a gated publication", async () => {
  let checks = 0
  async function check() {
    checks++
    await setImmediate()
    assert.equal(checks, 2)
  }
  const result = await simulate(release("v1.0"), {
    overrides: [
      mock(checkout, ref => `image:${ref}`),
      mock(unit, check),
      mock(integration, check),
      mock(publish, async image => image.toUpperCase()),
    ],
  })

  assert.equal(result.status, "passed")
  assert.equal(result.output, "IMAGE:V1.0")
  assert.equal(result.calls(checkout).length, 1)
  assert.equal(result.calls(unit)[0].input, "image:v1.0")
  assert.equal(result.calls(integration)[0].input, "image:v1.0")
  assert.deepEqual(result.calls(publish).map(call => call.input), ["image:v1.0"])
  const row = (name: string) => result.trace.find(task => task.name === name)!
  assert.equal(row("checkout").parent, row("verify").id)
  assert.deepEqual(row("publish").data, [row("verify").id])
  assert.deepEqual(row("all").control, [row("unit").id, row("integration").id])
})

test("all collects failures in input order and blocked consumers are not handler calls", async () => {
  const bad = new Error("broken")
  const result = await simulate(release("v2"), {
    overrides: [
      mock(checkout, "fixture"),
      mock(unit, async () => { await setImmediate(); throw bad }),
      mock(integration, new Error("offline")),
    ],
  })
  assert.equal(result.status, "failed")
  assert.ok(result.error instanceof AggregateError)
  assert.deepEqual(result.error.errors.map(error => error.message), ["unit: broken", "integration: offline"])
  const [call] = result.calls(unit)
  assert.equal(call.status, "failed")
  assert.equal(call.error, bad)
  assert.equal(result.calls(publish).length, 0)
  assert.equal(result.trace.find(row => row.name === "publish")?.status, "blocked")
})

test("native await catches the production error and records the recovery edge", async () => {
  const report = pipeline("report", async () => {
    try {
      return await checkout("bad")
    } catch (error) {
      if (!(error instanceof Error)) throw error
      return publish(error.message)
    }
  })
  const result = await simulate(report(), {
    overrides: [mock(checkout, new Error("offline")), mock(publish, message => message)],
  })
  assert.equal(result.status, "passed")
  assert.equal(result.output, "checkout: offline")
  assert.deepEqual(result.trace[2].control, [result.calls(checkout)[0].id])
})

test("shared handles, observations and mock registries are local to each simulation", async () => {
  const shared = checkout("abc")
  const child = pipeline("child", async (name: string) => {
    const image = await shared
    return publish(`${image}:${name}`)
  })
  const parent = pipeline("parent", async () => Promise.all([child("a"), child("b")]))
  const task = parent()
  function run(tag: string) {
    return simulate(task, {
      overrides: [
        mock(checkout, async () => { await setImmediate(); return tag }),
        mock(publish, image => image),
      ],
    })
  }
  const [a, b] = await Promise.all([run("first"), run("second")])
  for (const [result, tag] of [[a, "first"], [b, "second"], [await run("again"), "again"]] as const) {
    assert.equal(result.status, "passed")
    assert.deepEqual(result.output, [`${tag}:a`, `${tag}:b`])
    assert.equal(result.calls(checkout).length, 1)
    const parents = result.trace.filter(row => row.name === "child").map(row => row.id)
    const sends = result.trace.filter(row => row.name === "publish")
    assert.deepEqual(sends.map(row => row.parent), parents)
    for (const row of sends) assert.deepEqual(row.control, [result.calls(checkout)[0].id])
  }
})

test("dispatch order and completed history survive early native Promise.all rejection", async () => {
  const parent = pipeline("native", async () => Promise.all([checkout("slow"), checkout("fast")]))
  const result = await simulate(parent(), {
    overrides: [mock(checkout, async ref => {
      if (ref === "fast") throw new Error("failed")
      await setImmediate()
      return ref
    })],
  })
  assert.equal(result.status, "failed")
  assert.deepEqual(result.calls(checkout).map(row => [row.input, row.status]), [["slow", "passed"], ["fast", "failed"]])
  assert.ok(result.trace.every(row => row.status !== "pending"))
})

test("the JSON boundary keeps fixtures, orchestration values and call history separate", async () => {
  const load = step<{ input: string }, { value: string }>("load")
  const fixture = { value: "from handler" }
  const inspect = pipeline("inspect", async () => {
    const data = await load({ input: "original" })
    data.value = "inside pipeline"
    return data.value
  })
  const result = await simulate(inspect(), {
    overrides: [mock(load, input => { input.input = "modified"; return fixture })],
  })
  assert.equal(result.status, "passed")
  const [call] = result.calls(load)
  assert.equal(call.input.input, "original")
  assert.equal(call.status, "passed")
  assert.equal(call.output.value, "from handler")
  assert.equal(fixture.value, "from handler")
})

test("the same pipeline invocation decodes a fresh JSON input on every run", async () => {
  const change = pipeline("change", (input: { counter: number }) => {
    input.counter++
    return { ...input, absent: undefined }
  })
  const original = { counter: 1 }
  const invocation = change(original)
  const results = await Promise.all([simulate(invocation), simulate(invocation)])
  for (const result of results) {
    assert.equal(result.status, "passed")
    assert.deepEqual(result.output, { counter: 2 })
  }
  assert.equal(original.counter, 1)
})

test("missing and duplicate handlers fail explicitly; no handler is implicit", async () => {
  const recover = pipeline("recover", async () => {
    try { return await snapshot(".") } catch { return null }
  })
  const missing = await simulate(recover())
  assert.equal(missing.status, "failed")
  assert.match(String(missing.error), /No mock for "snapshot"/)
  const check = await simulate(exec("check", { argv: ["make"] }))
  assert.equal(check.status, "failed")
  assert.match(String(check.error), /No mock for "exec".*check/)
  assert.equal(check.calls(exec).length, 0)
  await assert.rejects(simulate(checkout("a"), {
    overrides: [mock(checkout, "x"), mock("checkout", "y")],
  }), /Duplicate mock/)
  await assert.rejects(async () => await checkout("outside"), /simulate/)
})

test("the entire turn is validated before any mock runs, including catch branches", async () => {
  const plan = pipeline("plan", async () => {
    try { await all([unit("a"), integration("a")]) }
    catch { await publish("fallback") }
  })
  const result = await simulate(plan(), {
    overrides: [mock(unit, () => {}), mock(publish, "sent")],
  })
  assert.equal(result.status, "failed")
  assert.match(String(result.error), /No mock for "integration"/)
  assert.equal(result.calls(unit).length, 0)
  assert.equal(result.calls(publish).length, 0)
  assert.ok(result.trace.every(row => row.status !== "pending"))
})

test("unjoined requests and stalled orchestration fail like the CLI", async () => {
  const orphan = pipeline("orphan", async () => {
    void Promise.resolve(publish("unused"))
    return "done"
  })
  const result = await simulate(orphan(), { overrides: [mock(publish, "sent")] })
  assert.equal(result.status, "failed")
  assert.match(String(result.error), /unjoined work/)
  assert.equal(result.calls(publish).length, 0)

  const stalled = await simulate(pipeline("stalled", () => new Promise<never>(() => {}))())
  assert.equal(stalled.status, "failed")
  assert.match(String(stalled.error), /stalled/)
})

function verifyTypes() {
  const task: Task<string> = release("v1")
  // @ts-expect-error a pipeline is orchestration, not a replaceable host handler
  mock(release, "tag")
  // @ts-expect-error the handler receives a string
  mock(checkout, (ref: number) => ref.toString())
  // @ts-expect-error the handler must return a string
  mock(checkout, async () => 1)
  // @ts-expect-error wrong fixture type
  mock(snapshot, "tree")
  // @ts-expect-error exec sees an artifact, not a task
  mock(exec, command => command.input?.then)
  return task
}
