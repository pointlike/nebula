import assert from "node:assert/strict"
import { test } from "node:test"
import { setImmediate } from "node:timers/promises"
import { all, child, input, map, mapSettled, pipeline, settled, sleep, step, type Pipeline } from "@nebula/sdk"
import { run, signal } from "@nebula/sdk/events"
import { log } from "@nebula/sdk/telemetry"
import {
  assertCalls, assertChildRuns, assertDependsOn, mock, mockChild, mockSequence, mockSet, simulate,
  type Fixture, type SimulationResult,
} from "@nebula/sdk/testing"

const read = step<() => string>("read")
const format = pipeline("format", (text: string, n: number) => text.repeat(n))

test("mockChild layers by declaration, independently of same-name steps, inline calls and other pipelines", async () => {
  const other = pipeline("format", () => "other")
  const send = step<string, string>("format")
  const defaults = mockSet(mock(read, "a"), mock(send, text => text), mockChild(format, "default"))
  const custom = mockSet(defaults, mockChild(format, async (text, n, info) => {
    await setImmediate()
    assert.throws(() => run.id, /named run/)
    return `${info.parentRunId}:${text.toUpperCase()}:${n}`
  }))
  const job = pipeline("job", () => {
    child(format, "unused", 3)
    const tag = child(format, read(), 2)
    return all([tag, send(tag), format("b", 2), child(other)])
  })
  const result = await simulate(job(), { runId: "release", overrides: custom })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, ["release:A:2", "release:A:2", "bb", "other"])
  assertChildRuns(result, format, 1)
  assertChildRuns(result, format, [["a", 2]])
  assertChildRuns(result, other, [[]])
  assertCalls(result, send, [["release:A:2"]])
  const [call] = result.calls(format)
  assert.equal(call.result, undefined)
  assert.equal(call.output, "release:A:2")
  assertDependsOn(result, call, read, "data")
  assertDependsOn(result, send, call, "data")
  assert.throws(() => assertChildRuns(result, format, 2), {
    code: "ERR_ASSERTION", message: /Expected 2 child runs.*received 1.*child-.*passed/s, actual: 1, expected: 2,
  })
  assert.throws(() => assertChildRuns(result, format, [["x", 2]]), /"format" child run 1.*Expected: .*'x'.*Received: .*'a'/s)
  await assert.rejects(simulate(job(), { overrides: [...defaults, mockChild(format, "extra")] }), /Duplicate child mock/)
  const original = await simulate(child(format, "a", 2), { overrides: defaults })
  assert.equal(original.status, "passed")
  assert.equal(original.output, "default")
})

test("concurrent simulations isolate each child's resolver, run ID, telemetry and step attempts", async () => {
  const shared = read()
  const worker = pipeline("worker", async () => {
    const text = await shared
    await log.info(run.id)
    return { text, id: run.id }
  })
  const task = pipeline("root", async () => {
    const [a, b, text] = await all([child(worker), child(worker), shared])
    return { a, b, text, id: run.id }
  })()
  function start(runId: string) {
    return simulate(task, { runId, overrides: [mock(read, async () => { await setImmediate(); return runId })] })
  }
  const results = await Promise.all([start("rún-🌍"), start("other")])
  for (const result of results) {
    assert.equal(result.status, "passed")
    const [a, b] = result.calls(worker)
    const { runId } = result
    assert.deepEqual(result.output, {
      a: { text: runId, id: a.runId }, b: { text: runId, id: b.runId }, text: runId, id: runId,
    })
    assert.notEqual(a.runId, b.runId)
    assert.deepEqual(result.logs, [])
    assertCalls(result, read, 1)
    const keys = new Set([result.calls(read)[0].idempotencyKey])
    for (const call of [a, b]) {
      assert.equal(result.trace[call.id - 1].childId, call.runId)
      assert.ok(call.result)
      assert.equal(call.result.runId, call.runId)
      assert.deepEqual(call.result.trace.map(row => [row.id, row.parent, row.name]), [[1, 0, "worker"], [2, 1, "read"]])
      assert.deepEqual(call.result.logs.map(log => log.message), [call.runId])
      assertCalls(call.result, read, 1)
      keys.add(call.result.calls(read)[0].idempotencyKey)
    }
    assert.equal(keys.size, 3)
  }
  const id = "child-dce8fca7f845f75397469456682327bab9f9e73dc3712e08086bc55dd494f0bb"
  assert.equal(results[0].calls(worker)[0].runId, id)
  assert.notEqual(results[1].calls(worker)[0].runId, id)
})

