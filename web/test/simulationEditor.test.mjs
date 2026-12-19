import assert from "node:assert/strict"
import test from "node:test"
import { defaults, faultTargets, scenario } from "../src/simulation.ts"
import {
  agentEdits, catalog, changeAgents, fleetIndex, interval, matching, named, page, pageSize, poolEdit, splitEdits, targets, timeline, windowUs,
} from "../src/simulations/editor.ts"

const workload = {
  from: 0, to: 60e6, pipelines: ["kernel/ci"], names: ["compile", "test"],
  agents: [
    { id: "builder", pool: "linux", maxConcurrent: 2, capacity: { cpuMillis: 0 } },
    { id: "gpu-a", pool: "gpu", maxConcurrent: 1, capacity: { cpuMillis: 0 } },
    { id: "gpu-b", pool: "gpu", maxConcurrent: 1, capacity: { cpuMillis: 0 } },
  ],
}
const inventory = catalog(workload)
const options = (d, c = inventory) => targets(c, fleetIndex(c, d))
const gpu = workload.agents.filter(a => a.pool === "gpu")
const maintenance = () => ({
  ...defaults(),
  faults: [{ type: "drain", scope: "agent", target: "gpu-b", at: "3m", duration: "5m", value: 1 }],
})

function edit(draft, agent, patch) {
  const rows = agentEdits(draft.agents, agent, patch)
  return { ...draft, ...changeAgents(draft, inventory, rows) }
}

test("a drain follows a replacement and its reset without mutating a saved scenario", () => {
  const saved = maintenance()
  const original = structuredClone(saved)
  const changed = edit(saved, gpu[1], { cpuMillis: 2500, slots: 0 })
  const wire = scenario(changed, workload)
  assert.deepEqual(wire.remove, ["gpu-b"])
  assert.equal(wire.add[0].capacity.cpuMillis, 2500)
  assert.equal(wire.add[0].maxConcurrent, 0)
  assert.equal(wire.faults[0].agent, wire.add[0].id)
  assert.ok(options(changed).agent.has(wire.faults[0].agent))

  const removed = edit(changed, gpu[1], { remove: true })
  assert.equal(fleetIndex(inventory, removed).poolSize("gpu").count, 1)
  assert.ok(!options(removed).agent.has(removed.faults[0].target))
  const restored = edit(removed, gpu[1], { remove: false })
  assert.deepEqual(restored, changed)
  assert.deepEqual(edit(restored, gpu[1], { cpuMillis: 0, slots: 1 }), saved)
  assert.deepEqual(saved, original)
  assert.equal(gpu[1].capacity.cpuMillis, 0)
})

test("fault targets reflect shrinking, round-robin clones and resizing after removals", () => {
  const draft = { ...maintenance(), fleet: [{ name: "gpu", replicas: 5 }] }
  draft.faults[0].target = "gpu-b~sim-1"
  const changed = edit(draft, gpu[1], { slots: 2 })
  const next = options(changed)
  assert.deepEqual(next.agent.items, [
    "builder", "gpu-a", "gpu-b~replacement", "gpu-a~sim-1", "gpu-b~replacement~sim-1", "gpu-a~sim-2",
  ])
  assert.equal(changed.faults[0].target, "gpu-b~replacement~sim-1")
  const removed = edit(changed, gpu[0], { remove: true })
  assert.equal(fleetIndex(inventory, removed).poolSize("gpu").count, 5)
  assert.ok(options(removed).agent.has("gpu-b~replacement~sim-4"))
  const shrink = replicas => options({ ...draft, fleet: [{ name: "gpu", replicas }] })
  assert.deepEqual(shrink(1).agent.items, ["builder", "gpu-a"])
  assert.deepEqual(shrink(0).pool.items, ["linux"])
  assert.deepEqual(shrink(0).agent.items, ["builder"])
})

test("zero traffic, zero probability and zero limits survive submission", () => {
  const w = { ...workload, pipelines: ["release"] }
  const draft = defaults()
  draft.expectations.failedRuns = 0
  draft.workload = named([], { name: "release", frequency: 0 }, false)
  draft.faults.push({ type: "failure", scope: "step", target: "test", at: "0s", duration: "", value: 0 })
  const wire = scenario(draft, w)
  assert.equal(wire.workload.release.frequency, 0)
  assert.equal(wire.faults[0].probability, 0)
  assert.equal(wire.expectations.failedRuns, 0)
})

