import assert from "node:assert/strict"
import { test } from "node:test"
import { all, map, mapSettled, pipeline, settled, sleep, step } from "@nebula/sdk"
import { mock, simulate } from "@nebula/sdk/testing"

const work = step<number, number>("work")
const echo = mock(work, n => n)

test("re-reading a handle preserves the latest gate, including after a caught failure", async () => {
  const job = pipeline("job", async () => {
    const first = work(1)
    await first
    await work(2)
    await work(await first)
    try { await all([work(4), work(5)]) } catch { return work(await first) }
  })
  const result = await simulate(job(), { overrides: [mock(work, n => {
    if (n === 4) throw Error("failed check")
    return n
  })] })
  assert.equal(result.status, "passed")
  const [, first, second, third, , , join, last] = result.trace
  assert.deepEqual(first.control, [])
  assert.deepEqual(second.control, [first.id])
  assert.deepEqual(third.control, [second.id])
  assert.equal(join.status, "failed")
  assert.deepEqual(last.control, [join.id])
  assert.deepEqual(last.data, [])
})

test("separately observed siblings in an inline pipeline retain both outcomes", async () => {
  const left = work(1), right = work(2)
  const inner = pipeline("inner", async () => {
    await left
    try { await right } catch { /* use the other result */ }
    await left
    return work(left)
  })
  const job = pipeline("job", async () => {
    await settled([left, right])
    await inner()
    return work(3)
  })
  const result = await simulate(job(), { overrides: [mock(work, n => {
    if (n === 2) throw Error("missing")
    return n
  })] })
  assert.equal(result.status, "passed")
  const [, a, b, join, branch, send, last] = result.trace
  assert.deepEqual(branch.control, [join.id])
  assert.equal(send.parent, branch.id)
  assert.deepEqual(send.data, [a.id])
  assert.deepEqual(send.control, [b.id])
  assert.deepEqual(last.control, [branch.id])
  assert.equal(result.calls(work).length, 4)
})

test("shared inputs keep their data edges without acquiring a duplicate control edge", async () => {
  const pair = step<(a: number, b: number) => number>("pair")
  const a = work(1), b = work(2)
  const branch = pipeline("branch", async (useInputs: boolean) => {
    await a
    await b
    return useInputs ? pair(a, b) : pair(1, 2)
  })
  const job = pipeline("job", async () => {
    await all([a, b])
    return all([branch(true), branch(false)])
  })
  const result = await simulate(job(), { overrides: [echo, mock(pair, (x, y) => x + y)] })
  assert.equal(result.status, "passed")
  const ids = result.calls(work).map(call => call.id)
  const [direct, indirect] = result.trace.filter(row => row.name === "pair")
  assert.deepEqual(direct.data, ids)
  assert.deepEqual(direct.control, [])
  assert.deepEqual(indirect.data, [])
  assert.deepEqual(indirect.control, ids)
})

test("separate awaits of already started siblings keep both gates", async () => {
  const job = pipeline("job", async () => {
    const a = work(1), b = work(2)
    const first = Promise.resolve(a), second = Promise.resolve(b)
    await a
    await b
    await first
    await second
    return work(3)
  })
  const result = await simulate(job(), { overrides: [echo] })
  assert.equal(result.status, "passed")
  const [, a, b, last] = result.trace
  assert.deepEqual(b.control, [])
  assert.deepEqual(new Set(last.control), new Set([a.id, b.id]))
})

test("mapping one shared handle adds no duplicate invocation or barrier", async () => {
  const job = pipeline("job", async () => {
    const same = work(1)
    await work(0)
    await map([0, 1], { concurrency: 1 }, () => same)
    await map([0, 1], { concurrency: 2 }, () => same)
    return work(2)
  })
  const result = await simulate(job(), { overrides: [echo] })
  assert.equal(result.status, "passed")
  const [, first, same, last] = result.trace
  assert.equal(result.trace.length, 4)
  assert.deepEqual(same.control, [first.id])
  assert.deepEqual(last.control, [same.id])
})