test("child arguments and results cross JSON boundaries for real and mocked runs", async () => {
  const update = pipeline("update", (items: number[]) => { items.push(2); return items })
  const fixture = [1, 2]
  const job = pipeline("job", async () => {
    const input = [1]
    const output = await child(update, input)
    output.push(3)
    return { input, output }
  })
  for (const overrides of [[], [mockChild(update, items => { items.push(4); return fixture })]]) {
    const result = await simulate(job(), { overrides })
    assert.equal(result.status, "passed")
    assert.deepEqual(result.output, { input: [1], output: [1, 2, 3] })
    assertChildRuns(result, update, [[[1]]])
    const [call] = result.calls(update)
    assert.deepEqual(call.input, [1])
    assert.deepEqual(call.output, [1, 2])
    assert.deepEqual(fixture, [1, 2])
  }
  const invalid = pipeline("invalid", (n: bigint) => n)
  const result = await simulate(child(invalid, 1n))
  assert.equal(result.status, "failed")
  assert.equal(result.trace[0].status, "failed")
  assertChildRuns(result, invalid, 0)
})

test("step permits span child runs while calls stay with their owners", async () => {
  const write = step<string, string>("write", { concurrency: { group: "db", limit: 1 } })
  const worker = pipeline("writer", (text: string) => write(text))
  const parent = pipeline("batch", () => all([child(worker, "a"), child(worker, "b"), write("c")]))
  let active = 0, peak = 0
  const result = await simulate(parent(), { overrides: [mock(write, async text => {
    peak = Math.max(peak, ++active)
    await setImmediate()
    active--
    return text
  })] })
  assert.equal(peak, 1)
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, ["a", "b", "c"])
  assertCalls(result, write, [["c"]])
  for (const call of result.calls(worker)) assertCalls(call.result!, write, [call.args])
})

test("optional child mocks receive the supplied tuple separately from metadata", async () => {
  const greet = pipeline("greet", (name: string = "default") => name)
  const fixture: Fixture<typeof greet> = {
    withArgs: async ([name = "default"], info) => {
      assert.equal(info.parentRunId, "parent")
      return name.toUpperCase()
    },
  }
  const job = all([child(greet), child(greet, undefined), child(greet, "Ada")])
  const result = await simulate(job, { runId: "parent", overrides: [mockChild(greet, fixture)] })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, ["DEFAULT", "DEFAULT", "ADA"])
  assertChildRuns(result, greet, [[], [], ["Ada"]])
})

test("missing child values cross the same JSON boundary for fixtures and history", async () => {
  const echo = pipeline("echo", (text?: string) => text)
  const fixture = mockChild(echo, { withArgs: ([text]) => text })
  for (const overrides of [[], [fixture]]) {
    const result = await simulate(child(echo), { overrides })
    assert.equal(result.status, "passed")
    assert.equal(result.output, null)
    const [call] = result.calls(echo)
    assert.equal(call.status, "passed")
    call.output satisfies string | null
    assert.equal(call.output, null)
  }
})

test("rest child mocks receive no extra arguments, even for an empty list", async () => {
  const sum = pipeline("sum", (...values: number[]) => values.reduce((a, b) => a + b, 0))
  const result = await simulate(all([child(sum), child(sum, 1, 2)]), { overrides: [
    mockChild(sum, { withArgs: (values, info) => values.length + info.elapsedMs }),
  ] })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, [0, 2])
})

test("omitted schema input uses real defaults or leaves room for fixture metadata", async () => {
  const build = pipeline("build", params => params.tag, { inputs: { tag: input.string({ default: "main" }) } })
  const task = child(build)
  const real = await simulate(task)
  assert.equal(real.status, "passed")
  assert.equal(real.output, "main")
  const mocked = await simulate(task, { overrides: [
    mockChild(build, (params, info) => params?.tag ?? info.runId),
  ] })
  assert.equal(mocked.status, "passed")
  assert.equal(mocked.output, mocked.calls(build)[0].runId)
  assertChildRuns(mocked, build, [[]])
  const supplied = await simulate(child(build, { tag: "next" }), { overrides: [
    mockChild(build, (params, info) => `${params?.tag}:${info.name}`),
  ] })
  assert.equal(supplied.status, "passed")
  assert.equal(supplied.output, "next:build")
})

