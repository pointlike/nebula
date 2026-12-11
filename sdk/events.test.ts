import assert from "node:assert/strict"
import { test } from "node:test"
import { all, pipeline, sleep, step, type Task } from "@nebula/sdk"
import { run, signal, type Signal, type SignalResult } from "@nebula/sdk/events"
import { mock, simulate } from "@nebula/sdk/testing"

const finished = signal("tests.finished", raw => {
  if (typeof raw !== "string") throw new Error("expected a count")
  return { count: Number(raw) }
})

test("module-level waits are lazy and shared once per named simulation", async () => {
  const decoded: string[] = []
  const done = signal("tests.finished", raw => {
    decoded.push(run.id)
    return Number(raw)
  })
  const wait = done({ key: "build", timeout: "1d" })
  const submit = step<string>("submit")
  const use = step<SignalResult<number>>("use")
  const job = pipeline("job", async () => {
    done({ key: "build", timeout: 0 }) // unobserved, not a second registration
    await submit(run.id)
    const [a, b] = await all([wait, wait, use(wait)])
    return [a, b, await wait]
  })()
  function simulateJob(runId: string, data: string) {
    return simulate(job, {
      runId,
      overrides: [mock(submit, undefined), mock(use, undefined)],
      signals: [{ signal: finished, key: "build", after: "2h", data }],
    })
  }
  const results = await Promise.all([simulateJob("first", "1"), simulateJob("second", "2")])
  for (const [i, result] of results.entries()) {
    assert.equal(result.status, "passed")
    const expected = { status: "received", data: i + 1 }
    assert.deepEqual(result.output, [expected, expected, expected])
    assert.equal(result.elapsedMs, 7200000)
    assert.equal(result.calls(submit)[0].input, i ? "second" : "first")
    assert.deepEqual(result.calls(use)[0].input, expected)
    assert.equal(result.calls(use)[0].elapsedMs, result.elapsedMs)
    assert.equal(result.calls(done.signalName).length, 0)
    const waits = result.trace.filter(row => row.kind === "signal")
    assert.equal(waits.length, 1)
    assert.equal(waits[0].handler, "")
    assert.equal(waits[0].name, done.signalName)
    assert.deepEqual(result.trace.find(row => row.name === "use")?.data, [waits[0].id])
  }
  assert.deepEqual(decoded.sort(), ["first", "second"])
})

test("receipts are relative to run start; the deadline is exclusive, including zero", async () => {
  const other = signal("other", raw => raw)
  const job = pipeline("race", async () => {
    await sleep("1h")
    const early = await finished({ key: "early", timeout: 0 })
    return [early, ...await all([
      finished({ key: "before", timeout: "1h" }),
      finished({ key: "at", timeout: "1h" }),
      finished({ key: "late", timeout: "1h" }),
      finished({ key: "missing", timeout: "1h" }),
      other({ key: "missing", timeout: "1h" }),
    ])]
  })
  const result = await simulate(job(), { signals: [
    { signal: finished, key: "early", data: "12" },
    { signal: finished, key: "before", after: 7199999, data: "3" },
    { signal: finished, key: "at", after: "2h", data: false },
    { signal: finished, key: "late", after: "3h", data: false },
    { signal: finished, key: "unused", after: "7d", data: false },
    { signal: other, key: "missing", after: "90m", data: null },
  ] })
  assert.equal(result.status, "passed")
  assert.equal(result.elapsedMs, 7200000)
  const timeout = { status: "timeout" }
  assert.deepEqual(result.output, [
    { status: "received", data: { count: 12 } }, { status: "received", data: { count: 3 } },
    timeout, timeout, timeout, { status: "received", data: null },
  ])
  const zero = await simulate(finished({ key: "zero", timeout: 0 }), {
    signals: [{ signal: finished, key: "zero", data: false }],
  })
  assert.equal(zero.status, "passed")
  assert.deepEqual(zero.output, timeout)
})

test("a caught decoder failure is cached and raw fixtures stay isolated", async () => {
  let decodes = 0
  const broken = signal("bad", raw => {
    decodes++
    if (raw && typeof raw === "object") Object.assign(raw, { changed: true })
    throw new Error("invalid receipt")
  })
  const recover = pipeline("recover", async () => {
    const wait = broken({ key: "item", timeout: "1h" })
    const errors: string[] = []
    for (let i = 0; i < 2; i++) {
      try { await wait } catch (error) { errors.push(String(error)) }
    }
    return errors
  })
  const data = { changed: false }
  const result = await simulate(recover(), { signals: [{ signal: broken, key: "item", data }] })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, ["Error: invalid receipt", "Error: invalid receipt"])
  assert.equal(decodes, 1)
  assert.equal(data.changed, false)
  assert.equal(result.elapsedMs, 0)
})

