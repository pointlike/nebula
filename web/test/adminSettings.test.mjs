import assert from "node:assert/strict"
import test from "node:test"
import { activeNames, grantOwner, projectPolicy, update } from "../src/admin/settings.ts"

const runtime = {
  maxRuns: 32, maxReady: 500, preemptForCritical: true, defaultQueue: "deploy", defaultPriority: "high",
  maxParallelism: 16, defaultTimeout: "5m", maxTimeout: "15m",
}
const automation = { auditRetentionDays: 180, deliveryRetentionDays: 30, maxPendingEvents: 100, maxPendingBytes: 8192 }
const state = {
  version: 42, owners: {},
  config: {
    queues: { deploy: {}, retired: { archived: true }, default: {} },
    settings: { ...runtime, ...automation },
    projects: { shop: { defaultQueue: "deploy" } },
    retention: { logs: "14d", keepLast: 5 },
  },
}
const wire = (...args) => JSON.parse(JSON.stringify(update(state, ...args)))

test("both tabs replace just settings, preserving the other tab and explicit false", () => {
  const execution = wire("execution", {
    maxRuns: "12", maxReady: "500", preemptForCritical: "false",
    defaultPriority: "low", defaultQueue: "", maxTimeout: " 45s ", maxParallelism: "0",
  })
  assert.deepEqual(execution, { version: 42, config: { settings: {
    ...automation, maxRuns: 12, maxReady: 500, preemptForCritical: false, defaultPriority: "low", maxTimeout: "45s",
  } } })
  const changed = wire("automation", {
    auditRetentionDays: "365", deliveryRetentionDays: "10", maxPendingEvents: "200", maxPendingBytes: "4294967296",
  })
  assert.deepEqual(changed, { version: 42, config: { settings: {
    ...runtime, auditRetentionDays: 365, deliveryRetentionDays: 10, maxPendingEvents: 200, maxPendingBytes: 4294967296,
  } } })
  assert.deepEqual(state.config.settings, { ...runtime, ...automation })
})

test("project defaults and restrictions are scoped, not materialized from inherited settings", () => {
  const data = {
    defaultQueue: "deploy", allowedQueues: "deploy,default,deploy", allowedPools: "linux", maxParallelism: "3",
  }
  assert.deepEqual(wire("projects", data, "release"), {
    version: 42, config: { projects: { release: {
      defaultQueue: "deploy", allowedQueues: ["deploy", "default"], allowedPools: ["linux"], limits: { maxParallelism: 3 },
    } } },
  })
  assert.deepEqual(wire("projects", { allowedQueues: "", defaultQueue: "" }, "shop").config,
    { projects: { shop: { limits: {} } } })
  assert.throws(() => wire("projects", { ...data, allowedQueues: "default" }, "shop"), /default queue/)
  assert.throws(() => wire("projects", data, "shop/build"), /valid project/)
  assert.equal(projectPolicy(state.config, "constructor"), undefined)
  assert.deepEqual(activeNames(state.config.queues), ["default", "deploy"])
})

test("retention saves the complete previewable policy and supports turning cleanup off", () => {
  assert.deepEqual(wire("retention", { logs: "", keepLast: "8", runs: " 30d " }),
    { version: 42, config: { retention: { runs: "30d", keepLast: 8 } } })
  assert.deepEqual(wire("retention", {}).config, { retention: {} })
})

test("malformed counts cannot become zero or lose precision when sent to the server", () => {
  for (const value of ["-7", "NaN", "1.5", "1e10", "9007199254740993"]) {
    assert.throws(() => wire("automation", { maxPendingBytes: value }), /whole number/)
    assert.throws(() => wire("projects", { maxParallelism: value }, "shop"), /whole number/)
  }
})

test("manifest ownership covers both settings tabs, individual projects and exact grants", () => {
  const managed = { ...state, owners: {
    settings: "prod.ts", "projects/shop": "prod.ts", retention: "prod.ts",
    "grants/team:release runner shop/deploy": "prod.ts",
  } }
  for (const tab of ["execution", "automation", "projects", "retention"]) {
    assert.throws(() => update(managed, tab, {}, "shop"), /prod\.ts/)
  }
  assert.doesNotThrow(() => update(managed, "projects", {}, "another"))
  const grant = { subject: "team:release", role: "runner", scope: "shop/deploy" }
  assert.equal(grantOwner(managed, grant), "prod.ts")
  assert.equal(grantOwner(managed, { ...grant, scope: "shop" }), undefined)
  assert.equal(grantOwner(managed, { ...grant, role: "operator" }), undefined)
})