test("sibling sleeps, receipts and retries share time, with local fixture state and elapsed times", async () => {
  const ready = signal("ready", () => run.id)
  const fetch = step<void, string>("fetch", { retry: { attempts: 2, delay: 7 } })
  const wait = ready({ key: "shared", timeout: 100 })
  const worker = pipeline("worker", async (delay: number) => {
    const receipt = await wait
    if (receipt.status !== "received" || receipt.data !== run.id) throw Error("missing receipt")
    await sleep(delay)
    return fetch()
  })
  const job = pipeline("job", async () => {
    await sleep(10)
    const [a, b] = await all([child(worker, 20), child(worker, 5), wait])
    await sleep(2)
    return [a, b]
  })
  const attempts: number[] = []
  const result = await simulate(job(), {
    signals: [{ signal: ready, key: "shared", after: 4, data: true }],
    overrides: [mockSequence(fetch, Error("busy"), ({ elapsedMs }) => {
      attempts.push(elapsedMs)
      return "ok"
    })],
  })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, ["ok", "ok"])
  assert.equal(result.elapsedMs, 43)
  assert.deepEqual(attempts, [16, 31])
  assertChildRuns(result, worker, [[20], [5]])
  const calls = result.calls(worker)
  assert.deepEqual(calls.map(c => [c.elapsedMs, c.result?.elapsedMs]), [[10, 31], [10, 16]])
  assert.deepEqual(calls[0].result?.calls(fetch).map(c => [c.attempt, c.elapsedMs]), [[1, 24], [2, 31]])
  assertCalls(result, fetch, 0)
})

test("nested cancellation wins ties and cannot be caught by a child, parent or settled join", async () => {
  const events: string[] = []
  const work = step("work", { retry: { attempts: 2, delay: 10 } })
  const leaf = pipeline("leaf", async () => {
    try { await work() } catch { events.push("caught") }
  })
  const middle = pipeline("middle", () => child(leaf))
  const job = pipeline("job", async () => {
    await sleep(5)
    await settled([child(middle), sleep(30)])
    events.push("joined")
  })
  const result = await simulate(job(), { cancelAt: 15, overrides: [mock(work, Error("busy"))] })
  assert.equal(result.status, "failed")
  assert.ok(result.error instanceof Error && result.error.name === "AbortError")
  assert.equal(result.elapsedMs, 15)
  const nested = result.calls(middle)[0].result!
  const inner = nested.calls(leaf)[0].result!
  assert.equal(inner.elapsedMs, 10)
  assertCalls(inner, work, 1)
  assert.deepEqual(events, [])
  for (const run of [result, nested, inner]) assert.ok(run.trace.every(row => row.status !== "pending"))
})

test("a failed parent stops its unfinished subtree without canceling unrelated runs", async () => {
  const events: string[] = []
  const leaf = pipeline("leaf", async (delay: number) => {
    await sleep(delay)
    if (delay === 1) throw Error("stop")
    events.push(`finished ${delay}`)
  })
  const branch = pipeline("branch", () => map([1, 100, 200], { concurrency: 2 }, n => child(leaf, n)))
  const job = pipeline("job", async () => {
    const [branchResult] = await settled([child(branch), child(leaf, 5)])
    return branchResult.status
  })
  const result = await simulate(job())
  assert.equal(result.status, "passed")
  assert.equal(result.output, "failed")
  assert.equal(result.elapsedMs, 5)
  assert.deepEqual(events, ["finished 5"])
  const failed = result.calls(branch)[0].result!
  assertChildRuns(failed, leaf, [[1], [100]])
  assert.equal(failed.calls(leaf)[1].result!.elapsedMs, 1)
})

test("returning a race winner cannot detach a slower child", async () => {
  let published = false
  const publish = pipeline("publish", async () => {
    await sleep(100)
    published = true
  })
  const job = pipeline("parent", () => Promise.race([child(publish), sleep(1)]))
  const canceled = await simulate(job(), { cancelAt: 50 })
  assert.equal(canceled.status, "failed")
  assert.match(String(canceled.error), /AbortError/)
  assert.equal(canceled.elapsedMs, 50)
  assert.equal(published, false)

  const result = await simulate(job())
  assert.equal(result.status, "passed")
  assert.equal(result.elapsedMs, 100)
  assert.equal(published, true)
})

