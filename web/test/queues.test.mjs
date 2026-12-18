import assert from "node:assert/strict"
import test from "node:test"
import { blockers, queueTotals, runSteps } from "../src/cluster/queueData.ts"

test("queue metrics are independent of any loaded ready page", () => {
  const idle = { name: "idle", waiting: 0, running: 0, paused: false }
  const paused = { name: "paused", waiting: 10000, running: 9, paused: true, oldestAt: 500 }
  const oldest = { name: "active", waiting: 1, running: 16, paused: false, oldestAt: 200 }
  assert.deepEqual(queueTotals([idle, paused, oldest]), {
    running: 25, queued: 10001, paused: 1, backlogged: 2, peak: 10009, oldest,
  })
  assert.deepEqual(queueTotals([idle]), {
    running: 0, queued: 0, paused: 0, backlogged: 0, peak: 1, oldest: undefined,
  })
})

test("blocker groups count the supplied page only and link to its oldest matching step", () => {
  const ready = [
    { reason: "queue run limit", invocation: 4 },
    { reason: "collecting capacity on agent-3", invocation: 3 },
    { reason: "collecting capacity on agent-3", invocation: 8 },
    { invocation: 1 },
  ]
  assert.deepEqual(blockers(ready), [
    { reason: "collecting capacity on agent-3", first: ready[1], count: 2 },
    { reason: "queue run limit", first: ready[0], count: 1 },
    { reason: "Awaiting placement", first: ready[3], count: 1 },
  ])
  assert.deepEqual(blockers([]), [])
})

test("run links are bounded without hiding preemption on a later lease", () => {
  const active = Array.from({ length: 1000 }, (_, invocation) => ({
    run: "x", invocation, preemptible: invocation === 999,
  }))
  const ready = [{ run: "other" }, { run: "x" }]
  const groups = runSteps(active, ready)
  assert.deepEqual(groups.get("x"), { steps: active.slice(0, 3), preemptible: true, count: 1001 })
  assert.deepEqual(groups.get("other"), { steps: [ready[0]], preemptible: false, count: 1 })
})