test("fault marks clip at the horizon, stack overlaps and preserve engine order", () => {
  const fault = maintenance().faults[0]
  const horizon = windowUs("30m", workload)
  const faults = [fault, { ...fault, at: "0s", duration: "3m" }, { ...fault, at: "6m", duration: "0s" },
    { ...fault, at: "29m" }, { ...fault, at: "30m" }]
  const chart = timeline(faults, horizon)
  assert.equal(chart.lanes, 2)
  assert.deepEqual(chart.marks.map(m => [m.index, m.lane, m.start / 60e6, m.end / 60e6]),
    [[1, 0, 0, 3], [0, 0, 3, 8], [2, 1, 6, 30], [3, 0, 29, 30]])
  assert.equal(faults[0], fault)
  assert.equal(windowUs("", workload), 60e6)
  assert.equal(interval({ ...fault, duration: "" }, horizon).end, horizon)
  assert.ok(interval(faults[4], horizon).error)
  assert.ok(interval({ ...fault, at: "bad" }, horizon).error)
})
test("fixed and per-snapshot sizing are exclusive; slot changes preserve either, even in the unnamed pool", () => {
  const w = { ...workload, changes: 3, agents: gpu.map(a => ({ ...a, pool: "" })) }
  const c = catalog(w)
  const draft = defaults()
  draft.fleet = poolEdit([], "", "extraReplicas", 1)
  draft.fleet = poolEdit(draft.fleet, "", "slots", 3)
  assert.deepEqual(scenario(draft, w).fleet, { "": { extraReplicas: 1, slots: 3 } })
  assert.equal(fleetIndex(c, draft).poolSize("").count, 3)
  assert.deepEqual(options(draft, c).pool.items, []) // An empty pool fault is a wildcard on the wire.
  assert.deepEqual(options(draft, c).agent.items, ["gpu-a", "gpu-b", "gpu-a~sim-1"])

  draft.agents = [{ id: "gpu-a", remove: true }]
  draft.fleet = poolEdit(draft.fleet, "", "extraReplicas", 2)
  assert.deepEqual(options(draft, c).agent.items, ["gpu-b", "gpu-b~sim-1", "gpu-b~sim-2"])
  draft.fleet = poolEdit(draft.fleet, "", "replicas", 1)
  // Matching the current count still pins a changing pool to one replica.
  assert.deepEqual(scenario(draft, w).fleet, { "": { replicas: 1, slots: 3 } })
  draft.fleet = poolEdit(draft.fleet, "", "replicas", 0)
  draft.fleet = poolEdit(draft.fleet, "", "slots")
  assert.deepEqual(scenario(draft, w).fleet, { "": { replicas: 0 } })
  assert.deepEqual(options(draft, c).agent.items, [])
  draft.fleet = poolEdit(draft.fleet, "", "extraReplicas", 1)
  assert.deepEqual(scenario(draft, w).fleet, { "": { extraReplicas: 1 } })
  draft.agents.push({ id: "gpu-b", remove: true })
  assert.equal(fleetIndex(c, draft).poolSize("").count, 0)
  assert.deepEqual(options(draft, c).agent.items, [])
  assert.deepEqual(poolEdit(draft.fleet, "", "extraReplicas"), [])
})

test("missing saved targets survive unrelated edits, including a replacement on a different agent", () => {
  const draft = maintenance()
  draft.agents = [{ id: "gone", remove: false, slots: 4 }]
  draft.fleet = [{ name: "missing", replicas: 0 }]
  draft.faults.push({ ...draft.faults[0], target: "gone~replacement" })
  const changed = edit(draft, gpu[1], { slots: 2 })
  const choices = options(changed)
  const index = fleetIndex(inventory, changed)
  assert.deepEqual(splitEdits(index.agents.keys(), inventory.agents), { edited: ["gpu-b"], missing: ["gone"] })
  assert.deepEqual(splitEdits(index.pools.keys(), inventory.members), { edited: [], missing: ["missing"] })
  assert.equal(choices.agent.has("gone~replacement"), false)
  assert.equal(choices.pool.has("missing"), false)
  assert.equal(choices.agent.has(changed.faults[0].target), true)
  assert.deepEqual(changed.faults[1], draft.faults[1])
  assert.deepEqual(changed.agents[0], draft.agents[0])
  assert.deepEqual(changed.fleet, draft.fleet)
  assert.throws(() => scenario(changed, workload), /gone/)
  const reset = changeAgents(changed, inventory, [])
  assert.deepEqual(reset.faults.map(f => f.target), ["gpu-b", "gone"])
})