test("settled cannot turn an interrupted child effect into an ordinary rejection", async () => {
  const worker = pipeline("worker", () => read())
  let continued = false
  const parent = pipeline("parent", async () => {
    await settled([child(worker)])
    continued = true
  })
  const result = await simulate(parent(), {
    overrides: [mock(read, "lost")], interruptions: [{ step: read, after: "execution" }],
  })
  assert.equal(result.status, "failed")
  assert.equal(continued, false)
  assert.equal(result.calls(worker)[0].result?.calls(read)[0].status, "interrupted")
})

test("settled child failures preserve call history, while blocked children have no runs", async () => {
  const worker = pipeline("worker", (n: number) => {
    if (!n) throw Error("bad item")
    return n + 1
  })
  const job = pipeline("job", async () => {
    const items = await mapSettled([0, 1], { concurrency: 2 }, n => child(worker, n))
    const [failed, blocked] = await settled([child(format, "a", 2), child(format, read(), 1)])
    return [...items, failed, blocked].map(item => item.status === "passed" ? item.value : String(item.error))
  })
  const offline = Error("offline")
  const result = await simulate(job(), { overrides: [mockChild(format, offline), mock(read, Error("missing"))] })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, ["Error: worker: pipeline failed: Error: bad item", 2, "Error: format: offline", "Error: read: missing"])
  assertChildRuns(result, worker, [[0], [1]])
  assert.equal(result.calls(worker)[0].result?.status, "failed")
  assertChildRuns(result, format, 1)
  assert.equal(result.calls(format)[0].error, offline)
  assert.deepEqual(result.trace.filter(row => row.name === "format").map(row => row.status), ["failed", "blocked"])
})

test("real child errors have the engine's rejection formatting and recursive depth bound", async () => {
  const bad = pipeline("bad", () => { throw Object.create(null) })
  const failed = await simulate(child(bad))
  assert.equal(failed.status, "failed")
  assert.match(String(failed.error), /bad: pipeline failed with an unprintable rejection/)
  const recursive: Pipeline<[number], number> = pipeline("recur", (n: number) => n ? child(recursive, n - 1) : 0)
  assert.equal((await simulate(recursive(32))).status, "passed")
  const deep = await simulate(recursive(33))
  assert.equal(deep.status, "failed")
  assert.match(String(deep.error), /maximum child depth of 32 exceeded/)
})

function verifyTypes(result: SimulationResult) {
  const optional = pipeline("optional", (name: string = "default") => name)
  mockChild(optional, "default")
  mockChild(optional, Error("offline"))
  // @ts-expect-error a positional fixture cannot tell omission from metadata
  mockChild(optional, (name?: string) => name ?? "default")
  // @ts-expect-error reusable fixtures must also keep metadata out of the argument tuple
  const positional: Fixture<typeof optional> = (name?: string) => name ?? "default"
  // @ts-expect-error the tuple callback must return the declared result type
  mockChild(optional, { withArgs: () => 1 })
  const rest = pipeline("rest", (...names: string[]) => names.length)
  // @ts-expect-error rest arguments leave no fixed slot for metadata
  mockChild(rest, () => 1)
  const trailing = pipeline("trailing", (text: string | undefined): unknown => text)
  // @ts-expect-error trailing undefined is omitted and cannot reserve a metadata slot
  mockChild(trailing, (text?: string) => text)
  const broad = pipeline("broad", (name?: string): object => ({ name }))
  // @ts-expect-error a function cannot bypass the tuple requirement as an object fixture
  mockChild(broad, (name?: string) => ({ name }))
  const [call] = result.calls(format)
  call.args satisfies [string, number]
  call.input satisfies [string, number]
  call.result satisfies SimulationResult<string> | undefined
  if (call.status === "passed") call.output satisfies string
  mockSet(mockChild(format, (text, n, info) => `${text.repeat(n)}:${info.runId}`))
  // @ts-expect-error a step is not a child pipeline
  mockChild(read, "bad")
  // @ts-expect-error the child returns a string
  mockChild(format, 2)
  // @ts-expect-error async fixtures must match the child output
  mockChild(format, async () => false)
  // @ts-expect-error the second argument is a number
  mockChild(format, (text, n: string) => text + n)
  // @ts-expect-error child assertions need the pipeline, not its lazy task
  assertChildRuns(result, format("a", 2), 1)
  // @ts-expect-error expected tuples use the resolved argument types
  assertChildRuns(result, format, [[read(), 2]])
  // @ts-expect-error step assertions take a handler reference, not a pipeline
  assertCalls(result, format, 1)
}
