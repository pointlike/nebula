import assert from "node:assert/strict"
import { test } from "node:test"
import { setImmediate } from "node:timers/promises"
import { all, pipeline, sleep, step } from "@nebula/sdk"
import { signal } from "@nebula/sdk/events"
import { assertCalls, assertDependsOn, mock, mockSequence, mockSet, simulate, type SimulationResult } from "@nebula/sdk/testing"

const read = step<() => string>("read")
const send = step<(tag: string, version: number) => string>("send", {
  recovery: "repeat", retry: { attempts: 2, delay: "1s" },
})
const defaults = mockSet(mock(read, "main"), mock(send, (tag, n) => `${tag}:${n}`))

test("mock sets layer by registry name without changing the source sets or plain array rules", async () => {
  const task = send(read(), 1)
  const other = mockSet(mock("read", "dev"), mock("send", "ignored"))
  const custom = mockSet(defaults, other, mock(send, (tag, n) => `${tag}-${n}`))
  const [a, b, c] = await Promise.all([defaults, custom, other].map(overrides => simulate(task, { overrides })))
  for (const result of [a, b, c]) assert.equal(result.status, "passed")
  assertCalls(a, read, [[]])
  assertCalls(b, send, [["dev", 1]])
  assert.deepEqual([a, b, c].map(result => result.status === "passed" && result.output), ["main:1", "dev-1", "ignored"])
  await assert.rejects(simulate(task, { overrides: [...defaults, ...other] }), /Duplicate mock for "read"/)
})

test("one sequence restarts per run, consuming interrupted calls and retries in dispatch order", async () => {
  const busy = Error("busy")
  const overrides = mockSet(defaults, mockSequence(send, "lost", busy, async (tag, n, info) => {
    await setImmediate()
    return `${tag}:${n}:${info.attempt}`
  }))
  const task = send(read(), 2)
  const run = () => simulate(task, { overrides, interruptions: [{ step: send, after: "execution" }] })
  for (const result of [...await Promise.all([run(), run()]), await run()]) {
    assert.equal(result.status, "passed")
    assert.equal(result.output, "main:2:3")
    assertCalls(result, send, [["main", 2], ["main", 2], ["main", 2]])
    assert.deepEqual(result.calls(send).map(c => [c.status, c.elapsedMs]), [
      ["interrupted", 0], ["failed", 0], ["passed", 1000],
    ])
    assert.equal(result.calls(send)[1].error, busy)
  }
})

test("parallel calls reserve entries before awaiting and repeat the final fixture", async () => {
  const sum = step<(values: number[]) => number>("sum")
  const result = await simulate(all([sum([3]), sum([4]), sum([5])]), {
    overrides: [mockSequence(sum, async values => { await setImmediate(); return values[0] }, 8)],
  })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, [3, 8, 8])
  assertCalls(result, sum, [[[3]], [[4]], [[5]]])
  assert.throws(() => assertCalls(result, "sum", [[3], [4], [5]]), /"sum" call 1/)
  // @ts-expect-error a sequence cannot be empty
  assert.throws(() => mockSequence(sum), /at least one/)
})

