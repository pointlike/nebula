import assert from "node:assert/strict"
import { test } from "node:test"
import { setImmediate } from "node:timers/promises"
import { all, pipeline, settled, sleep, step, type Settled, type Task } from "@nebula/sdk"
import { mock, simulate } from "@nebula/sdk/testing"

const build = step<() => string>("build")
const unit = step<string, number>("unit")
const integration = step<string, boolean>("integration")

test("named all is one lazy parallel join and shares tasks across names and inputs", async () => {
  const job = pipeline("job", async () => {
    all({ unused: build() })
    settled({ unused: build() })
    const image = build()
    const check = unit(image)
    const join = all(Object.freeze({ unit: check, integration: integration(image), again: check }))
    const results = await join
    assert.equal(await join, results)
    return results
  })
  let integrated = false
  const result = await simulate(job(), { overrides: [
    mock(build, "image"),
    mock(unit, async () => {
      await setImmediate()
      assert.ok(integrated)
      return 42
    }),
    mock(integration, () => { integrated = true; return true }),
  ] })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, { unit: 42, integration: true, again: 42 })
  assert.deepEqual(Object.keys(result.output), ["unit", "integration", "again"])
  assert.equal(result.calls(build).length, 1)
  assert.deepEqual(result.calls(unit).map(call => call.input), ["image"])
  assert.deepEqual(result.calls(integration).map(call => call.input), ["image"])
  const joins = result.trace.filter(row => row.kind === "join")
  assert.equal(joins.length, 1)
  assert.equal(joins[0].name, "all")
  assert.deepEqual(joins[0].data, [])
  assert.deepEqual(joins[0].control, [result.calls(unit)[0].id, result.calls(integration)[0].id, result.calls(unit)[0].id])
})

test("named joins keep original failures and aggregate in key order despite later completion", async () => {
  const first = new Error("slow")
  const slow = pipeline("slow", async () => { await sleep(10); throw first })
  const fast = pipeline("fast", () => { throw "fast" })
  const job = pipeline("job", async () => {
    const shared = slow()
    const tasks = { slow: shared, image: build(), fast: fast(), again: shared }
    const results = await settled({ ...tasks, checks: all(tasks) })
    assert.equal(results.slow.status, "failed")
    assert.equal(results.slow.error, first)
    assert.equal(results.again.status, "failed")
    assert.equal(results.again.error, first)
    assert.deepEqual(results.fast, { status: "failed", error: "fast" })
    assert.deepEqual(results.image, { status: "passed", value: "image" })
    assert.equal(results.checks.status, "failed")
    const error = results.checks.error
    assert.ok(error instanceof AggregateError)
    assert.deepEqual(error.errors, [first, "fast", first])
    assert.equal(error.errors[0], first)
    assert.equal(error.message, "Error: slow; fast; Error: slow")
    return unit(results.image.value)
  })
  const result = await simulate(job(), { overrides: [mock(build, "image"), mock(unit, 42)] })
  assert.equal(result.status, "passed")
  assert.equal(result.output, 42)
  assert.equal(result.calls(build).length, 1)
  const joins = result.trace.filter(row => row.kind === "join")
  assert.deepEqual(joins.map(row => [row.name, row.status]), [["all", "failed"], ["settled", "passed"]])
  assert.deepEqual(result.trace.at(-1)?.control, [joins[1].id])
})

test("named joins return ordinary objects with only own enumerable keys, including __proto__", async () => {
  const job = pipeline("job", async () => {
    const image = build()
    const key = Symbol("image")
    const tasks = { constructor: image, ["__proto__"]: image, then: image, 2: image, "": image, [key]: image }
    Object.setPrototypeOf(tasks, { inherited: unit(image) })
    Object.defineProperty(tasks, "hidden", { value: integration(image) })
    Object.freeze(tasks)
    const values = await all(tasks)
    const outcomes = await settled(tasks)
    for (const result of [values, outcomes]) {
      assert.equal(Object.getPrototypeOf(result), Object.prototype)
      assert.deepEqual(Object.keys(result), ["2", "constructor", "__proto__", "then", ""])
    }
    assert.equal(values.__proto__, "image")
    assert.equal(values[key], "image")
    assert.deepEqual(outcomes.__proto__, { status: "passed", value: "image" })
    assert.deepEqual(await all({}), {})
    assert.deepEqual(await settled({}), {})
  })
  const result = await simulate(job(), { overrides: [mock(build, "image")] })
  assert.equal(result.status, "passed")
  assert.equal(result.calls(build).length, 1)
})

test("named joins reject invalid task groups before starting any branches", () => {
  for (const join of [all, settled]) {
    // @ts-expect-error a Task is not a group of Tasks
    assert.throws(() => join(build()), TypeError)
    // @ts-expect-error a missing call must not silently skip a check
    assert.throws(() => join({ image: build(), check: unit }), /expected a Task at check/)
  }
})

async function verifyTypes() {
  const image = build()
  interface Checks { readonly unit: Task<number>, readonly integration: Task<boolean> }
  const tasks: Checks = { unit: unit(image), integration: integration(image) }
  const joined = all(tasks)
  const named: Task<{ unit: number, integration: boolean }> = joined
  const values = await joined
  // @ts-expect-error names are not interchangeable
  const wrong: number = values.integration
  // @ts-expect-error no open string index signature
  values.other
  const results = await settled(tasks)
  const outcomes: { unit: Settled<number>, integration: Settled<boolean> } = results
  if (results.unit.status === "passed") {
    // @ts-expect-error narrowing preserves each branch's result type
    const wrong: boolean = results.unit.value
  } else {
    // @ts-expect-error the rejection can be any value
    const error: Error = results.unit.error
  }
  // @ts-expect-error only lazy Tasks are accepted
  all({ ok: image, bad: Promise.resolve(1) })
  // @ts-expect-error functions must be invoked
  settled({ build })
  // @ts-expect-error raw values are not Tasks
  settled({ ok: image, bad: 1 })
  const pair: Task<[number, boolean]> = all([tasks.unit, tasks.integration])
  const explicit = all<[string]>([image])
  const list: Task<number[]> = all(["one", "two"].map(tag => unit(tag)))
  return { named, outcomes, pair, explicit, list }
}
