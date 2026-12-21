import assert from "node:assert/strict"
import test from "node:test"
import { actionStatus, boundaryPreview, grantProblem, pinStatus } from "../src/admin/permissions.ts"
import { pipelineRights } from "../src/admin/rights.ts"

test("delegation keeps source visibility separate from publishing, and disabled rows stay inactive", () => {
  const grants = [{ role: "maintainer", scope: "app" }, { role: "publish", scope: "app/deploy" }]
  const projected = pipelineRights(grants, "app/deploy", true)
  assert.equal(actionStatus(projected, "publish"), "Source only")
  assert.equal(actionStatus(projected, "maintain"), "Not granted")
  assert.equal(actionStatus(projected, "operate"), "Granted")
  assert.equal(actionStatus(projected, "publish", true), "Disabled")
  assert.equal(actionStatus(projected, "operate", true), "Disabled")
  assert.equal(actionStatus(["publish"], "publish"), "Granted")
  assert.equal(actionStatus([], "run"), "Not granted")
  assert.equal(actionStatus(projected, "maintain", false, true), "Admin only")
  assert.equal(actionStatus(projected, "publish", false, true), "Source only")
  assert.equal(actionStatus(projected, "maintain", true, true), "Disabled")
  assert.equal(actionStatus(["publish"], "publish", false, true), "Granted")
})

test("grant review catches cross-domain scopes and reserved automation grants", () => {
  const error = (role, scope, subject = "team:build") => grantProblem({ subject, role, scope })
  for (const [role, scope] of [
    ["admin", "*"], ["logs", "*"], ["runner", "app"], ["publish", "app/ci"],
    ["view", "pool:build"], ["manage", "agent:local"], ["use", "resource:warehouse"],
  ]) assert.equal(error(role, scope), "")
  for (const [role, scope] of [
    ["admin", "app"], ["runner", "app/ci/nightly"], ["logs", "agent:abc"], ["use", "*"],
    ["use", "secret:*"], ["use", "resource:" + "x".repeat(65)], ["manage", "resource:warehouse"],
  ]) assert.ok(error(role, scope))
  assert.ok(error("viewer", "*", "system:automation"))
  assert.equal(error("use", "secret:deploy-key", "system:automation"), "")
})

test("boundary preview intersects both dimensions and counts enabled inventory regardless of capacity", () => {
  const agents = [
    { id: "local", pool: "default" }, { id: "gpu1", pool: "gpu", online: false },
    { id: "gpu2", pool: "gpu" }, { id: "gpu3", pool: "gpu", disabled: true },
  ]
  const project = { pools: ["gpu", "test"], agents: ["local", "gpu1", "gpu3"] }
  const pipeline = { pools: ["default", "gpu"], agents: ["gpu1", "gpu2", "gpu3"] }
  assert.deepEqual(boundaryPreview(project, pipeline, agents), { count: 1, conflict: false })
  assert.equal(boundaryPreview({ pools: [] }, undefined, agents).count, 3)
  assert.equal(boundaryPreview(undefined, { agents: ["gpu3"] }, agents).count, 0)
  for (const restriction of [{ pools: ["default"] }, { agents: ["gpu2"] }]) {
    assert.deepEqual(boundaryPreview(project, restriction, agents), { count: 0, conflict: true })
  }
})

test("revision pins compare the full digest and distinguish unavailable catalog data", () => {
  const current = "a".repeat(64)
  assert.equal(pinStatus("a".repeat(63) + "b", current), "Revision mismatch")
  assert.equal(pinStatus(current, current), "Current revision")
  assert.equal(pinStatus(current), "Current revision unavailable")
  assert.equal(pinStatus(undefined, current), "")
})
