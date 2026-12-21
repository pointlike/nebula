import assert from "node:assert/strict"
import test from "node:test"
import { policy, relatedPipelines, resourceChange } from "../src/cluster/resourceData.ts"
import { agentChange, poolCapacity, poolDemand, poolMembers } from "../src/cluster/poolData.ts"

const state = {
  version: 18, owners: { "queues/shared": "ops.admin.ts", "pools/compute": "ops.admin.ts" },
  config: {
    queues: { ci: { weight: 5, maxConcurrentRuns: 2, description: "Checks" }, shared: { weight: 1 } },
    pools: { ci: { maxAgents: 10 }, compute: {}, old: { archived: true, description: "Retired" } },
    projects: { shop: { defaultQueue: "ci", allowedPools: ["compute"] } },
    settings: { defaultQueue: "shared" },
  },
}

test("edits send just one resource and preserve the operator's version and explicit unlimited limits", () => {
  const update = resourceChange(state, "queues", { action: "edit", name: "ci", weight: 1, limit: 0, description: "" })
  assert.deepEqual(update, { version: 18, config: { queues: { ci: { weight: 1, maxConcurrentRuns: 0, description: "" } } } })
  const archive = resourceChange(state, "queues", { action: "archive", name: "ci" })
  assert.deepEqual(archive.config.queues.ci, { weight: 5, maxConcurrentRuns: 2, description: "Checks", archived: true })
  assert.equal(state.config.queues.ci.archived, undefined)
  const revive = resourceChange(state, "pools", { action: "revive", name: "old" })
  assert.deepEqual(revive.config, { pools: { old: { archived: false, description: "Retired" } } })
  assert.deepEqual(resourceChange(state, "pools", { action: "create", name: "workers", description: "Workers", limit: 6 }),
    { version: 18, config: { pools: { workers: { description: "Workers", maxAgents: 6 } } } })
})

test("manual changes cannot overwrite inactive or manifest-owned resources by reusing their names", () => {
  assert.throws(() => resourceChange(state, "pools", { action: "create", name: "old", limit: 2 }), /Revive/)
  assert.throws(() => resourceChange(state, "queues", { action: "edit", name: "shared", weight: 7, limit: 3 }), /manifest/)
  assert.throws(() => resourceChange(state, "pools", { action: "archive", name: "compute" }), /manifest/)
  assert.throws(() => resourceChange(state, "queues", { action: "create", name: "test", weight: 0, limit: 3 }), /positive/)
  assert.throws(() => resourceChange(state, "pools", { action: "create", name: "test", limit: -1 }), /nonnegative/)
  assert.equal(policy(state, "pools", "constructor"), undefined)
  assert.equal(resourceChange(state, "pools", { action: "create", name: "constructor", limit: 1 }).config.pools.constructor.maxAgents, 1)
})

test("queue relationships follow launch precedence; pool relationships require explicit project references", () => {
  const override = { project: "shop", queue: "ci", metadata: { queue: "shared" } }
  const declared = { project: "shop", metadata: { queue: "shared" } }
  const inherited = { project: "shop", metadata: {} }
  const global = { project: "other", metadata: {} }
  const pipelines = [override, declared, inherited, global]
  assert.deepEqual(relatedPipelines(state, pipelines, "queues", "ci"), [override, inherited])
  assert.deepEqual(relatedPipelines(state, pipelines, "queues", "shared"), [declared, global])
  assert.deepEqual(relatedPipelines(state, pipelines, "pools", "compute"), [override, declared, inherited])
  assert.deepEqual(relatedPipelines(state, pipelines, "pools", "ci"), [])
})

const enrolled = { id: "worker", version: 41, source: "enrolled", pool: "ci" }
test("moves do not inherit stale capacity, and disabled and offline seats remain visible", () => {
  const registrations = [enrolled, { ...enrolled, id: "new" }, { ...enrolled, id: "off", disabled: true }]
  registrations.push({ ...enrolled, id: "retired", source: "revoked", pool: "", disabled: true })
  const agent = { connected: true, healthy: true, state: "available", pool: "ci" }
  const fleet = [
    { ...agent, id: "worker", pool: "old" }, { ...agent, id: "off" },
    { ...agent, id: "shared" }, { ...agent, id: "busy", draining: true },
    { ...agent, id: "retired" },
  ]
  const groups = poolMembers(registrations, fleet)
  assert.equal(groups.has("old"), false)
  assert.equal(groups.has(""), false)
  const ci = groups.get("ci")
  assert.deepEqual(ci.members.map(m => m.id), ["worker", "new", "off", "shared", "busy"])
  assert.deepEqual(ci.connected.map(a => a.id), ["shared", "busy"])
  assert.equal(ci.accepting, 1)
  groups.set("unlisted", { connected: [agent], members: [enrolled], accepting: 1 })
  assert.deepEqual(poolCapacity(["ci", "empty"], groups), { total: 5, available: 1, agents: ci.connected })
})

test("pool work counts assignment transitions exactly once and preserves the sample boundary", () => {
  const queued = { state: "queued", options: { requires: { pool: "ci" } } }
  const offered = { state: "offered", agent: "worker", options: {} }
  const stopping = { ...offered, state: "stopping" }
  const data = poolDemand({
    total: 10000, agents: [enrolled], active: [offered, stopping],
    waiting: [queued, { state: "queued", options: {} }],
  })
  assert.equal(data.total, 10000)
  assert.equal(data.sampled, 2)
  assert.equal(data.groups.size, 1)
  const group = data.groups.get("ci")
  assert.equal(group.running, 1)
  assert.equal(group.waiting, 2)
  assert.deepEqual(group.examples.map(w => w.state), ["queued", "offered", "stopping"])
})

test("a wide turn counts all leases without retaining all its examples or any placement maps", () => {
  const active = Array.from({ length: 2000 }, (_, i) => ({
    state: "running", agent: "worker", run: "x", queue: "ci", handler: "test", invocation: i + 1, attempt: 1,
  }))
  const waiting = [{ state: "queued", options: { requires: { pool: "ci" } }, blocked: { worker: "agent concurrency limit" } }]
  const group = poolDemand({ agents: [enrolled], active, waiting }).groups.get("ci")
  assert.equal(group.running, active.length)
  assert.equal(group.examples.length, 4)
  assert.ok(group.examples.every(w => !("blocked" in w)))
})

test("only enrolled workers can change membership, using the registration version, not the config version", () => {
  assert.deepEqual(agentChange(enrolled, "disable", state), { id: "worker", version: 41, action: "disable" })
  assert.deepEqual(agentChange(enrolled, "move", state, "compute"), { id: "worker", version: 41, action: "move", pool: "compute" })
  for (const pool of ["ci", "old", "missing", "constructor"]) {
    assert.throws(() => agentChange(enrolled, "move", state, pool), /active pool/)
  }
  for (const source of ["config", "local"]) {
    assert.throws(() => agentChange({ ...enrolled, source }, "disable", state), /enrolled/)
  }
})
