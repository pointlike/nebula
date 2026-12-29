import assert from "node:assert/strict"
import { test } from "node:test"
import { setImmediate } from "node:timers/promises"
import { child, input, map, mapSettled, pipeline, settled, step, type Pipeline, type Settled, type Task } from "@nebula/sdk"
import { sha256 } from "@nebula/sdk/steps"
import { mock, simulate } from "@nebula/sdk/testing"

test("settled is a lazy join, shares handles and observes failures without blocking the next task", async () => {
  const read = step<string, number>("read")
  const format = step<number, string>("format")
  const job = pipeline("job", async () => {
    settled([read("unused")])
    const shared = read("ok")
    const failed = read("missing")
    const join = settled([shared, failed, format(failed), shared] as const)
    const results = await join
    assert.equal(await join, results)
    const [left, failure, blocked, right] = results
    assert.equal(failure.status, "failed")
    assert.equal(blocked.status, "failed")
    assert.match(String(failure.error), /read: not found/)
    assert.equal(blocked.error, failure.error)
    return [left, right, await format(7)]
  })
  const result = await simulate(job(), { overrides: [
    mock(read, key => {
      if (key === "missing") throw new Error("not found")
      return 42
    }),
    mock(format, n => `#${n}`),
  ] })
  assert.equal(result.status, "passed")
  const passed = { status: "passed", value: 42 }
  assert.deepEqual(result.output, [passed, passed, "#7"])
  assert.deepEqual(result.calls(read).map(call => call.input), ["ok", "missing"])
  const joins = result.trace.filter(row => row.kind === "join")
  assert.equal(joins.length, 1)
  assert.equal(joins[0].status, "passed")
  assert.deepEqual(joins[0].data, [])
  assert.deepEqual(result.trace.at(-1)?.control, [joins[0].id])
})

test("map and mapSettled pass the index to binary steps and support wrapped unary steps", async () => {
  const label = step<(value: string, index: number) => string>("label")
  const options = { concurrency: 1 }
  const job = pipeline("labels", async () => [
    await map(["a", "b"], options, label),
    await mapSettled(["c"], options, label),
    await map(["abc"], options, text => sha256(text)),
  ])
  const result = await simulate(job(), { overrides: [
    mock(label, (value, index) => `${index}:${value}`), mock(sha256, "hash"),
  ] })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, [["0:a", "1:b"], [{ status: "passed", value: "0:c" }], ["hash"]])
  assert.deepEqual(result.calls(sha256)[0].args, ["abc"])
})

test("mapSettled bounds active work and collects sync and async failures in item order", async () => {
  const sync = new Error("sync")
  const asyncFailure = { reason: "async" }
  let active = 0, peak = 0
  const results = await mapSettled(["a", "b", "c", "d", "e"], { concurrency: 2 }, (item, index) => {
    if (item === "b") throw sync
    peak = Math.max(peak, ++active)
    return setImmediate().then(() => {
      active--
      if (item === "c") throw asyncFailure
      return `${index}:${item}`
    })
  })
  assert.equal(peak, 2)
  assert.equal(active, 0)
  assert.deepEqual(results, [
    { status: "passed", value: "0:a" },
    { status: "failed", error: sync },
    { status: "failed", error: asyncFailure },
    { status: "passed", value: "3:d" },
    { status: "passed", value: "4:e" },
  ])
})

test("empty collections start no work and mapSettled still validates concurrency", async () => {
  const result = await simulate(settled([]))
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, [])
  assert.deepEqual(await mapSettled([], { concurrency: 1 }, () => assert.fail()), [])
  for (const concurrency of [0, -1, 1.5, Infinity]) {
    await assert.rejects(mapSettled([], { concurrency }, () => assert.fail()), /concurrency/)
  }
})

async function verifyTypes() {
  // @ts-expect-error a direct step would receive an unwanted index
  map(["abc"], { concurrency: 1 }, sha256)
  // @ts-expect-error custom unary steps also require an explicit callback
  mapSettled(["abc"], { concurrency: 1 }, step<string, number>("size"))
  const read = step<() => number>("read")
  const label = pipeline("label", (n: number, tag: "a" | "b") => tag + n)
  const load: Pipeline<[], number> = pipeline("load", () => read())
  const options = pipeline("options", p => p.debug, { inputs: { debug: input.boolean({ default: true }) } })
  const build = pipeline("build", p => p.arch, { inputs: { arch: input.enum(["arm", "x86"]) } })
  const results = await settled([child(load), child(label, read(), "a"), child(options), child(build, { arch: "arm" })])
  const tuple: [Settled<number>, Settled<string>, Settled<boolean>, Settled<"arm" | "x86">] = results
  const list: Task<Settled<number>[]> = settled([1, 2].map(() => read()))
  const mapped: Settled<string>[] = await mapSettled([1, 2], { concurrency: 1 }, n => child(label, n, "b"))
  if (results[0].status === "passed") {
    // @ts-expect-error tuple members keep distinct value types
    const wrong: string = results[0].value
  } else {
    // @ts-expect-error the rejection can be any value
    const error: Error = results[0].error
  }
  // @ts-expect-error a promise is not a lazy task
  settled([Promise.resolve(1)])
  // @ts-expect-error a handler is not a pipeline
  child(read)
  // @ts-expect-error a callable returning a task is not a pipeline declaration
  child(() => read())
  // @ts-expect-error a zero-argument pipeline takes no input
  child(load, 1)
  // @ts-expect-error a task in the wrong position cannot widen the signature
  child(label, 1, read())
  // @ts-expect-error required schema input
  child(build)
  // @ts-expect-error schema enum remains narrow
  child(build, { arch: "sparc" })
  return { tuple, list, mapped }
}