test("assertions distinguish direct data and control edges, including repeated calls and joins", async () => {
  const job = pipeline("job", async () => {
    const tag = read()
    await all([send(tag, 1), send("other", 2)])
    return send("done", 3)
  })
  const result = await simulate(job(), { overrides: defaults })
  assert.equal(result.status, "passed")
  assertCalls(result, send, 3)
  // The independent send is ready before the one waiting for read.
  const [other, main, last] = result.calls(send)
  assertDependsOn(result, send, read, "data")
  assertDependsOn(result, main, result.calls(read)[0])
  assertDependsOn(result, "all", other, "control")
  assertDependsOn(result, last, "all")
  assert.throws(() => assertDependsOn(result, other, read), /"send" to depend on "read"/)
  assert.throws(() => assertDependsOn(result, main, read, "control"), /control edge.*\nActual: .*data: \[#\d+ "read"\]/)
  assert.throws(() => assertDependsOn(result, last, main), /control: \[#\d+ "all"\]/)
  assert.throws(() => assertDependsOn(result, "missing", main), /No matching consumer.*"job"/)
  assert.throws(() => assertCalls(result, send, [["other", 2], ["wrong", 1], ["done", 3]]), {
    code: "ERR_ASSERTION", message: /"send" call 2.*attempt 1 at 0ms.*\nExpected: .*wrong.*\nReceived: .*main/,
    actual: [["other", 2], ["main", 1], ["done", 3]],
    expected: [["other", 2], ["wrong", 1], ["done", 3]],
  })
})

test("failed assertions explain retries and blocked steps", async () => {
  const result = await simulate(send(send("main", 1), 2), {
    overrides: [mockSequence("send", Error("first"), Error("offline"))],
  })
  assert.equal(result.status, "failed")
  assert.throws(() => assertCalls(result, send, 1), /received 2.*\nCalls: .*attempt 2 at 1000ms \(failed\).*offline/s)
  const blocked = await simulate(send(read(), 1), { overrides: [mock(read, Error("no tag"))] })
  assertCalls(blocked, send, 0)
  assertDependsOn(blocked, send, read)
  assert.throws(() => assertCalls(blocked, send, 1), /"send" \(blocked\).*read: no tag/s)
})

test("argument diagnostics pinpoint the first differing leaf, with a bounded preview and assertion site", async () => {
  const save = step<unknown>("save")
  const prefix = "a".repeat(20_000)
  const payload = { files: [{ "file.name": prefix + "main", count: 3 }] }
  const result = await simulate(save(payload), { overrides: [mock(save, undefined)] })
  const other = { files: [{ "file.name": prefix + "next", count: 4 }] }
  assert.throws(() => assertCalls(result, save, [[other]]), error => {
    assert.ok(error instanceof assert.AssertionError)
    assert.ok(error.message.length < 1024)
    assert.match(error.message, /args\[0\]\.files\[0\]\["file\.name"\] \(string offset 20000\)/)
    assert.match(error.message, /Expected: .*next.*\nReceived: .*main/)
    assert.match(error.message, /testing-helpers\.test\.ts:\d+:\d+/)
    assert.deepEqual(error.actual, [[payload]])
    assert.deepEqual(error.expected, [[other]])
    return true
  })
  assert.throws(() => assertCalls(result, save, [[{ files: [] }]]), /args\[0\]\.files\[0\]\.\nExpected: <missing>/)
  assert.throws(() => assertCalls(result, save, [[{ ...payload, tag: null }]]), /args\[0\]\.tag\.\nExpected: null\nReceived: <missing>/)
})

test("virtual cancellation cuts off backoff, sleeps and tied receipts outside pipeline catch", async () => {
  const events: string[] = []
  const ready = signal("ready", () => { events.push("decoded") })
  const job = pipeline("job", async () => {
    await sleep("2s")
    try {
      await all([send(read(), 1), sleep("1s"), ready({ key: "a", timeout: "1h" })])
    } catch { events.push("caught") }
    return send("done", 2)
  })
  const overrides = mockSet(defaults, mockSequence(send, Error("try later"), "ok"))
  for (const cancelAt of [2500, 3000]) {
    const result = await simulate(job(), {
      overrides, cancelAt, signals: [{ signal: ready, key: "a", after: "3s", data: true }],
    })
    assert.equal(result.status, "failed")
    assert.ok(result.error instanceof Error && result.error.name === "AbortError")
    assert.equal(result.elapsedMs, cancelAt)
    assertCalls(result, read, 1)
    assertCalls(result, send, [["main", 1]])
    assert.equal(result.calls(send)[0].elapsedMs, 2000)
    assert.equal(result.calls(send)[0].status, "failed")
    assert.deepEqual(result.trace.filter(row => row.status !== "blocked").map(row => [row.name, row.status]), [
      ["sleep", "passed"], ["read", "passed"],
    ])
  }
  assert.deepEqual(events, [])
})

test("cancellation at zero preempts demand; unused deadlines do not extend or mask a run", async () => {
  let started = 0
  const job = pipeline("job", () => { started++; return sleep(10) })()
  await assert.rejects(simulate(job, { cancelAt: -1 }), /Invalid duration/)
  const canceled = await simulate(job, { cancelAt: 0 })
  assert.equal(canceled.status, "failed")
  assert.equal(canceled.elapsedMs, 0)
  assert.equal(started, 0)
  const passed = await simulate(job, { cancelAt: "1h" })
  assert.equal(passed.status, "passed")
  assert.equal(passed.elapsedMs, 10)
  const missing = await simulate(read(), { cancelAt: 5 })
  assert.equal(missing.status, "failed")
  assert.match(String(missing.error), /No mock/)
})

test("a race winner waits for outstanding retries and can still be canceled", async () => {
  const race = pipeline("race", () => Promise.race([sleep(10).then(() => "early"), send("tag", 1)]))
  const overrides = [mockSequence(send, Error("busy"), "late")]
  const canceled = await simulate(race(), { cancelAt: 20, overrides })
  assert.equal(canceled.status, "failed")
  assert.ok(canceled.error instanceof Error && canceled.error.name === "AbortError")
  assert.equal(canceled.elapsedMs, 20)
  assertCalls(canceled, send, 1)
  assert.equal(canceled.trace.find(row => row.name === "send")?.status, "blocked")

  const result = await simulate(race(), { overrides })
  assert.equal(result.status, "passed")
  assert.equal(result.output, "early")
  assert.equal(result.elapsedMs, 1000)
  assertCalls(result, send, 2)
})

function verifyTypes(result: SimulationResult<string>) {
  const tuples: readonly [readonly [string, number]] = [["tag", 1]]
  assertCalls(result, send, tuples)
  mockSet(defaults, mockSequence(send, Error(), (tag, n, { attempt }) => `${tag.toUpperCase()}-${n + attempt}`))
  // @ts-expect-error an attempt has no third business argument
  mockSequence(send, "ok", (tag, n, extra: string) => extra)
  // @ts-expect-error the first parameter is a string
  mockSequence(send, tag => tag.toFixed())
  // @ts-expect-error all outcomes must match the handler result
  mockSequence(send, "ok", async () => 1)
  // @ts-expect-error no argument to read
  assertCalls(result, read, [["file"]])
  // @ts-expect-error the tuple must include a numeric version
  assertCalls(result, send, [["main", "oops"]])
  // @ts-expect-error a call must include every argument
  assertCalls(result, send, [["main"]])
  // @ts-expect-error tasks are not invocations
  assertDependsOn(result, send, read())
  // @ts-expect-error only direct data or control edges
  assertDependsOn(result, send, read, "parent")
  // @ts-expect-error invalid duration unit
  void simulate(read(), { cancelAt: "1w" })
}