test("a signal due alongside a sleep is delivered first, even if the sleep was demanded first", async () => {
  const first = pipeline("first", () => Promise.race([
    sleep(20).then(() => "timer"),
    finished({ key: "build", timeout: 30 }).then(result => result.status),
  ]))
  const result = await simulate(first(), { signals: [{ signal: finished, key: "build", after: 20, data: "1" }] })
  assert.equal(result.status, "passed")
  assert.equal(result.output, "received")
  assert.equal(result.elapsedMs, 20)
})

test("duplicate waits are invalid even across declarations, turns and catch branches", async () => {
  const alias = signal(finished.signalName, raw => raw)
  const action = step("sideEffect")
  const options = { key: "item", timeout: 1 }
  for (const concurrent of [true, false]) {
    const job = pipeline("invalid", async () => {
      try {
        if (concurrent) await all([action(), finished(options), alias(options)])
        else {
          await finished(options)
          await alias(options)
        }
      } catch { return "unexpected" }
    })
    const result = await simulate(job(), { overrides: [mock(action, undefined)] })
    assert.equal(result.status, "failed")
    assert.match(String(result.error), /duplicate signal wait/i)
    assert.equal(result.calls(action).length, 0)
  }
})

test("validate definitions, UTF-8 keys, deadlines, fixtures and synchronous decoding", async () => {
  assert.equal(finished.signalName, "tests.finished")
  assert.equal(Reflect.set(finished, "signalName", "changed"), false)
  assert.equal(Reflect.set(run, "id", "changed"), false)
  assert.throws(() => run.id, /named run/)
  for (const name of ["", ".job", "job/", "job\n", "a".repeat(101)]) {
    assert.throws(() => signal(name, raw => raw), /signal name/)
  }
  const valid = signal("0" + "a".repeat(99), raw => raw)
  valid({ key: "😀".repeat(64), timeout: "36500d" })
  for (const key of ["", " \t\u0085", "\u0000", "a".repeat(257), "é".repeat(129), "😀".repeat(65), "\ud800", "\udfff"]) {
    assert.throws(() => finished({ key, timeout: 0 }), /signal key/i)
  }
  for (const timeout of [-1, 0.1, Infinity, NaN, "36501d", "1.0001s"] as const) {
    assert.throws(() => finished({ key: "item", timeout }), /duration/)
  }
  const wait = finished({ key: "item", timeout: "1s" })
  const fixture = { signal: finished, key: "item", data: "3" }
  await assert.rejects(simulate(wait, { runId: " " }), /run ID/)
  await assert.rejects(simulate(wait, { signals: [fixture, fixture] }), /Duplicate signal fixture/)
  await assert.rejects(simulate(wait, { signals: [{ ...fixture, key: " " }] }), /signal key/)
  await assert.rejects(simulate(wait, { signals: [{ ...fixture, after: -1 }] }), /duration/)
  await assert.rejects(simulate(wait, { signals: [{ ...fixture, data: "a".repeat(65536) }] }), /limit/)
  for (const data of [undefined, NaN, [Infinity], Promise.resolve(), { nested: () => 1 }]) {
    await assert.rejects(simulate(wait, { signals: [{ ...fixture, data }] }), /JSON signal data/)
  }
  const asyncDecoder = signal(finished.signalName, (): unknown => Promise.reject(new Error("async")))
  const result = await simulate(asyncDecoder({ key: "item", timeout: 1 }), { signals: [fixture] })
  assert.equal(result.status, "failed")
  assert.match(String(result.error), /synchronous/)
})

async function verifyTypes() {
  const typed: Signal<{ count: number }> = finished
  const task: Task<SignalResult<{ count: number }>> = typed({ key: run.id, timeout: "2h" })
  const result = await finished({ key: "x", timeout: 50 })
  if (result.status === "received") {
    result.data.count satisfies number
  } else {
    // @ts-expect-error a timeout has no data
    result.data
  }
  const tagged = signal("tagged", raw => typeof raw === "number" ? { kind: "ok", count: raw } : { kind: "error" })
  const reply = await tagged({ key: "tag", timeout: 0 })
  if (reply.status === "received" && reply.data.kind === "ok") reply.data.count satisfies number
  // @ts-expect-error the decoder must validate unknown data
  signal("bad", (raw: number) => raw)
  // @ts-expect-error a decoder must be synchronous
  signal("bad", async raw => raw)
  // @ts-expect-error a key is required
  finished({ timeout: "1m" })
  // @ts-expect-error a timeout is required
  finished({ key: "x" })
  // @ts-expect-error invalid duration unit
  finished({ key: "x", timeout: "1w" })
  // @ts-expect-error signal identity is immutable
  finished.signalName = "other"
  // @ts-expect-error run identity is immutable
  run.id = "other"
  // @ts-expect-error signals are not handlers
  mock(finished, "3")
  return task
}