test("clone naming skips real IDs, and faults on a real suffixed ID follow its replacement", () => {
  const id = "gpu-a~sim-1"
  const w = { ...workload, agents: [...gpu, { ...gpu[0], id }] }
  const c = catalog(w)
  const draft = maintenance()
  draft.fleet = [{ name: "gpu", replicas: 4 }]
  draft.faults[0].target = id
  const projected = options(draft, c)
  assert.deepEqual(projected.agent.items, ["gpu-a", id, "gpu-b", "gpu-a~sim-2"])
  const row = { id, remove: false, cpuMillis: 1200 }
  const changed = { ...draft, ...changeAgents(draft, c, [row]) }
  assert.equal(changed.faults[0].target, scenario(changed, w).add[0].id)
  assert.ok(options(changed, c).agent.has(changed.faults[0].target))
})

test("an empty summary still offers service and storage faults, without invalid implicit targets", () => {
  const c = catalog({ ...workload, pipelines: null, names: null, agents: null })
  const choices = options(defaults(), c)
  for (const scope of ["pipeline", "step", "agent", "pool"]) {
    assert.deepEqual(choices[scope].items, [])
    assert.equal(choices[scope].has(""), false)
  }
  assert.ok(choices.service.has("network"))
  assert.ok(choices.storage.has("s3"))
  for (const [type, scopes] of Object.entries(faultTargets)) {
    for (const scope of scopes) {
      const target = options(defaults())[scope].items[0]
      assert.ok(target, `${type} / ${scope}`)
      const fault = { type, scope, target, at: "0s", duration: "", value: .5 }
      const wire = scenario({ ...defaults(), faults: [fault] }, workload).faults[0]
      assert.equal(wire[scope], target)
      assert.equal(wire.duration, undefined)
    }
  }
})

test("large changing catalogs stay pageable beyond 10k, with indexed checks and no lost off-page overrides", () => {
  const count = 30_005
  let reads = 0
  const agents = new Proxy(Array.from({ length: count }, (_, i) => ({ id: `agent-${i}`, pool: `pool-${i}` })), {
    get(target, key) {
      if (typeof key === "string" && /^\d+$/.test(key)) reads++
      return target[key]
    },
  })
  const pipelines = Array.from({ length: count }, (_, i) => `org/build-${i}`)
  const names = pipelines.map(name => `${name}/Test`)
  const large = { ...workload, agents, pipelines, names, changes: 10 }
  const c = catalog(large)
  assert.equal(reads, count)
  const draft = defaults()
  draft.fleet = poolEdit(draft.fleet, "pool-1", "slots", 7)
  const view = fleetIndex(c, draft)
  const choices = targets(c, view)
  for (let i = 0; i < count; i++) {
    assert.equal(view.poolSize(`pool-${i}`).recorded, 1)
    assert.ok(choices.agent.has(`agent-${i}`))
    assert.ok(choices.pool.has(`pool-${i}`))
  }
  assert.equal(reads, count)
  for (const scope of ["agent", "pool", "pipeline", "step"]) {
    const list = choices[scope].items
    assert.equal(list.length, count)
    assert.equal(matching(list, ""), list)
    assert.equal(page(list, 0).items.length, pageSize)
    const last = page(list, count + pageSize)
    assert.equal(last.start + last.items.length, count)
    assert.ok(last.items.length <= pageSize)
    assert.deepEqual(matching(list, "30004"), [list.at(-1)])
    assert.ok(choices[scope].has(last.items.at(-1)))
  }
  const matches = matching(c.step.items, " BuILD-30 ")
  const first = page(matches, 0).items[0]
  draft.steps = named(draft.steps, { name: first, multiplier: .5 }, false)
  const last = page(matches, count).items.at(-1)
  draft.steps = named(draft.steps, { name: last, multiplier: 2 }, false)
  draft.steps = named(draft.steps, { name: first, multiplier: .25 }, false)
  assert.deepEqual(draft.steps.map(r => r.name), [first, last])
  assert.deepEqual(scenario(draft, large).steps, { [first]: { multiplier: .25 }, [last]: { multiplier: 2 } })
  assert.equal(reads, count)
})

test("a draft requesting millions of clones can still be opened and fixed", () => {
  const agents = Array.from({ length: 1_000 }, (_, i) => ({ id: `agent-${i}`, pool: `pool-${i}` }))
  const c = catalog({ ...workload, agents })
  const draft = { ...defaults(), fleet: c.pools.map(name => ({ name, replicas: 10_000 })) }
  const view = fleetIndex(c, draft)
  assert.ok(view.omitClones)
  assert.deepEqual(targets(c, view).agent.items, c.ids)
  assert.equal(draft.fleet.length, agents.length)
  const reduced = { ...draft, fleet: draft.fleet.slice(0, 1) }
  assert.ok(options(reduced, c).agent.has("agent-0~sim-9999"))
})
