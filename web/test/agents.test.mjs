import assert from "node:assert/strict"
import test from "node:test"
import {
  allocation, blocker, canApply, coverage, initial, matching, safeToStop, status, upgradeBatch,
} from "../src/cluster/agentState.ts"

const available = {
  id: "worker", pool: "build", os: "linux", arch: "arm64", state: "available", connected: true, healthy: true,
  labels: ["arm", "fast"], handlers: ["test.exec"], bindings: [{ name: "source" }],
  maxConcurrent: 2, running: 1, capacity: { cpuMillis: 1000, memory: 2048 }, used: { cpuMillis: 250, memory: 384 },
  reserved: { cpuMillis: 50, memory: 256 },
}

test("clearance requires a live maintenance state and no outstanding work", () => {
  const ready = { ...available, state: "maintenance", maintenance: true, draining: true, running: 0 }
  assert.ok(safeToStop(ready, true))
  assert.ok(!safeToStop(ready, false))
  for (const change of [
    { state: "verifying" }, { state: "draining" }, { maintenance: false }, { connected: false },
    { healthy: false }, { quarantined: true }, { blockers: ["unresolved recovery"] },
    { pins: 1 }, { receipts: 1 }, { pending: 1 }, { running: 1 },
  ]) assert.ok(!safeToStop({ ...ready, ...change }, true), JSON.stringify(change))
  const fallback = { draining: true, maintenance: true }
  assert.equal(status(fallback), "draining")
  assert.ok(!safeToStop(fallback, true))
})

test("independent holds preserve offline and rollout release guards", () => {
  const held = { ...available, maintenance: true, manualDrain: true, quarantined: true, running: 0, state: "quarantined" }
  const offline = { ...held, connected: false }
  const batch = upgradeBatch({ phase: "entering", plan: { batches: [{ ids: [held.id] }] }, index: 0 })
  for (const action of ["enter", "drain", "quarantine"]) assert.ok(!canApply(held, action))
  for (const action of ["exit", "release", "undrain"]) assert.ok(canApply(held, action))
  for (const action of ["exit", "release"]) {
    assert.match(blocker(offline, action, new Set()), /offline/)
    assert.match(blocker({ ...held, blockers: ["pinned workspaces"] }, action, new Set()), /pinned workspaces/)
    assert.equal(blocker(held, action, new Set()), "")
  }
  assert.equal(blocker(offline, "undrain", batch), "")
  assert.match(blocker(held, "exit", batch), /upgrade/)
  assert.equal(blocker(held, "release", batch), "")
})

test("filters intersect capabilities, health and state without treating missing telemetry as a failure", () => {
  const rows = [
    available,
    { ...available, id: "verify", labels: ["arm"], state: "verifying", running: 0 },
    { ...available, id: "offline", labels: null, handlers: null, connected: false, healthy: false, state: "offline" },
    { id: "local", labels: null, handlers: null, running: 2 },
  ]
  const find = f => matching(rows, { ...initial, ...f }).map(a => a.id)
  assert.deepEqual(find({ query: "TEST.exec", pool: "build", platform: "linux/arm64", labels: ["fast", "arm"] }), ["worker"])
  assert.deepEqual(find({ state: "verifying", metric: "connected" }), ["verify"])
  assert.deepEqual(find({ health: "Unhealthy" }), ["offline"])
  assert.deepEqual(find({ metric: "slots" }), ["local", "worker", "offline", "verify"])
  assert.equal(rows[0], available)
})

test("capacity aggregates retain fractional cores and small allocations even with an unlimited member", () => {
  const agents = [available, { ...available, maxConcurrent: 0, capacity: { cpuMillis: 500, memory: 0 }, reserved: { cpuMillis: 0, memory: 0 } }]
  assert.deepEqual(allocation(agents, "cpuMillis"), { total: 1500, used: 500, reserved: 50 })
  assert.deepEqual(allocation(agents, "memory"), { total: 0, used: 768, reserved: 256 })
  assert.deepEqual(allocation(agents, "slots"), { total: 0, used: 2, reserved: 0 })
})

test("removal coverage ignores offline and held providers and respects wildcard handlers", () => {
  const agents = [
    available,
    { ...available, id: "held", manualDrain: true },
    { ...available, id: "gone", state: "offline", connected: false },
    { ...available, id: "other", pool: "other", labels: ["arm"], handlers: ["*"], bindings: [] },
  ]
  assert.deepEqual(coverage(agents, new Set(["worker"])), {
    count: 1, warnings: [["Pools", ["build"]], ["Labels", ["fast"]], ["Bindings", ["source"]]],
  })
})