test("bounded items inherit the entry gate and join in input order across lane reuse", async () => {
  const job = pipeline("job", async () => {
    await work(0)
    const outcomes = await mapSettled([20, 1, 2], { concurrency: 2 }, async delay => {
      await sleep(delay)
      return work(delay)
    })
    await work(99)
    return outcomes.map(r => r.status)
  })
  const result = await simulate(job(), { overrides: [mock(work, n => {
    if (n === 1) throw Error("unavailable")
    return n
  })] })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, ["passed", "failed", "passed"])
  const [entry, first, second, third, last] = result.calls(work)
  assert.deepEqual([first.input, second.input, third.input], [1, 2, 20])
  const delays = result.trace.filter(row => row.kind === "timer")
  for (const delay of delays) assert.deepEqual(delay.control, [entry.id])
  const [join] = result.trace.filter(row => row.kind === "join")
  assert.equal(join.name, "mapSettled")
  assert.deepEqual(join.control, [third.id, first.id, second.id])
  join.control.forEach((id, i) => assert.deepEqual(result.trace[id - 1].control, [delays[i].id]))
  assert.deepEqual(result.trace[last.id - 1].control, [join.id])
})

test("a failed map stops early and isolates work that drains after the catch", async () => {
  const job = pipeline("job", async () => {
    try {
      await map([0, 1, 2, 3], { concurrency: 2 }, async n => {
        if (n === 1) await sleep(20)
        return work(n)
      })
    } catch {
      await work(4)
      await sleep(25)
      return work(5)
    }
  })
  const result = await simulate(job(), { overrides: [mock(work, n => {
    if (n === 2) throw Error("stop")
    return n
  })] })
  assert.equal(result.status, "passed")
  const calls = result.calls(work)
  assert.deepEqual(calls.map(call => call.input), [0, 2, 4, 1, 5])
  const [ok, failed, recovery, , last] = calls
  assert.equal(recovery.elapsedMs, 0)
  const join = result.trace.find(row => row.kind === "join")!
  assert.equal(join.status, "failed")
  assert.deepEqual(join.control, [ok.id, failed.id])
  assert.deepEqual(result.trace[recovery.id - 1].control, [join.id])
  const [, wait] = result.trace.filter(row => row.kind === "timer")
  assert.deepEqual(result.trace[last.id - 1].control, [wait.id])
})

test("overlapping eager collections and a step keep all gates in either completion order", async () => {
  for (const delay of [1, 10]) {
    const job = pipeline("job", async () => {
      const first = map([2, 3], { concurrency: 2 }, n => sleep(n))
      const second = map([5], { concurrency: 1 }, n => sleep(n))
      await sleep(delay)
      await first
      await second
      return work(42)
    })
    const result = await simulate(job(), { overrides: [echo] })
    assert.equal(result.status, "passed")
    const [, a, b, c, step, join, last] = result.trace
    for (const row of [a, b, c, step]) assert.deepEqual(row.control, [])
    assert.deepEqual(join.control, [a.id, b.id])
    assert.deepEqual(new Set(last.control), new Set([step.id, join.id, c.id]))
  }
})

test("successive wide collections have a linear number of edges", async () => {
  const items = Array.from({ length: 128 }, (_, i) => i)
  const job = pipeline("job", async () => {
    await map(items, { concurrency: 8 }, n => work(n))
    await map(items, { concurrency: 1 }, n => work(n))
    await all(items.map(n => work(n)))
  })
  const result = await simulate(job(), { overrides: [echo] })
  assert.equal(result.status, "passed")
  assert.equal(result.calls(work).length, 3 * items.length)
  const edges = result.trace.reduce((n, row) => n + row.control.length + row.data.length, 0)
  assert.ok(edges <= 6 * items.length)
})
