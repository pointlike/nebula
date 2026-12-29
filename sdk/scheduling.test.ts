import { test } from "node:test"
import assert from "node:assert/strict"
import { setImmediate } from "node:timers/promises"
import { all, child, map, pipeline, step } from "@nebula/sdk"
import { exec } from "@nebula/sdk/build"
import { mock, simulate } from "@nebula/sdk/testing"

test("run queue identifiers follow admin grammar without requiring an existing queue", () => {
  for (const queue of ["", "release/linux", "test x", "e\n", ".start", "-start", "α", "a".repeat(101)]) {
    assert.throws(() => pipeline("bad", () => 1, { queue }), /Invalid run queue/)
  }
  for (const queue of ["0", "future.US_1-v2", "a".repeat(100)]) {
    assert.doesNotThrow(() => pipeline("future", () => 1, { queue }))
  }
})

test("jobs cap physical attempts across children without occupying slots during waits", async () => {
  const check = step<string, string>("check", { concurrency: { group: key => key, limit: 1 } })
  const branch = pipeline("branch", (key: string) => all([check(key), check(key + "2")]), { jobs: 1 })
  const run = pipeline("parent", () => all([child(branch, "a"), child(branch, "b"), check("a"), check("c")]),
    { jobs: 2, queueTimeout: "3s" })
  const active = new Set<string>()
  let peak = 0
  const result = await simulate(run(), { overrides: [mock(check, async key => {
    assert(!active.has(key))
    active.add(key)
    peak = Math.max(peak, active.size)
    await setImmediate()
    active.delete(key)
    return key
  })] })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, [["a", "a2"], ["b", "b2"], "a", "c"])
  assert.equal(peak, 2)
  assert.equal(result.trace.find(n => n.kind === "step")?.scheduling?.queueTimeoutMs, 3000)
})

test("group permits serialize matching keys, preserving handler arguments", async () => {
  const write = step<(branch: string, version: number) => string>("publish", {
    concurrency: { group: branch => `publish:${branch}`, limit: 1 },
    resources: { cpu: { min: 0.25, preferred: 2 }, memory: "1.5GiB" },
  })
  const build = pipeline("build", (branch: string) => all([write(branch, 1), write(branch, 2), write("other", 1)]),
    { priority: "low", concurrency: { group: branch => branch, policy: "latest" } })
  let active = 0, peak = 0
  const result = await simulate(build("main"), { overrides: [mock(write, async (branch, version) => {
    peak = Math.max(peak, ++active)
    await setImmediate()
    active--
    return `${branch}:${version}`
  })] })
  assert.equal(peak, 2)
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, ["main:1", "main:2", "other:1"])
  const scheduled = result.trace.find(n => n.name === "publish")!.scheduling!
  assert.equal(scheduled.resources.cpuMillis, 250)
  assert.equal(scheduled.resources.memory, 1610612736)
  assert.equal(scheduled.concurrency?.group, "publish:main")
})

test("bounded mapping preserves order and scheduling is outside the command payload", async () => {
  const job = pipeline("map", () => map([1, 2, 3, 4], { concurrency: 2 }, async n => {
    await exec("check", { argv: ["echo", String(n)], requires: { labels: ["gcc"] } })
    return n
  }))
  const result = await simulate(job(), { overrides: [mock(exec, undefined)] })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, [1,2,3,4])
  assert.deepEqual(result.calls(exec)[0].input, { argv: ["echo","1"] })
  assert.deepEqual(result.trace[1].scheduling?.requires?.labels, ["gcc"])
})

test("conflicting permit limits reject a turn before any handlers run", async () => {
  const first = step<void>("write", { concurrency: { group: "deploy", limit: 1 } })
  const second = step<void>("write", { concurrency: { group: "deploy", limit: 2 } })
  const result = await simulate(all([first(), second()]), { overrides: [mock(first, undefined)] })
  assert.equal(result.status, "failed")
  assert.match(String(result.error), /Conflicting limits/)
  assert.equal(result.calls(first).length, 0)
})

test("a race winner drains previously queued attempts in permit order", async () => {
  const write = step<number, number>("write", { concurrency: { group: "db", limit: 1 } })
  const values = Array.from({ length: 256 }, (_, i) => i)
  const job = pipeline("batch", () => Promise.race(values.map(n => write(n))))
  const result = await simulate(job(), { overrides: [mock(write, async n => {
    await setImmediate()
    return n
  })] })
  assert.equal(result.status, "passed")
  assert.equal(result.output, 0)
  assert.deepEqual(result.calls(write).map(call => call.input), values)
})

test("CPU quantities accept integral millicores and reject finer fractions", async () => {
  for (const value of [1.001, 1.0001]) {
    const job = step<void>("precise", { resources: { cpu: value } })
    const result = await simulate(job(), { overrides: [mock(job, undefined)] })
    if (value === 1.001) {
      assert.equal(result.status, "passed")
      assert.equal(result.trace[0].scheduling?.resources.cpuMillis, 1001)
    } else {
      assert.equal(result.status, "failed")
      assert.equal(result.calls(job).length, 0)
    }
  }
})
