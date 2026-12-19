import assert from "node:assert/strict"
import { test } from "node:test"
import {
  defineAdmin, pool, queue, type AdminConfig, type AdminDefinition, type PoolRef, type Queue, type QueueRef,
} from "@nebula/sdk/admin"

test("admin references compose into plain data while retaining names and policies", () => {
  const options = { weight: 4, maxConcurrentRuns: 2 }
  const ci = queue("ci", options)
  const builders = pool("builders", { description: "CI workers", maxAgents: 10 })
  const queues = [ci, queue("slow", { weight: 1 })] as const
  const project = {
    defaultQueue: ci, defaultPriority: "high", allowedQueues: [...queues, "existing"], allowedPools: [builders, "general"],
    limits: { maxTimeout: "1h", maxParallelism: 4 },
  } as const
  options.weight = 2
  const config = defineAdmin({
    queues, pools: [builders], projects: { shop: project }, settings: { defaultQueue: ci, preemptForCritical: false },
    grants: [{ subject: "team:ci", role: "use", scope: `pool:${builders.name}` }],
    retention: { keepLast: 5, runs: "7d" },
  })
  const name: "ci" = config.projects.shop.defaultQueue
  const allowed: readonly ["builders", "general"] = config.projects.shop.allowedPools
  const priority: "high" = config.projects.shop.defaultPriority
  assert.deepEqual(config.queues[name], { weight: 4, maxConcurrentRuns: 2 })
  assert.equal(config.queues.slow.weight, 1)
  assert.equal(config.pools.builders.maxAgents, 10)
  assert.deepEqual(allowed, ["builders", "general"])
  assert.equal(priority, "high")
  assert.deepEqual(config.projects.shop.allowedQueues, ["ci", "slow", "existing"])
  assert.deepEqual(config.settings, { defaultQueue: "ci", preemptForCritical: false })
  assert.deepEqual(JSON.parse(JSON.stringify(config)), config)
})

test("maps, shared options and typed fragments need no reference registry or declaration order", () => {
  const base = { weight: 1 } satisfies Queue
  const queues = { default: base, ci: { ...base, weight: 3 } }
  const defaults = defineAdmin({ queues, pools: { builders: {} }, settings: { defaultQueue: "ci" } })
  const existing: QueueRef = queue("existing", base)
  const team: PoolRef = pool("team")
  const config: AdminConfig = {
    ...defaults, projects: { app: { defaultQueue: existing, allowedPools: [team] } },
  }
  const normalized: AdminDefinition = defineAdmin(config)
  assert.deepEqual(normalized, {
    ...defaults, projects: { app: { defaultQueue: "existing", allowedPools: ["team"] } },
  })
  assert.deepEqual(normalized.queues, queues)
})

test("admin declarations reject ambiguous names and invalid references", () => {
  const ci = queue("ci", { weight: 1 }), worker = pool("ci")
  for (const bad of [
    { queues: [ci, queue("ci", { weight: 2 })] }, { pools: [worker, worker] },
    { queues: [worker] }, { pools: [ci] }, { queues: [{ ...ci }] }, { queues: ["ci"] },
    { projects: { shop: { allowedQueues: [worker] } } }, { projects: { shop: { allowedPools: [ci] } } },
    { settings: { defaultQueue: worker } }, { projects: { shop: { allowedQueues: [ci, "ci"] } } },
    { grants: Array(2).fill({ subject: "user:me", role: "admin", scope: "*" }) },
  ]) assert.throws(() => defineAdmin(bad as any), /Duplicate|reference/)
  assert.throws(() => queue("", { weight: 1 }), /name/)
  assert.throws(() => pool("../builders"), /name/)
  assert.throws(() => queue("zero", { weight: 0 }), /weight/)
})

test("malformed and non-JSON data cannot silently disappear at the wire boundary", () => {
  const cycle: Record<string, unknown> = {}
  cycle.settings = cycle
  for (const bad of [
    undefined, null, [], cycle, Promise.resolve({}), new Date(), new Map(),
    { [Symbol()]: 1 }, { queues: { ci: {} } }, { pools: { "bad name": {} } },
    { settings: { MaxRuns: 5 } }, { settings: { defaultPriority: "now" } }, { projects: { shop: { limits: null } } },
    { grants: [{ subject: "user:a", role: "runner" }] }, { grants: Array(2) },
    { grants: Object.assign([], { x: 1 }) }, { settings: Object.defineProperty({}, "maxRuns", { value: 1 }) },
    { retention: { runs: { toJSON: () => "1d" } } }, { pools: { x: { description: "\ud800" } } },
    ...[undefined, null, false, NaN, Infinity, -1, 0.1, 2 ** 53, 1n, () => 1, Symbol()].map(maxRuns => ({ settings: { maxRuns } })),
  ]) assert.throws(() => defineAdmin(bad as any), TypeError)
  assert.throws(() => defineAdmin({ get settings(): never { throw Error("should not be called") } }), /plain data/)
  const shared = { description: "x".repeat(1 << 16) }
  const pools = Object.fromEntries(Array.from({ length: 20 }, (_, i) => [`pool${i}`, shared]))
  assert.throws(() => defineAdmin({ pools }), /too large/)
  assert.throws(() => defineAdmin({ pools: { x: { description: "界".repeat(400000) } } }), /too large/)
})

function invalidCalls() {
  const ci = queue("ci", { weight: 2 }), workers = pool("workers")
  // @ts-expect-error require a queue weight
  defineAdmin({ queues: { ci: { maxConcurrentRuns: 2 } } })
  // @ts-expect-error catches misspelled queue options even with a weight
  queue("ci", { weight: 1, maxConcurrency: 3 })
  // @ts-expect-error a pool cannot be declared as a queue
  defineAdmin({ queues: [workers] })
  // @ts-expect-error an object literal is not a pool reference
  defineAdmin({ pools: [{ name: "workers", options: {} }] })
  // @ts-expect-error typed queue references are distinct from pool references
  defineAdmin({ projects: { web: { allowedPools: [ci] } } })
  // @ts-expect-error a pool cannot be a project queue
  defineAdmin({ projects: { web: { defaultQueue: workers } } })
  // @ts-expect-error unknown priority
  defineAdmin({ settings: { defaultPriority: "urgent" } })
  // @ts-expect-error project limits do not include maxRuns
  defineAdmin({ projects: { web: { limits: { maxParallelism: 2, maxRuns: 5 } } } })
  // @ts-expect-error catches misspelled top-level fields
  defineAdmin({ queues: [ci], pool: [workers] })
}
