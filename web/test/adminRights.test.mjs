import assert from "node:assert/strict"
import test from "node:test"
import { grantIndex, pipelineSources, pipelineRights, agentRights } from "../src/admin/rights.ts"

test("scope and team grants are additive; sensitive capabilities stay independent", () => {
  const subject = "user:alice", team = "team:engineering"
  const inherited = { subject: team, role: "runner", scope: "app" }
  const direct = { subject, role: "maintainer", scope: "app/test" }
  const index = grantIndex({ members: [{ name: subject, team }], grants: [
    inherited, direct, { subject, role: "viewer", scope: "app/build" },
    { subject, role: "logs", scope: "app/test" }, { subject, role: "publish", scope: "app" },
    { subject: "user:bob", role: "admin", scope: "*" },
  ] })
  const grants = index(subject)
  assert.deepEqual(pipelineSources(grants, "app/test", "run"), [inherited, direct])
  assert.deepEqual(pipelineRights(grants, "app/build"), ["view", "run", "publish"])
  assert.deepEqual(pipelineRights(grants, "application/test"), [])
  assert.deepEqual(pipelineRights(grants, "app/test", true), ["view", "run", "operate", "logs", "sources"])
  assert.deepEqual(pipelineSources(grants, "app/test", "sources").map(g => g.role), ["publish"])
  assert.ok(pipelineRights(index("user:bob"), "app/test", true).includes("maintain"))
  assert.deepEqual(pipelineRights(index(team), "app/test"), ["view", "run"])
})

test("pool management does not grant use; an agent grant applies only to that agent", () => {
  const subject = "team:ops"
  const grants = [{ subject, role: "manage", scope: "pool:prod" },
    { subject, role: "use", scope: "agent:deploy-01" }, { subject, role: "operator", scope: "*" }]
  assert.deepEqual(agentRights(grants, "deploy-02", "prod"), ["view", "manage"])
  assert.deepEqual(agentRights(grants, "deploy-01", "prod"), ["view", "use", "manage"])
  assert.deepEqual(agentRights(grants, "deploy-02", "test"), [])
})
